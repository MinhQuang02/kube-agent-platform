package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/approval"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// ApprovalStore records approvals.
type ApprovalStore interface {
	RequestApproval(ctx context.Context, req store.ApprovalRequest) (*store.Approval, bool, error)
	GetApproval(ctx context.Context, namespace, id string) (*store.Approval, error)
	ListApprovals(ctx context.Context, q store.ApprovalQuery) (store.ApprovalPage, error)
	DecideApproval(ctx context.Context, namespace, id string, approve bool, reviewer, reason string) (*store.Approval, error)
	UseApproval(ctx context.Context, namespace, id string) (*store.Approval, error)
	CancelApproval(ctx context.Context, namespace, id, reason string) (*store.Approval, error)
	CancelApprovalsOfRuns(ctx context.Context, ended []store.RunEnd, reason string) ([]store.Approval, error)
	ExpireApprovals(ctx context.Context) ([]store.Approval, error)
	Approvals(ctx context.Context, refs []store.ApprovalRef) ([]store.Approval, error)
	PendingApprovals(ctx context.Context) ([]store.ApprovalCount, error)
}

// Reasons of the events recorded for approvals on the agent.
const (
	ReasonApprovalRequested = "ApprovalRequested"
	ReasonApprovalApproved  = "ApprovalApproved"
	ReasonApprovalDenied    = "ApprovalDenied"
	ReasonApprovalExpired   = "ApprovalExpired"
	ReasonApprovalCanceled  = "ApprovalCanceled"
)

const (
	// maxApprovalRequest bounds the body of an approval request, which
	// carries the arguments of the tool call.
	maxApprovalRequest = 8 << 20
	maxApprovalRules   = 64
	// maxApprovalUser bounds the issuer, subject and name of the user.
	maxApprovalUser = 8 << 10
	// maxApprovalWait caps how long a sidecar's read of an approval waits
	// for a decision.
	maxApprovalWait = 30 * time.Second
)

// Approvals coordinates the approval of held tool calls. It records the
// requests of sidecars and the decisions of reviewers, wakes the sidecars
// that wait for a decision, expires requests that are not decided in time,
// and reports every change as an event on the agent and in metrics.
//
// Sidecars may wait on any server replica while a reviewer's decision
// reaches another one: each replica polls the store for the approvals its
// sidecars wait on.
type Approvals struct {
	Store ApprovalStore
	// Reader reads agents and policies.
	Reader   client.Reader
	Recorder events.EventRecorder
	Logger   *slog.Logger
	// PollInterval is how often decisions made on other replicas are read;
	// one second if zero.
	PollInterval time.Duration
	// ExpiryInterval is how often expired requests are recorded; five
	// seconds if zero.
	ExpiryInterval time.Duration
	// Notifier notifies the webhooks of the rules of approvals, if set.
	Notifier *ApprovalNotifier

	waiters approvalWaiters

	requests  *prometheus.CounterVec
	decisions *prometheus.CounterVec
	wait      *prometheus.HistogramVec
}

// RegisterMetrics registers the metrics of approvals.
func (a *Approvals) RegisterMetrics(reg prometheus.Registerer) {
	a.requests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kap_approval_requests_total",
		Help: "Tool calls held for approval, by agent.",
	}, []string{"namespace", "agent"})
	a.decisions = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kap_approval_decisions_total",
		Help: "Outcomes of approval requests, by agent and state: Approved, Denied, Expired or Canceled.",
	}, []string{"namespace", "agent", "state"})
	a.wait = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "kap_approval_wait_seconds",
		Help:    "Time from the request of an approval to its outcome, by state.",
		Buckets: []float64{1, 5, 15, 30, 60, 120, 300, 600, 1800, 3600, 4 * 3600, 24 * 3600},
	}, []string{"state"})
	reg.MustRegister(a.requests, a.decisions, a.wait, &pendingApprovals{store: a.Store})
}

