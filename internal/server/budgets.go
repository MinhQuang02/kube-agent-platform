package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/controller"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/budget"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// LeasesPath is the path of the budget lease endpoint.
const LeasesPath = "/v1/sidecar/leases"

// LeaseTTL is how long a lease stays valid without renewal.
const LeaseTTL = 2 * time.Minute

// Ledger allocates budget leases and reports budget usage.
type Ledger interface {
	Lease(ctx context.Context, req store.LeaseRequest) (store.LeaseResult, error)
	BudgetUsage(ctx context.Context, budgetUID string, periodStart time.Time) ([]store.BudgetUsage, error)
	MarkAlerted(ctx context.Context, budgetUID, subject string, periodStart time.Time, percent int) (bool, error)
}

// LeaseRequestBody is the body of a lease request.
type LeaseRequestBody struct {
	Claims []budget.Claim `json:"claims"`
}

// LeaseResponseBody is the body of a lease response.
type LeaseResponseBody struct {
	Grants []budget.Grant `json:"grants"`
}

const maxClaims = 100

// LeasesHandler allocates budget leases to sidecars. A sidecar can only claim
// leases of budgets that select its own agent.
type LeasesHandler struct {
	Auth   Authenticator
	Pods   *PodVerifier
	Reader client.Reader
	// Ledger is nil if the server has no database; claims are then refused.
	Ledger Ledger
	Logger *slog.Logger
	now    func() time.Time
}

func (h *LeasesHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	log := h.Logger
	if log == nil {
		log = slog.Default()
	}
	caller, agentName, ok := identify(w, r, h.Auth, h.Pods, log)
	if !ok {
		return
	}
	var body LeaseRequestBody
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		http.Error(w, "invalid lease request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if len(body.Claims) > maxClaims {
		http.Error(w, fmt.Sprintf("lease requests are limited to %d claims", maxClaims), http.StatusRequestEntityTooLarge)
		return
	}
	agent := &kapv1beta1.Agent{}
	if err := h.Reader.Get(r.Context(), types.NamespacedName{Namespace: caller.Namespace, Name: agentName}, agent); apierrors.IsNotFound(err) {
		http.Error(w, "the agent does not exist", http.StatusNotFound)
		return
	} else if err != nil {
		http.Error(w, "the agent could not be read", http.StatusServiceUnavailable)
		return
	}
	resp := LeaseResponseBody{Grants: make([]budget.Grant, 0, len(body.Claims))}
	for _, c := range body.Claims {
		resp.Grants = append(resp.Grants, h.grant(r.Context(), log, caller, agent, c))
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *LeasesHandler) grant(ctx context.Context, log *slog.Logger, caller *Caller, agent *kapv1beta1.Agent, c budget.Claim) budget.Grant {
	g := budget.Grant{Budget: c.Budget}
	if h.Ledger == nil {
		g.Error = "budgets cannot be enforced: the server has no database"
		return g
	}
	ab := &kapv1beta1.AgentBudget{}
	if err := h.Reader.Get(ctx, types.NamespacedName{Namespace: caller.Namespace, Name: c.Budget}, ab); err != nil {
		if apierrors.IsNotFound(err) {
			g.Error = "budget not found"
		} else {
			g.Error, g.Unavailable = "the budget could not be read", true
		}
		return g
	}
	selected, err := BudgetSelects(ab, agent)
	switch {
	case err != nil:
		g.Error = err.Error()
		return g
	case !selected:
		g.Error = "the budget does not apply to the agent"
		return g
	}
	limitCost, limitTokens, err := budgetLimits(ab)
	if err != nil {
		g.Error = err.Error()
		return g
	}
	now := time.Now()
	if h.now != nil {
		now = h.now()
	}
	start, end := controller.PeriodBounds(ab.Spec.Period, now)
	req := store.LeaseRequest{
		BudgetUID:      string(ab.UID),
		Namespace:      ab.Namespace,
		Budget:         ab.Name,
		Subject:        budgetSubject(ab, agent.Name),
		Agent:          agent.Name,
		Holder:         caller.PodUID,
		PeriodStart:    start,
		ClaimPeriod:    c.PeriodStart,
		ConsumedCost:   max(c.Consumed.CostMicros, 0),
		ConsumedTokens: max(c.Consumed.Tokens, 0),
		Release:        c.Release,
		LimitCost:      limitCost,
		LimitTokens:    limitTokens,
		TTL:            LeaseTTL,
	}
	if !c.PeriodStart.IsZero() && c.PeriodStart.After(start) {
		// A sidecar cannot report consumption for a future period.
		req.ClaimPeriod = time.Time{}
	}
	res, err := h.Ledger.Lease(ctx, req)
	if err != nil {
		log.Error("allocating a budget lease failed", "namespace", ab.Namespace, "budget", ab.Name, "error", err)
		g.Error, g.Unavailable = "the budget ledger is unavailable", true
		return g
	}
	g.PeriodStart, g.PeriodEnd = start, end
	g.AllocatedCostMicros, g.AllocatedTokens = res.AllocatedCost, res.AllocatedTokens
	g.ExpiresAt = res.ExpiresAt
	if g.ExpiresAt.After(end) {
		g.ExpiresAt = end
	}
	g.Usage = budget.Amount{CostMicros: res.UsedCost, Tokens: res.UsedTokens}
	g.LimitCostMicros, g.LimitTokens = limitCost, limitTokens
	g.Exhausted = res.Exhausted
	return g
}

func budgetSubject(ab *kapv1beta1.AgentBudget, agent string) string {
	if ab.Spec.Scope == kapv1beta1.BudgetScopePerAgent {
		return agent
	}
	return ""
}

func budgetLimits(ab *kapv1beta1.AgentBudget) (cost, tokens *int64, err error) {
	if c := ab.Spec.Limit.Cost; c != nil {
		m, err := money.Parse(string(*c))
		if err != nil {
			return nil, nil, fmt.Errorf("budget %s has an invalid cost limit: %w", ab.Name, err)
		}
		v := int64(m)
		cost = &v
	}
	if t := ab.Spec.Limit.Tokens; t != nil {
		v := *t
		tokens = &v
	}
	return cost, tokens, nil
}

// BudgetStatus reports the usage of AgentBudgets from the ledger in their
// status, raises Events when usage crosses an alert threshold, and exposes
// usage as metrics.
type BudgetStatus struct {
	Client   client.Client
	Ledger   Ledger
	Recorder events.EventRecorder
	Logger   *slog.Logger
	Interval time.Duration
	now      func() time.Time

	usage *prometheus.GaugeVec
	limit *prometheus.GaugeVec
	// measured are the budgets that have metrics.
	measured map[types.NamespacedName]bool
}

// FieldManager is the field manager of the server's status updates.
const FieldManager = "kap-server"

// RegisterMetrics registers the budget metrics.
func (b *BudgetStatus) RegisterMetrics(reg prometheus.Registerer) {
	labels := []string{"namespace", "budget", "subject", "dimension"}
	b.usage = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kap_budget_usage",
		Help: "Usage of a budget in the current period, in US dollars for the cost dimension and tokens for the tokens dimension.",
	}, labels)
	b.limit = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kap_budget_limit",
		Help: "Limit of a budget per period, in US dollars for the cost dimension and tokens for the tokens dimension.",
	}, labels)
	reg.MustRegister(b.usage, b.limit)
}

