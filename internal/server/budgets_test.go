package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/budget"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

type fakeLedger struct {
	mu       sync.Mutex
	requests []store.LeaseRequest
	result   store.LeaseResult
	usage    []store.BudgetUsage
	alerted  map[string]int
	err      error
}

func (f *fakeLedger) Lease(_ context.Context, req store.LeaseRequest) (store.LeaseResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, req)
	return f.result, f.err
}

func (f *fakeLedger) BudgetUsage(context.Context, string, time.Time) ([]store.BudgetUsage, error) {
	return f.usage, f.err
}

func (f *fakeLedger) MarkAlerted(_ context.Context, uid, subject string, _ time.Time, percent int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.alerted == nil {
		f.alerted = map[string]int{}
	}
	key := uid + "/" + subject
	if f.alerted[key] >= percent {
		return false, nil
	}
	f.alerted[key] = percent
	return true, nil
}

func budgets() []client.Object {
	return []client.Object{
		&kapv1beta1.AgentBudget{
			ObjectMeta: metav1.ObjectMeta{Name: "team", Namespace: "team-a", UID: "uid-team", Generation: 2},
			Spec: kapv1beta1.AgentBudgetSpec{
				Period: kapv1beta1.BudgetPeriodDaily,
				Limit:  kapv1beta1.BudgetLimit{Cost: ptr.To(kapv1beta1.Money("10.00")), Tokens: ptr.To[int64](1000000)},
				Scope:  kapv1beta1.BudgetScopeShared, AlertThresholds: []int32{50, 80},
			},
		},
		&kapv1beta1.AgentBudget{
			ObjectMeta: metav1.ObjectMeta{Name: "per-agent", Namespace: "team-a", UID: "uid-per-agent"},
			Spec: kapv1beta1.AgentBudgetSpec{
				Period: kapv1beta1.BudgetPeriodMonthly, Scope: kapv1beta1.BudgetScopePerAgent,
				Limit:       kapv1beta1.BudgetLimit{Tokens: ptr.To[int64](500)},
				OnExhausted: kapv1beta1.ExhaustionActionAlert,
			},
		},
		&kapv1beta1.AgentBudget{
			ObjectMeta: metav1.ObjectMeta{Name: "dev-only", Namespace: "team-a", UID: "uid-dev"},
			Spec: kapv1beta1.AgentBudgetSpec{
				AgentSelector: metav1.LabelSelector{MatchLabels: map[string]string{"tier": "dev"}},
				Period:        kapv1beta1.BudgetPeriodDaily, Limit: kapv1beta1.BudgetLimit{Tokens: ptr.To[int64](1)},
			},
		},
	}
}

var leaseNow = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

func newLeasesHandler(t *testing.T, ledger Ledger) *LeasesHandler {
	t.Helper()
	ch, c := newHandler(t)
	for _, obj := range budgets() {
		if err := c.Create(context.Background(), obj); err != nil {
			t.Fatal(err)
		}
	}
	return &LeasesHandler{Auth: ch.Auth, Pods: ch.Pods, Reader: c, Ledger: ledger, now: func() time.Time { return leaseNow }}
}