func (a *Approvals) log() *slog.Logger {
	if a.Logger != nil {
		return a.Logger
	}
	return slog.Default()
}

// Start polls for decisions and records expired requests until ctx ends.
func (a *Approvals) Start(ctx context.Context) error {
	poll := a.PollInterval
	if poll <= 0 {
		poll = time.Second
	}
	expiry := a.ExpiryInterval
	if expiry <= 0 {
		expiry = 5 * time.Second
	}
	pollTicker, expiryTicker := time.NewTicker(poll), time.NewTicker(expiry)
	defer pollTicker.Stop()
	defer expiryTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-pollTicker.C:
			a.poll(ctx)
		case <-expiryTicker.C:
			a.expire(ctx)
		}
	}
}

// NeedLeaderElection implements manager.LeaderElectionRunnable: every
// replica wakes its own waiting sidecars.
func (a *Approvals) NeedLeaderElection() bool { return false }

func (a *Approvals) poll(ctx context.Context) {
	refs := a.waiters.refs()
	if len(refs) == 0 {
		return
	}
	approvals, err := a.Store.Approvals(ctx, refs)
	if err != nil {
		a.log().Error("reading awaited approvals failed", "error", err)
		return
	}
	for i := range approvals {
		if approvals[i].State != recordsv1alpha1.ApprovalPending {
			a.waiters.wake(store.ApprovalRef{Namespace: approvals[i].Namespace, ID: approvals[i].ID})
		}
	}
}

func (a *Approvals) expire(ctx context.Context) {
	expired, err := a.Store.ExpireApprovals(ctx)
	if err != nil {
		a.log().Error("expiring approvals failed", "error", err)
		return
	}
	for i := range expired {
		a.changed(ctx, &expired[i])
	}
}

// Record implements Recorder: it cancels the pending approvals of runs that
// ended. An approval allows a call of its run only, so a decision would have no
// effect. Failures are logged rather than returned, so that the sidecar does
// not send the batch again; the approvals expire then.
func (a *Approvals) Record(ctx context.Context, steps []event.Step) error {
	var ended []store.RunEnd
	for i := range steps {
		if s := &steps[i]; s.Kind == event.KindRunEnded && s.RunID != "" {
			ended = append(ended, store.RunEnd{Namespace: s.Namespace, Agent: s.Agent, Run: s.RunID, Pod: s.Pod, Time: s.Time})
		}
	}
	if len(ended) == 0 {
		return nil
	}
	canceled, err := a.Store.CancelApprovalsOfRuns(ctx, ended, "the run ended")
	if err != nil {
		a.log().Error("canceling the approvals of ended runs failed", "error", err)
		return nil
	}
	for i := range canceled {
		a.changed(ctx, &canceled[i])
	}
	return nil
}

// requested reports a new request.
func (a *Approvals) requested(ctx context.Context, ap *store.Approval) {
	if a.requests != nil {
		a.requests.WithLabelValues(ap.Namespace, ap.Agent).Inc()
	}
	a.event(ctx, ap, corev1.EventTypeNormal, ReasonApprovalRequested, "Hold",
		"Tool call %s/%s%s requires approval %s: %s", ap.ToolServer, ap.Tool, runSuffix(ap.Run), ap.ID, approvalMessage(ap))
	a.Notifier.Notify(ReasonApprovalRequested, ap)
}

