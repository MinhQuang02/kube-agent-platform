package budget

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
)

// ledger is a fake server that allocates a cost limit in fixed grants.
type ledger struct {
	mu       sync.Mutex
	limit    int64
	grant    int64
	consumed int64
	// others is what other pods consumed.
	others    int64
	allocated int64
	period    time.Time
	calls     int
	claims    []Claim
	err       error
	// unavailable lets single claims fail.
	unavailable bool
	// before is called before every request.
	before func()
	now    func() time.Time
}

func (l *ledger) Lease(_ context.Context, claims []Claim) ([]Grant, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.before != nil {
		l.before()
	}
	l.calls++
	l.claims = append(l.claims, claims...)
	if l.err != nil {
		return nil, l.err
	}
	var out []Grant
	for _, c := range claims {
		if l.unavailable {
			out = append(out, Grant{Budget: c.Budget, Error: "the budget ledger is unavailable", Unavailable: true})
			continue
		}
		l.consumed = max(l.consumed, c.Consumed.CostMicros)
		g := Grant{Budget: c.Budget, PeriodStart: l.period, PeriodEnd: l.period.Add(24 * time.Hour), ExpiresAt: l.now().Add(2 * time.Minute)}
		if c.Release {
			l.allocated = l.consumed
		} else {
			remaining := l.limit - l.consumed - l.others
			l.allocated = l.consumed + min(l.grant, max(remaining, 0))
			g.Exhausted = remaining <= 0
		}
		g.Usage.CostMicros, g.LimitCostMicros = l.consumed+l.others, &l.limit
		alloc := l.allocated
		g.AllocatedCostMicros = &alloc
		out = append(out, g)
	}
	return out, nil
}

func newTestManager(l *ledger, budgets ...Budget) (*Manager, *time.Time) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	l.period = time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	m := NewManager(l, nil)
	m.now = func() time.Time { return now }
	m.Update(budgets)
	return m, &now
}

func TestAdmitWithinLease(t *testing.T) {
	l := &ledger{limit: 1000, grant: 300}
	m, _ := newTestManager(l, Budget{Name: "team", Enforce: true})
	ctx := context.Background()

	// The first call acquires a lease; later calls spend it locally.
	for range 3 {
		if d := m.Admit(ctx); d != nil {
			t.Fatalf("denied: %+v", d)
		}
		m.Record(10, money.Micros(90))
	}
	if l.calls != 1 {
		t.Errorf("lease requests = %d, want 1", l.calls)
	}
	// The allocation of 300 is spent after the fourth call; the next call
	// renews and reports the consumption.
	m.Record(10, money.Micros(90))
	if d := m.Admit(ctx); d != nil {
		t.Fatalf("denied after renewal: %+v", d)
	}
	if l.calls != 2 || l.consumed != 360 {
		t.Errorf("calls = %d, consumed reported = %d", l.calls, l.consumed)
	}
}

func TestAdmitDeniesExhaustedBudget(t *testing.T) {
	l := &ledger{limit: 200, grant: 150}
	m, now := newTestManager(l, Budget{Name: "team", Enforce: true})
	ctx := context.Background()
	if d := m.Admit(ctx); d != nil {
		t.Fatal(d)
	}
	m.Record(5, money.Micros(150))
	if d := m.Admit(ctx); d != nil {
		t.Fatalf("the remaining 50 should be allocated: %+v", d)
	}
	m.Record(5, money.Micros(60))
	d := m.Admit(ctx)
	if d == nil || d.Budget != "team" {
		t.Fatalf("exhausted budget admitted a call: %+v", d)
	}
	calls := l.calls
	// Exhaustion is remembered without asking the server for every call.
	if d := m.Admit(ctx); d == nil {
		t.Fatal("exhausted budget admitted a call")
	}
	if l.calls != calls {
		t.Errorf("server asked %d more times", l.calls-calls)
	}
	// A raised limit takes effect once the exhaustion is checked again.
	l.mu.Lock()
	l.limit = 1000
	l.mu.Unlock()
	*now = now.Add(exhaustedRetry)
	if d := m.Admit(ctx); d != nil {
		t.Errorf("denied after the limit was raised: %+v", d)
	}
}

func TestAdmitIgnoresTrackingBudgets(t *testing.T) {
	l := &ledger{limit: 0, grant: 100}
	m, _ := newTestManager(l, Budget{Name: "observed", Enforce: false})
	if d := m.Admit(context.Background()); d != nil {
		t.Errorf("a budget that only tracks usage denied a call: %+v", d)
	}
	if l.calls != 0 {
		t.Error("admission waited for the server")
	}
}

func TestAdmitFailsClosedWithoutServer(t *testing.T) {
	l := &ledger{limit: 1000, grant: 100, err: errors.New("connection refused")}
	m, _ := newTestManager(l, Budget{Name: "team", Enforce: true})
	d := m.Admit(context.Background())
	if d == nil {
		t.Fatal("call admitted without a lease")
	}
	if want := `budget "team" could not be checked: connection refused`; d.Reason != want {
		t.Errorf("reason = %q", d.Reason)
	}
}