func postLeases(h http.Handler, token string, claims ...budget.Claim) (*httptest.ResponseRecorder, []budget.Grant) {
	body, _ := json.Marshal(LeaseRequestBody{Claims: claims})
	req := httptest.NewRequest(http.MethodPost, LeasesPath, strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var resp LeaseResponseBody
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	return w, resp.Grants
}

func TestLeasesHandlerGrants(t *testing.T) {
	alloc := int64(500000)
	ledger := &fakeLedger{result: store.LeaseResult{AllocatedCost: &alloc, ExpiresAt: leaseNow.Add(LeaseTTL), UsedCost: 8000000, UsedTokens: 300}}
	h := newLeasesHandler(t, ledger)

	w, grants := postLeases(h, "agent",
		budget.Claim{Budget: "team", Consumed: budget.Amount{CostMicros: 1200, Tokens: 300}},
		budget.Claim{Budget: "per-agent", PeriodStart: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), Release: true},
		budget.Claim{Budget: "dev-only"},
		budget.Claim{Budget: "missing"},
	)
	if w.Code != http.StatusOK || len(grants) != 4 {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	if g := grants[0]; g.Error != "" || *g.AllocatedCostMicros != alloc || !g.PeriodStart.Equal(time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)) ||
		!g.PeriodEnd.Equal(time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("shared budget grant = %+v", g)
	}
	if g := grants[0]; g.Usage != (budget.Amount{CostMicros: 8000000, Tokens: 300}) || *g.LimitCostMicros != 10000000 || *g.LimitTokens != 1000000 {
		t.Errorf("usage and limits of the grant = %+v", g)
	}
	if grants[2].Error != "the budget does not apply to the agent" || grants[3].Error != "budget not found" || grants[3].Unavailable {
		t.Errorf("errors = %q, %q", grants[2].Error, grants[3].Error)
	}

	if len(ledger.requests) != 2 {
		t.Fatalf("ledger requests = %+v", ledger.requests)
	}
	shared, perAgent := ledger.requests[0], ledger.requests[1]
	if shared.BudgetUID != "uid-team" || shared.Subject != "" || shared.Holder != "uid-1" || shared.Agent != "triage" ||
		*shared.LimitCost != 10000000 || *shared.LimitTokens != 1000000 || shared.ConsumedCost != 1200 || shared.TTL != LeaseTTL {
		t.Errorf("shared request = %+v", shared)
	}
	if perAgent.Subject != "triage" || perAgent.LimitCost != nil || !perAgent.Release ||
		!perAgent.PeriodStart.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || perAgent.ClaimPeriod.Month() != time.November {
		t.Errorf("per-agent request = %+v", perAgent)
	}
}

func TestLeasesHandlerFailures(t *testing.T) {
	h := newLeasesHandler(t, nil)
	_, grants := postLeases(h, "agent", budget.Claim{Budget: "team"})
	if len(grants) != 1 || !strings.Contains(grants[0].Error, "no database") {
		t.Errorf("without a ledger: %+v", grants)
	}

	h = newLeasesHandler(t, &fakeLedger{err: errors.New("connection reset")})
	_, grants = postLeases(h, "agent", budget.Claim{Budget: "team"})
	if len(grants) != 1 || grants[0].Error != "the budget ledger is unavailable" || !grants[0].Unavailable {
		t.Errorf("ledger failure: %+v", grants)
	}

	for _, tt := range []struct {
		token  string
		status int
	}{{"impostor", http.StatusForbidden}, {"unknown", http.StatusUnauthorized}} {
		if w, _ := postLeases(h, tt.token, budget.Claim{Budget: "team"}); w.Code != tt.status {
			t.Errorf("%s: status = %d", tt.token, w.Code)
		}
	}
	claims := make([]budget.Claim, maxClaims+1)
	if w, _ := postLeases(h, "agent", claims...); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("too many claims: status = %d", w.Code)
	}
}

func TestLeasesHandlerIgnoresFuturePeriods(t *testing.T) {
	ledger := &fakeLedger{}
	h := newLeasesHandler(t, ledger)
	postLeases(h, "agent", budget.Claim{Budget: "team", PeriodStart: leaseNow.AddDate(0, 0, 3)})
	if len(ledger.requests) != 1 || !ledger.requests[0].ClaimPeriod.IsZero() {
		t.Errorf("request = %+v", ledger.requests)
	}
}

type recordedEvent struct{ kind, reason, note string }

type fakeRecorder struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (f *fakeRecorder) Eventf(_ runtime.Object, _ runtime.Object, kind, reason, _ string, note string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, recordedEvent{kind, reason, fmt.Sprintf(note, args...)})
}