// changed reports an approval that left the Pending state and wakes the
// sidecars that wait for it.
func (a *Approvals) changed(ctx context.Context, ap *store.Approval) {
	a.waiters.wake(store.ApprovalRef{Namespace: ap.Namespace, ID: ap.ID})
	if a.decisions != nil {
		a.decisions.WithLabelValues(ap.Namespace, ap.Agent, string(ap.State)).Inc()
	}
	if a.wait != nil && ap.DecidedAt != nil {
		a.wait.WithLabelValues(string(ap.State)).Observe(ap.DecidedAt.Sub(ap.CreatedAt).Seconds())
	}
	call := ap.ToolServer + "/" + ap.Tool + runSuffix(ap.Run)
	var reason string
	switch ap.State {
	case recordsv1alpha1.ApprovalApproved:
		reason = ReasonApprovalApproved
		a.event(ctx, ap, corev1.EventTypeNormal, reason, "Approve",
			"%s approved tool call %s (approval %s)%s", ap.Reviewer, call, ap.ID, reasonSuffix(ap.Reason))
	case recordsv1alpha1.ApprovalDenied:
		reason = ReasonApprovalDenied
		a.event(ctx, ap, corev1.EventTypeWarning, reason, "Deny",
			"%s denied tool call %s (approval %s)%s", ap.Reviewer, call, ap.ID, reasonSuffix(ap.Reason))
	case recordsv1alpha1.ApprovalExpired:
		reason = ReasonApprovalExpired
		a.event(ctx, ap, corev1.EventTypeWarning, reason, "Expire",
			"Tool call %s was not decided within %s (approval %s)", call, ap.Timeout, ap.ID)
	case recordsv1alpha1.ApprovalCanceled:
		reason = ReasonApprovalCanceled
		a.event(ctx, ap, corev1.EventTypeNormal, reason, "Cancel",
			"Approval %s of tool call %s was canceled%s", ap.ID, call, reasonSuffix(ap.Reason))
	default:
		return
	}
	a.Notifier.Notify(reason, ap)
}

func (a *Approvals) event(ctx context.Context, ap *store.Approval, eventType, reason, action, note string, args ...any) {
	if a.Recorder == nil || a.Reader == nil {
		return
	}
	agent := &kapv1alpha1.Agent{}
	if err := a.Reader.Get(ctx, types.NamespacedName{Namespace: ap.Namespace, Name: ap.Agent}, agent); err != nil {
		return
	}
	a.Recorder.Eventf(agent, nil, eventType, reason, action, note, args...)
}

func runSuffix(run string) string {
	if run == "" {
		return ""
	}
	return " of run " + run
}

func reasonSuffix(reason string) string {
	if reason == "" {
		return ""
	}
	return ": " + reason
}

func approvalMessage(ap *store.Approval) string {
	for _, r := range ap.Rules {
		if r.Message != "" {
			return r.Message
		}
	}
	return fmt.Sprintf("policy %s rule %q", ap.Rules[0].Policy, ap.Rules[0].Rule)
}

// approvalWaiters tracks the approvals that sidecars wait on.
type approvalWaiters struct {
	mu sync.Mutex
	m  map[store.ApprovalRef]*approvalWait
}

type approvalWait struct {
	ch      chan struct{}
	waiters int
}

// wait returns a channel that is closed when the approval may have changed,
// and a function to call when the caller stops waiting.
func (w *approvalWaiters) wait(ref store.ApprovalRef) (<-chan struct{}, func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.m == nil {
		w.m = map[store.ApprovalRef]*approvalWait{}
	}
	e, ok := w.m[ref]
	if !ok {
		e = &approvalWait{ch: make(chan struct{})}
		w.m[ref] = e
	}
	e.waiters++
	return e.ch, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.m[ref] != e {
			return
		}
		if e.waiters--; e.waiters == 0 {
			delete(w.m, ref)
		}
	}
}

func (w *approvalWaiters) wake(ref store.ApprovalRef) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if e, ok := w.m[ref]; ok {
		close(e.ch)
		delete(w.m, ref)
	}
}

func (w *approvalWaiters) refs() []store.ApprovalRef {
	w.mu.Lock()
	defer w.mu.Unlock()
	refs := make([]store.ApprovalRef, 0, len(w.m))
	for ref := range w.m {
		refs = append(refs, ref)
	}
	return refs
}