func TestLeaseOutlivesServerOutage(t *testing.T) {
	l := &ledger{limit: 1000, grant: 500}
	m, _ := newTestManager(l, Budget{Name: "team", Enforce: true})
	ctx := context.Background()
	if d := m.Admit(ctx); d != nil {
		t.Fatal(d)
	}
	l.mu.Lock()
	l.err = errors.New("unavailable")
	l.mu.Unlock()
	m.Record(1, money.Micros(100))
	if d := m.Admit(ctx); d != nil {
		t.Errorf("call within the current lease denied during an outage: %+v", d)
	}
}

func TestRenewalReportsCumulativeConsumption(t *testing.T) {
	l := &ledger{limit: 1000, grant: 100}
	m, _ := newTestManager(l, Budget{Name: "team", Enforce: true})
	ctx := context.Background()
	m.Admit(ctx)
	m.Record(1, money.Micros(100))
	m.Admit(ctx)
	m.Record(1, money.Micros(50))
	m.renew(ctx, []string{"team"}, func(*state, time.Time) bool { return true })
	var consumed []int64
	for _, c := range l.claims {
		consumed = append(consumed, c.Consumed.CostMicros)
	}
	if len(consumed) != 3 || consumed[0] != 0 || consumed[1] != 100 || consumed[2] != 150 {
		t.Errorf("reported consumption = %v", consumed)
	}
}

func TestNewPeriodStartsFromZero(t *testing.T) {
	l := &ledger{limit: 200, grant: 200}
	m, now := newTestManager(l, Budget{Name: "team", Enforce: true})
	ctx := context.Background()
	m.Admit(ctx)
	m.Record(1, money.Micros(200))
	if d := m.Admit(ctx); d == nil {
		t.Fatal("exhausted budget admitted a call")
	}
	// The next day, the server starts a new period.
	*now = now.Add(24 * time.Hour)
	l.mu.Lock()
	l.period = l.period.Add(24 * time.Hour)
	l.consumed, l.allocated = 0, 0
	l.mu.Unlock()
	if d := m.Admit(ctx); d != nil {
		t.Fatalf("denied in a new period: %+v", d)
	}
	last := l.claims[len(l.claims)-1]
	if last.Consumed.CostMicros != 200 || last.PeriodStart.Day() != 19 {
		t.Errorf("claim = %+v; the old period's consumption must be reported with it", last)
	}
	if st := m.Status()[0]; st.Consumed.CostMicros != 0 {
		t.Errorf("consumption in the new period = %d", st.Consumed.CostMicros)
	}
}

func TestConcurrentAdmissionsShareRenewal(t *testing.T) {
	l := &ledger{limit: 100000, grant: 1000}
	m, _ := newTestManager(l, Budget{Name: "team", Enforce: true})
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if d := m.Admit(context.Background()); d != nil {
				t.Errorf("denied: %+v", d)
			}
		})
	}
	wg.Wait()
	if l.calls > 2 {
		t.Errorf("lease requests = %d for concurrent admissions", l.calls)
	}
}

func TestRunReleasesLeases(t *testing.T) {
	l := &ledger{limit: 1000, grant: 300}
	m, _ := newTestManager(l, Budget{Name: "team", Enforce: true})
	m.Admit(context.Background())
	m.Record(1, money.Micros(40))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	cancel()
	<-done
	last := l.claims[len(l.claims)-1]
	if !last.Release || last.Consumed.CostMicros != 40 {
		t.Errorf("final claim = %+v", last)
	}
	if l.allocated != 40 {
		t.Errorf("allocation after release = %d", l.allocated)
	}
}

func TestReleaseIsRetried(t *testing.T) {
	for _, tt := range []struct {
		name string
		// failures are the results of the first attempts.
		failures []func(*ledger)
		attempts int
		reported bool
	}{
		{name: "after the server was unreachable", attempts: 3, reported: true,
			failures: []func(*ledger){func(l *ledger) { l.err = errors.New("connection refused") }, func(l *ledger) { l.unavailable = true }}},
		{name: "unless it is refused", attempts: 1,
			failures: []func(*ledger){func(l *ledger) { l.err = fmt.Errorf("%w: the agent does not exist", ErrRefused) }}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := &ledger{limit: 1000, grant: 300}
				m, _ := newTestManager(l, Budget{Name: "team", Enforce: true})
				m.Admit(t.Context())
				m.Record(1, money.Micros(40))
				l.calls, l.before = 0, func() {
					l.err, l.unavailable = nil, false
					if l.calls < len(tt.failures) {
						tt.failures[l.calls](l)
					}
				}
				m.release()
				if l.calls != tt.attempts {
					t.Errorf("the leases were released %d times, want %d", l.calls, tt.attempts)
				}
				if reported := l.consumed == 40; reported != tt.reported {
					t.Errorf("reported consumption = %d", l.consumed)
				}
			})
		})
	}
}

func TestReleaseEndsWithoutAServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &ledger{limit: 1000, grant: 300}
		m, _ := newTestManager(l, Budget{Name: "team", Enforce: true})
		m.Admit(t.Context())
		l.err = errors.New("connection refused")
		start := time.Now()
		m.release()
		if elapsed := time.Since(start); elapsed != releaseTimeout {
			t.Errorf("the release ended after %s, want %s", elapsed, releaseTimeout)
		}
	})
}

func TestUpdateKeepsState(t *testing.T) {
	l := &ledger{limit: 1000, grant: 300}
	m, _ := newTestManager(l, Budget{Name: "team", Enforce: true})
	m.Admit(context.Background())
	m.Record(1, money.Micros(10))
	m.Update([]Budget{{Name: "team", Enforce: false}, {Name: "org", Enforce: true}})
	st := m.Status()
	if len(st) != 2 || st[0].Consumed.CostMicros != 10 || st[0].Enforced || st[1].Budget != "org" {
		t.Errorf("status = %+v", st)
	}
}

func fallbackTo(percent int32, model string, replace ...string) *kapv1alpha1.ModelFallback {
	return &kapv1alpha1.ModelFallback{AtPercent: percent, Models: []kapv1alpha1.ModelReplacement{{Provider: "openai", Replace: replace, With: model}}}
}

func TestFallback(t *testing.T) {
	l := &ledger{limit: 1000, grant: 1000}
	m, now := newTestManager(l, Budget{Name: "team", Enforce: true, Fallback: fallbackTo(0, "mini", "large*")})
	ctx := context.Background()
	check := func(provider, model, want, wantBudget string) {
		t.Helper()
		if got, budget := m.Fallback(provider, model); got != want || budget != wantBudget {
			t.Errorf("Fallback(%s, %s) = %q, %q, want %q, %q", provider, model, got, budget, want, wantBudget)
		}
	}
	check("openai", "large", "large", "")
	m.Admit(ctx)
	m.Record(1, money.Micros(799))
	check("openai", "large", "large", "")

	// The pod's own usage counts before it is reported.
	m.Record(1, money.Micros(1))
	check("openai", "large", "mini", "team")
	check("openai", "large-2", "mini", "team")
	check("openai", "other", "other", "")
	check("openai", "mini", "mini", "")
	check("anthropic", "large", "large", "")
	if !m.Status()[0].Fallback {
		t.Error("the status does not report the fallback")
	}

	// It is not counted twice once the server knows it.
	m.renew(ctx, []string{"team"}, func(*state, time.Time) bool { return true })
	if used := m.budgets["team"].usage.CostMicros; used != 800 {
		t.Fatalf("usage = %d", used)
	}
	check("openai", "large", "mini", "team")

	*now = now.Add(24 * time.Hour)
	check("openai", "large", "large", "")
}

func TestFallbackCountsOtherPods(t *testing.T) {
	l := &ledger{limit: 1000, grant: 100, others: 850}
	m, _ := newTestManager(l, Budget{Name: "team", Fallback: fallbackTo(90, "mini")})
	m.renew(context.Background(), []string{"team"}, (*state).needsRenewal)
	if model, _ := m.Fallback("openai", "large"); model != "large" {
		t.Errorf("model = %q below the threshold", model)
	}
	m.Record(1, money.Micros(50))
	if model, budget := m.Fallback("openai", "large"); model != "mini" || budget != "team" {
		t.Errorf("model = %q, budget %q", model, budget)
	}
}

func TestFallbackOfSeveralBudgets(t *testing.T) {
	l := &ledger{limit: 100, grant: 100, others: 95}
	// Each budget replaces a model once, whatever the order of the budgets, and
	// budgets that replace each other's models do not loop.
	m, _ := newTestManager(l,
		Budget{Name: "a", Fallback: fallbackTo(90, "small", "medium")},
		Budget{Name: "b", Fallback: fallbackTo(90, "medium", "large", "small")},
		Budget{Name: "c", Fallback: fallbackTo(99, "tiny")},
	)
	m.renew(context.Background(), []string{"a", "b", "c"}, (*state).needsRenewal)
	if model, budget := m.Fallback("openai", "large"); model != "small" || budget != "a" {
		t.Errorf("model = %q, budget %q", model, budget)
	}
}

func TestFallbackAppliesFirstMatch(t *testing.T) {
	b := Budget{Fallback: &kapv1alpha1.ModelFallback{Models: []kapv1alpha1.ModelReplacement{
		{Provider: "openai", Replace: []string{"large"}, With: "medium"},
		{Provider: "openai", Replace: []string{"medium"}, With: "small"},
	}}}
	if got := b.replacement("openai", "large"); got != "medium" {
		t.Errorf("large is replaced with %q", got)
	}
	if got := b.replacement("openai", "medium"); got != "small" {
		t.Errorf("medium is replaced with %q", got)
	}
}