var _ events.EventRecorder = &fakeRecorder{}

func TestBudgetStatus(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(budgets()...).
		WithStatusSubresource(&kapv1beta1.AgentBudget{}).Build()
	ledger := &fakeLedger{usage: []store.BudgetUsage{{Subject: "", CostMicros: 8500000, Tokens: 1200}}}
	rec := &fakeRecorder{}
	bs := &BudgetStatus{Client: c, Ledger: ledger, Recorder: rec, now: func() time.Time { return leaseNow }}
	if err := bs.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	ab := &kapv1beta1.AgentBudget{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: "team"}, ab); err != nil {
		t.Fatal(err)
	}
	if ab.Status.Usage.Cost != "8.50" || ab.Status.Usage.Tokens != 1200 || !ab.Status.PeriodStart.Time.Equal(time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("status = %+v", ab.Status)
	}
	if cond := meta.FindStatusCondition(ab.Status.Conditions, kapv1beta1.ConditionExhausted); cond == nil || cond.Status != metav1.ConditionFalse {
		t.Errorf("exhausted condition = %+v", cond)
	}
	// Usage of 85% of the team budget crosses its 80% threshold; the lower
	// threshold is not reported separately. The fake ledger reports the same
	// usage for the other budgets, which exhausts them.
	want := map[recordedEvent]bool{
		{"Warning", "BudgetThresholdReached", "Usage of all agents reached 80% of the limit"}:                                          true,
		{"Warning", "BudgetExhausted", "Usage of all agents reached 100% of the limit"}:                                                true,
		{"Warning", "BudgetExhausted", "Usage of all agents reached 100% of the limit; model calls are blocked until the period ends"}: true,
	}
	if len(rec.events) != len(want) {
		t.Fatalf("events = %+v", rec.events)
	}
	for _, e := range rec.events {
		if !want[e] {
			t.Errorf("unexpected event %+v", e)
		}
	}

	// The per-agent budget of 500 tokens is exhausted.
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: "per-agent"}, ab); err != nil {
		t.Fatal(err)
	}
	cond := meta.FindStatusCondition(ab.Status.Conditions, kapv1beta1.ConditionExhausted)
	if cond == nil || cond.Status != metav1.ConditionTrue || strings.Contains(cond.Message, "blocked") {
		t.Errorf("exhausted condition of an alerting budget = %+v", cond)
	}

	// Thresholds are reported once per period.
	if err := bs.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rec.events) != 3 {
		t.Errorf("events after a second sync = %+v", rec.events)
	}
}

// Alerts compare the metrics of budgets, so they must not resolve because the ledger
// cannot be read.
func TestBudgetMetrics(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(budgets()[1]).
		WithStatusSubresource(&kapv1beta1.AgentBudget{}).Build()
	ledger := &fakeLedger{usage: []store.BudgetUsage{{Subject: "triage", Tokens: 400}, {Subject: "billing", Tokens: 20}}}
	bs := &BudgetStatus{Client: c, Ledger: ledger, Recorder: &fakeRecorder{}, now: func() time.Time { return leaseNow }}
	reg := prometheus.NewRegistry()
	bs.RegisterMetrics(reg)
	ctx := context.Background()
	check := func(when string, samples ...string) {
		t.Helper()
		want := ""
		if len(samples) > 0 {
			want = "# HELP kap_budget_usage Usage of a budget in the current period, in US dollars for the cost dimension and tokens for the tokens dimension.\n" +
				"# TYPE kap_budget_usage gauge\n" + strings.Join(samples, "\n") + "\n"
		}
		if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "kap_budget_usage"); err != nil {
			t.Errorf("%s: %v", when, err)
		}
	}
	const (
		triage  = `kap_budget_usage{budget="per-agent",dimension="tokens",namespace="team-a",subject="triage"} 400`
		billing = `kap_budget_usage{budget="per-agent",dimension="tokens",namespace="team-a",subject="billing"} 20`
	)

	if err := bs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	check("after the first sync", billing, triage)

	ledger.err = errors.New("the database is unavailable")
	if err := bs.Sync(ctx); err == nil {
		t.Fatal("no error although the ledger cannot be read")
	}
	check("while the ledger cannot be read", billing, triage)

	// In a new period, agents without usage have no metrics.
	ledger.err, ledger.usage = nil, ledger.usage[1:]
	if err := bs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	check("after usage was reset", billing)

	if err := c.Delete(ctx, budgets()[1]); err != nil {
		t.Fatal(err)
	}
	if err := bs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	check("after the budget was deleted")
	if n, err := testutil.GatherAndCount(reg, "kap_budget_limit"); err != nil || n != 0 {
		t.Errorf("%d limits of deleted budgets, %v", n, err)
	}
}