// pendingApprovals reports the number of pending approvals of every agent
// when metrics are scraped.
type pendingApprovals struct {
	store ApprovalStore
}

var pendingApprovalsDesc = prometheus.NewDesc("kap_approvals_pending",
	"Tool calls awaiting a decision, by agent.", []string{"namespace", "agent"}, nil)

func (p *pendingApprovals) Describe(ch chan<- *prometheus.Desc) { ch <- pendingApprovalsDesc }

func (p *pendingApprovals) Collect(ch chan<- prometheus.Metric) {
	if p.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	counts, err := p.store.PendingApprovals(ctx)
	if err != nil {
		ch <- prometheus.NewInvalidMetric(pendingApprovalsDesc, err)
		return
	}
	for _, c := range counts {
		ch <- prometheus.MustNewConstMetric(pendingApprovalsDesc, prometheus.GaugeValue, float64(c.Pending), c.Namespace, c.Agent)
	}
}

// SidecarHandler serves the approval endpoints of sidecars. A sidecar can
// only request and read approvals of its own agent.
func (a *Approvals) SidecarHandler(auth Authenticator, pods *PodVerifier) http.Handler {
	h := &approvalsHandler{approvals: a, auth: auth, pods: pods}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+approval.Path, h.request)
	mux.HandleFunc("GET "+approval.Path+"/{id}", h.get)
	mux.HandleFunc("POST "+approval.Path+"/{id}/use", h.use)
	mux.HandleFunc("POST "+approval.Path+"/{id}/cancel", h.cancel)
	return mux
}

type approvalsHandler struct {
	approvals *Approvals
	auth      Authenticator
	pods      *PodVerifier
}