// Start implements manager.Runnable.
func (b *BudgetStatus) Start(ctx context.Context) error {
	interval := b.Interval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := b.Sync(ctx); err != nil && ctx.Err() == nil {
			b.log().Error("updating budget status failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (b *BudgetStatus) log() *slog.Logger {
	if b.Logger != nil {
		return b.Logger
	}
	return slog.Default()
}

// Sync updates the status of every AgentBudget.
func (b *BudgetStatus) Sync(ctx context.Context) error {
	list := &kapv1beta1.AgentBudgetList{}
	if err := b.Client.List(ctx, list); err != nil {
		return err
	}
	b.forgetDeleted(list.Items)
	var errs []error
	for i := range list.Items {
		if err := b.syncOne(ctx, &list.Items[i]); err != nil {
			errs = append(errs, fmt.Errorf("budget %s/%s: %w", list.Items[i].Namespace, list.Items[i].Name, err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%d budgets: %w", len(errs), errs[0])
	}
	return nil
}

// forgetDeleted removes the metrics of budgets that do not exist anymore. The metrics of
// the others keep their last values until they are updated, also while the ledger cannot
// be read: if they disappeared, alerts on them would resolve.
func (b *BudgetStatus) forgetDeleted(existing []kapv1beta1.AgentBudget) {
	keep := make(map[types.NamespacedName]bool, len(existing))
	for i := range existing {
		keep[client.ObjectKeyFromObject(&existing[i])] = true
	}
	for key := range b.measured {
		if !keep[key] {
			b.clearMetrics(key)
			delete(b.measured, key)
		}
	}
}

func (b *BudgetStatus) clearMetrics(key types.NamespacedName) {
	labels := prometheus.Labels{"namespace": key.Namespace, "budget": key.Name}
	b.usage.DeletePartialMatch(labels)
	b.limit.DeletePartialMatch(labels)
}

// setMetrics replaces the metrics of a budget.
func (b *BudgetStatus) setMetrics(ab *kapv1beta1.AgentBudget, usage []store.BudgetUsage, limitCost, limitTokens *int64) {
	if b.usage == nil {
		return
	}
	key := client.ObjectKeyFromObject(ab)
	b.clearMetrics(key)
	if b.measured == nil {
		b.measured = map[types.NamespacedName]bool{}
	}
	b.measured[key] = true
	if limitCost != nil {
		b.limit.WithLabelValues(ab.Namespace, ab.Name, "", "cost").Set(float64(*limitCost) / 1e6)
	}
	if limitTokens != nil {
		b.limit.WithLabelValues(ab.Namespace, ab.Name, "", "tokens").Set(float64(*limitTokens))
	}
	for _, u := range usage {
		if limitCost != nil {
			b.usage.WithLabelValues(ab.Namespace, ab.Name, u.Subject, "cost").Set(float64(u.CostMicros) / 1e6)
		}
		if limitTokens != nil {
			b.usage.WithLabelValues(ab.Namespace, ab.Name, u.Subject, "tokens").Set(float64(u.Tokens))
		}
	}
}

func (b *BudgetStatus) syncOne(ctx context.Context, ab *kapv1beta1.AgentBudget) error {
	now := time.Now()
	if b.now != nil {
		now = b.now()
	}
	start, _ := controller.PeriodBounds(ab.Spec.Period, now)
	limitCost, limitTokens, err := budgetLimits(ab)
	if err != nil {
		return err
	}
	usage, err := b.Ledger.BudgetUsage(ctx, string(ab.UID), start)
	if err != nil {
		return err
	}
	b.setMetrics(ab, usage, limitCost, limitTokens)

	var total store.BudgetUsage
	var exhausted, replaced []string
	fallbackAt := fallbackPercent(ab)
	for _, u := range usage {
		total.CostMicros += u.CostMicros
		total.Tokens += u.Tokens
		ratio := usageRatio(u, limitCost, limitTokens)
		if ratio >= 1 {
			exhausted = append(exhausted, subjectName(u.Subject))
		}
		if fallbackAt > 0 && ratio*100 >= float64(fallbackAt) {
			replaced = append(replaced, subjectName(u.Subject))
		}
		if err := b.alert(ctx, ab, start, u, ratio); err != nil {
			return err
		}
	}

	conds := []metav1.Condition{exhaustedCondition(ab, exhausted)}
	if fallbackAt > 0 {
		conds = append(conds, fallbackCondition(fallbackAt, replaced))
	}
	changed := fallbackAt == 0 && meta.FindStatusCondition(ab.Status.Conditions, kapv1beta1.ConditionFallbackActive) != nil
	applied := make([]any, len(conds))
	for i := range conds {
		cond := &conds[i]
		cond.ObservedGeneration, cond.LastTransitionTime = ab.Generation, metav1.NewTime(now)
		if existing := meta.FindStatusCondition(ab.Status.Conditions, cond.Type); existing != nil &&
			existing.Status == cond.Status && existing.Reason == cond.Reason && existing.Message == cond.Message {
			cond.LastTransitionTime = existing.LastTransitionTime
		} else {
			changed = true
		}
		applied[i] = map[string]any{
			"type":               cond.Type,
			"status":             string(cond.Status),
			"reason":             cond.Reason,
			"message":            cond.Message,
			"observedGeneration": cond.ObservedGeneration,
			"lastTransitionTime": cond.LastTransitionTime.UTC().Format(time.RFC3339),
		}
	}
	usageStatus := kapv1beta1.BudgetUsage{Cost: kapv1beta1.Money(money.Micros(total.CostMicros).String()), Tokens: total.Tokens}
	if !changed && ab.Status.PeriodStart != nil && ab.Status.PeriodStart.Time.Equal(start) && ab.Status.Usage == usageStatus {
		return nil
	}
	// The patch contains only the fields the server owns; the controller
	// owns the others.
	patch := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": kapv1beta1.GroupVersion.String(),
		"kind":       "AgentBudget",
		"metadata":   map[string]any{"name": ab.Name, "namespace": ab.Namespace},
		"status": map[string]any{
			"periodStart": start.Format(time.RFC3339),
			"usage":       map[string]any{"cost": string(usageStatus.Cost), "tokens": usageStatus.Tokens},
			"conditions":  applied,
		},
	}}
	err = b.Client.Status().Patch(ctx, patch, client.Apply, client.FieldOwner(FieldManager), client.ForceOwnership) //nolint:staticcheck
	return client.IgnoreNotFound(err)
}

func exhaustedCondition(ab *kapv1beta1.AgentBudget, subjects []string) metav1.Condition {
	if len(subjects) == 0 {
		return metav1.Condition{Type: kapv1beta1.ConditionExhausted, Status: metav1.ConditionFalse,
			Reason: "WithinLimit", Message: "usage is within the limit"}
	}
	slices.Sort(subjects)
	cond := metav1.Condition{Type: kapv1beta1.ConditionExhausted, Status: metav1.ConditionTrue,
		Reason: "LimitReached", Message: "the limit is reached for " + strings.Join(subjects, ", ")}
	if ab.Spec.OnExhausted != kapv1beta1.ExhaustionActionAlert {
		cond.Message += "; model calls are blocked until the period ends"
	}
	return cond
}

func fallbackCondition(percent int, subjects []string) metav1.Condition {
	if len(subjects) == 0 {
		return metav1.Condition{Type: kapv1beta1.ConditionFallbackActive, Status: metav1.ConditionFalse,
			Reason: "BelowThreshold", Message: fmt.Sprintf("models are replaced when usage reaches %d%% of the limit", percent)}
	}
	slices.Sort(subjects)
	return metav1.Condition{Type: kapv1beta1.ConditionFallbackActive, Status: metav1.ConditionTrue,
		Reason: "ThresholdReached", Message: fmt.Sprintf("usage reached %d%% of the limit for %s; models are replaced until the period ends", percent, strings.Join(subjects, ", "))}
}

// fallbackPercent returns the percentage of the limit from which on models are
// replaced, or 0 if the budget replaces none.
func fallbackPercent(ab *kapv1beta1.AgentBudget) int {
	f := ab.Spec.ModelFallback
	switch {
	case f == nil:
		return 0
	case f.AtPercent == 0:
		return kapv1beta1.DefaultFallbackPercent
	}
	return int(f.AtPercent)
}

func subjectName(s string) string {
	if s == "" {
		return "all agents"
	}
	return "agent " + s
}

// usageRatio returns the highest fraction of a limit that is used.
func usageRatio(u store.BudgetUsage, limitCost, limitTokens *int64) float64 {
	var ratio float64
	if limitCost != nil && *limitCost > 0 {
		ratio = max(ratio, float64(u.CostMicros)/float64(*limitCost))
	}
	if limitTokens != nil && *limitTokens > 0 {
		ratio = max(ratio, float64(u.Tokens)/float64(*limitTokens))
	}
	return ratio
}

// alert raises an Event for the highest threshold that usage has crossed and
// that was not reported yet in the period.
func (b *BudgetStatus) alert(ctx context.Context, ab *kapv1beta1.AgentBudget, period time.Time, u store.BudgetUsage, ratio float64) error {
	thresholds := slices.Clone(ab.Spec.AlertThresholds)
	if !slices.Contains(thresholds, 100) {
		thresholds = append(thresholds, 100)
	}
	fallbackAt := fallbackPercent(ab)
	if fallbackAt > 0 && !slices.Contains(thresholds, int32(fallbackAt)) {
		thresholds = append(thresholds, int32(fallbackAt))
	}
	crossed := 0
	for _, t := range thresholds {
		if ratio*100 >= float64(t) && int(t) > crossed {
			crossed = int(t)
		}
	}
	if crossed == 0 || crossed <= u.AlertedPercent {
		return nil
	}
	first, err := b.Ledger.MarkAlerted(ctx, string(ab.UID), u.Subject, period, crossed)
	if err != nil || !first || b.Recorder == nil {
		return err
	}
	reason, kind := "BudgetThresholdReached", corev1.EventTypeWarning
	note := fmt.Sprintf("Usage of %s reached %d%% of the limit", subjectName(u.Subject), crossed)
	switch {
	case crossed >= 100 && ab.Spec.OnExhausted != kapv1beta1.ExhaustionActionAlert:
		note += "; model calls are blocked until the period ends"
	case fallbackAt > 0 && crossed >= fallbackAt:
		note += "; models are replaced until the period ends"
	}
	if crossed >= 100 {
		reason = "BudgetExhausted"
	}
	b.Recorder.Eventf(ab, nil, kind, reason, "Alert", "%s", note)
	return nil
}