func TestBundleBuilderBudgets(t *testing.T) {
	objs := append(objects(), budgets()...)
	objs = append(objs, &kapv1beta1.AgentBudget{
		ObjectMeta: metav1.ObjectMeta{Name: "broken", Namespace: "team-a"},
		Spec: kapv1beta1.AgentBudgetSpec{AgentSelector: metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
			{Key: "tier", Operator: "Bogus"},
		}}},
	}, &kapv1beta1.AgentBudget{ObjectMeta: metav1.ObjectMeta{Name: "elsewhere", Namespace: "team-b"}})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
	b := &BundleBuilder{Reader: c, Secrets: c}
	bundle, err := b.Build(context.Background(), "team-a", "triage", "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ref := range bundle.Budgets {
		got = append(got, ref.Name+map[bool]string{true: "+enforce", false: ""}[ref.Enforce])
	}
	// The budget with an invalid selector is passed on so that it fails
	// closed; budgets are sorted by name.
	if strings.Join(got, ",") != "broken+enforce,per-agent,team+enforce" {
		t.Errorf("budgets = %v", got)
	}

	again, _ := b.Build(context.Background(), "team-a", "triage", "")
	if again.Version != bundle.Version {
		t.Error("the version changed without a change in content")
	}
}

func TestBudgetStatusOfAFallback(t *testing.T) {
	ab := budgets()[0].(*kapv1beta1.AgentBudget)
	ab.Spec.AlertThresholds = []int32{50}
	ab.Spec.ModelFallback = &kapv1beta1.ModelFallback{Models: []kapv1beta1.ModelReplacement{{Provider: "openai", With: "gpt-5-mini"}}}
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(ab).WithStatusSubresource(ab).Build()
	ledger := &fakeLedger{usage: []store.BudgetUsage{{CostMicros: 7900000}}}
	rec := &fakeRecorder{}
	bs := &BudgetStatus{Client: c, Ledger: ledger, Recorder: rec, now: func() time.Time { return leaseNow }}
	sync := func() *metav1.Condition {
		t.Helper()
		if err := bs.Sync(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(context.Background(), client.ObjectKeyFromObject(ab), ab); err != nil {
			t.Fatal(err)
		}
		return meta.FindStatusCondition(ab.Status.Conditions, kapv1beta1.ConditionFallbackActive)
	}
	if cond := sync(); cond == nil || cond.Status != metav1.ConditionFalse || !strings.Contains(cond.Message, "80%") {
		t.Errorf("condition below the threshold = %+v", cond)
	}
	ledger.usage[0].CostMicros = 8000000
	if cond := sync(); cond == nil || cond.Status != metav1.ConditionTrue || !strings.Contains(cond.Message, "all agents") {
		t.Errorf("condition at the threshold = %+v", cond)
	}
	if e := rec.events[len(rec.events)-1]; e.reason != "BudgetThresholdReached" || e.note != "Usage of all agents reached 80% of the limit; models are replaced until the period ends" {
		t.Errorf("event = %+v", e)
	}
}