func (h *approvalsHandler) request(w http.ResponseWriter, r *http.Request) {
	log := h.approvals.log()
	caller, agentName, ok := identify(w, r, h.auth, h.pods, log)
	if !ok {
		return
	}
	var body approval.Request
	data, err := io.ReadAll(io.LimitReader(r.Body, maxApprovalRequest+1))
	if err != nil {
		http.Error(w, "reading the request failed", http.StatusBadRequest)
		return
	}
	if len(data) > maxApprovalRequest {
		http.Error(w, fmt.Sprintf("approval requests are limited to %d bytes", maxApprovalRequest), http.StatusRequestEntityTooLarge)
		return
	}
	if err := json.Unmarshal(data, &body); err != nil {
		http.Error(w, "invalid approval request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if u := body.User; u != nil && (u.Subject == "" || len(u.Issuer)+len(u.Subject)+len(u.Name) > maxApprovalUser) {
		http.Error(w, "the user of the approval request is invalid", http.StatusBadRequest)
		return
	}
	if body.ToolServer == "" || body.Tool == "" || len(body.Rules) == 0 || len(body.Rules) > maxApprovalRules {
		http.Error(w, fmt.Sprintf("an approval request names a tool server, a tool and 1 to %d rules", maxApprovalRules), http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	agent := &kapv1alpha1.Agent{}
	if err := h.approvals.Reader.Get(ctx, types.NamespacedName{Namespace: caller.Namespace, Name: agentName}, agent); err != nil {
		http.Error(w, "the agent could not be read", http.StatusServiceUnavailable)
		return
	}
	rules, timeout, err := h.approvals.resolveRules(ctx, agent, body.Rules)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if len(rules) == 0 {
		http.Error(w, "none of the rules requires approval of the agent's tool calls anymore", http.StatusConflict)
		return
	}
	ap, created, err := h.approvals.Store.RequestApproval(ctx, store.ApprovalRequest{
		Namespace: caller.Namespace, Agent: agentName, Run: body.Run, User: body.User, Pod: caller.PodName, ServiceAccount: caller.ServiceAccount,
		ToolServer: body.ToolServer, Tool: body.Tool, Arguments: body.Arguments, Rules: rules, Timeout: timeout,
	})
	if err != nil {
		log.Error("recording an approval request failed", "namespace", caller.Namespace, "agent", agentName, "error", err)
		http.Error(w, "the approval request could not be recorded", http.StatusServiceUnavailable)
		return
	}
	if created {
		h.approvals.requested(ctx, ap)
	}
	writeApprovalStatus(w, http.StatusOK, ap)
}

// resolveRules looks up the RequireApproval rules that a sidecar reports, and
// returns those that still apply to the agent with the shortest of their
// timeouts. Rules that changed since the sidecar's configuration was built
// are ignored.
func (a *Approvals) resolveRules(ctx context.Context, agent *kapv1alpha1.Agent, refs []policy.RuleRef) ([]recordsv1alpha1.ApprovalRule, time.Duration, error) {
	var rules []recordsv1alpha1.ApprovalRule
	timeout := kapv1alpha1.MaxApprovalTimeout
	policies := map[string]*kapv1alpha1.AgentPolicy{}
	for _, ref := range refs {
		ns, name, ok := strings.Cut(ref.Policy, "/")
		if !ok || ns != agent.Namespace {
			continue
		}
		p, seen := policies[name]
		if !seen {
			p = &kapv1alpha1.AgentPolicy{}
			if err := a.Reader.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, p); err != nil {
				if client.IgnoreNotFound(err) != nil {
					return nil, 0, errors.New("the policies could not be read")
				}
				p = nil
			}
			policies[name] = p
		}
		if p == nil || p.Spec.Mode == kapv1alpha1.PolicyModeDryRun || !policySelects(p, agent) {
			continue
		}
		i := slices.IndexFunc(p.Spec.Rules, func(r kapv1alpha1.PolicyRule) bool { return r.Name == ref.Rule })
		if i < 0 || p.Spec.Rules[i].Action != kapv1alpha1.RuleActionRequireApproval {
			continue
		}
		rule := &p.Spec.Rules[i]
		ar := recordsv1alpha1.ApprovalRule{Policy: name, Rule: rule.Name, Message: rule.Message}
		if rule.Approval != nil {
			ar.Reviewers = rule.Approval.Reviewers
		}
		rules = append(rules, ar)
		timeout = min(timeout, policy.ApprovalTimeout(rule))
	}
	return rules, timeout, nil
}

func policySelects(p *kapv1alpha1.AgentPolicy, agent *kapv1alpha1.Agent) bool {
	sel, err := metav1.LabelSelectorAsSelector(&p.Spec.AgentSelector)
	return err == nil && sel.Matches(labels.Set(agent.Labels))
}

func (h *approvalsHandler) get(w http.ResponseWriter, r *http.Request) {
	caller, agentName, ok := identify(w, r, h.auth, h.pods, h.approvals.log())
	if !ok {
		return
	}
	var wait time.Duration
	if v := r.URL.Query().Get("wait"); v != "" {
		var err error
		if wait, err = time.ParseDuration(v); err != nil || wait < 0 {
			http.Error(w, "invalid wait duration", http.StatusBadRequest)
			return
		}
	}
	ctx := r.Context()
	ref := store.ApprovalRef{Namespace: caller.Namespace, ID: r.PathValue("id")}
	deadline := time.Now().Add(min(wait, maxApprovalWait))
	for {
		ap, done, ok := h.await(w, r, ref, agentName, deadline)
		if !ok {
			return
		}
		if done {
			writeApprovalStatus(w, http.StatusOK, ap)
			return
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// await reads an approval and, while it is pending, waits until it may have
// changed or the deadline passes. done reports that the approval is decided
// or the deadline passed.
func (h *approvalsHandler) await(w http.ResponseWriter, r *http.Request, ref store.ApprovalRef, agent string,
	deadline time.Time) (ap *store.Approval, done, ok bool) {
	changed, stop := h.approvals.waiters.wait(ref)
	defer stop()
	ap, ok = h.read(w, r, ref, agent)
	if !ok {
		return nil, false, false
	}
	remaining := time.Until(deadline)
	if ap.State != recordsv1alpha1.ApprovalPending || remaining <= 0 {
		return ap, true, true
	}
	// A pending approval expires on its own at ExpiresAt.
	timer := time.NewTimer(min(remaining, time.Until(ap.ExpiresAt)+10*time.Millisecond))
	defer timer.Stop()
	select {
	case <-changed:
	case <-timer.C:
	case <-r.Context().Done():
	}
	return ap, false, true
}

// read returns an approval of the agent, or writes the error response.
func (h *approvalsHandler) read(w http.ResponseWriter, r *http.Request, ref store.ApprovalRef, agent string) (*store.Approval, bool) {
	ap, err := h.approvals.Store.GetApproval(r.Context(), ref.Namespace, ref.ID)
	switch {
	case errors.Is(err, store.ErrApprovalNotFound) || (err == nil && ap.Agent != agent):
		http.Error(w, "approval not found", http.StatusNotFound)
		return nil, false
	case err != nil:
		h.approvals.log().Error("reading an approval failed", "namespace", ref.Namespace, "approval", ref.ID, "error", err)
		http.Error(w, "the approval could not be read", http.StatusServiceUnavailable)
		return nil, false
	}
	return ap, true
}

func (h *approvalsHandler) use(w http.ResponseWriter, r *http.Request) {
	caller, agentName, ok := identify(w, r, h.auth, h.pods, h.approvals.log())
	if !ok {
		return
	}
	ref := store.ApprovalRef{Namespace: caller.Namespace, ID: r.PathValue("id")}
	if _, ok := h.read(w, r, ref, agentName); !ok {
		return
	}
	ap, err := h.approvals.Store.UseApproval(r.Context(), ref.Namespace, ref.ID)
	switch {
	case errors.Is(err, store.ErrApprovalNotUsable):
		writeApprovalStatus(w, http.StatusConflict, ap)
	case err != nil:
		h.approvals.log().Error("using an approval failed", "namespace", ref.Namespace, "approval", ref.ID, "error", err)
		http.Error(w, "the approval could not be used", http.StatusServiceUnavailable)
	default:
		writeApprovalStatus(w, http.StatusOK, ap)
	}
}

func (h *approvalsHandler) cancel(w http.ResponseWriter, r *http.Request) {
	caller, agentName, ok := identify(w, r, h.auth, h.pods, h.approvals.log())
	if !ok {
		return
	}
	var body approval.CancelRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
		http.Error(w, "invalid cancellation: "+err.Error(), http.StatusBadRequest)
		return
	}
	ref := store.ApprovalRef{Namespace: caller.Namespace, ID: r.PathValue("id")}
	if _, ok := h.read(w, r, ref, agentName); !ok {
		return
	}
	ctx := r.Context()
	ap, err := h.approvals.Store.CancelApproval(ctx, ref.Namespace, ref.ID, truncate(body.Reason, 1024))
	switch {
	case errors.Is(err, store.ErrApprovalNotPending):
		writeApprovalStatus(w, http.StatusOK, ap)
	case err != nil:
		h.approvals.log().Error("canceling an approval failed", "namespace", ref.Namespace, "approval", ref.ID, "error", err)
		http.Error(w, "the approval could not be canceled", http.StatusServiceUnavailable)
	default:
		h.approvals.changed(ctx, ap)
		writeApprovalStatus(w, http.StatusOK, ap)
	}
}

func writeApprovalStatus(w http.ResponseWriter, code int, ap *store.Approval) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(approval.Status{
		ID: ap.ID, State: ap.State, ExpiresAt: ap.ExpiresAt, Reviewer: ap.Reviewer, Reason: ap.Reason, Used: ap.UsedAt != nil,
	})
}

// truncate shortens s to at most n bytes without splitting a character.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
