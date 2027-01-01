// Package budget enforces AgentBudgets in the data plane with leases.
//
// A lease is an amount of a budget that the server allocates to one pod for
// the current period. The pod spends it locally, so model calls do not wait
// for the server, and reports its cumulative consumption whenever it renews
// the lease. Because reports are cumulative, a renewal that is retried after
// a failure is counted once.
package budget

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/match"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
)

// Amount is a quantity of model usage.
type Amount struct {
	CostMicros int64 `json:"costMicros"`
	Tokens     int64 `json:"tokens"`
}

// Claim asks for a lease of a budget and reports the consumption of the
// current period.
type Claim struct {
	Budget string `json:"budget"`
	// PeriodStart is the period the consumption belongs to; zero before the
	// first lease.
	PeriodStart time.Time `json:"periodStart,omitzero"`
	// Consumed is the cumulative consumption of the pod in the period.
	Consumed Amount `json:"consumed"`
	// Release returns the unused allocation instead of renewing it.
	Release bool `json:"release,omitempty"`
}

// Grant is the server's answer to a claim.
type Grant struct {
	Budget      string    `json:"budget"`
	PeriodStart time.Time `json:"periodStart"`
	PeriodEnd   time.Time `json:"periodEnd"`
	// Allocated is the cumulative amount the pod may consume in the period,
	// for each limited dimension; nil if the dimension has no limit.
	AllocatedCostMicros *int64    `json:"allocatedCostMicros,omitempty"`
	AllocatedTokens     *int64    `json:"allocatedTokens,omitempty"`
	ExpiresAt           time.Time `json:"expiresAt"`
	// Usage is the consumption of all pods that share the limit in the period,
	// including what the claim reported.
	Usage Amount `json:"usage,omitzero"`
	// LimitCostMicros and LimitTokens are the limits of the budget; nil if a
	// dimension has no limit.
	LimitCostMicros *int64 `json:"limitCostMicros,omitempty"`
	LimitTokens     *int64 `json:"limitTokens,omitempty"`
	// Exhausted reports that no further amount can be allocated.
	Exhausted bool `json:"exhausted,omitempty"`
	// Error explains why the claim could not be served, and Unavailable reports
	// that it may be served at another time.
	Error       string `json:"error,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

// ErrRefused is the error of claims that the server will not serve at another time
// either.
var ErrRefused = errors.New("the claims were refused")

// Client exchanges claims for grants with the server.
type Client interface {
	Lease(ctx context.Context, claims []Claim) ([]Grant, error)
}

// Budget is a budget that applies to the agent.
type Budget struct {
	Name string
	// Enforce blocks model calls when the budget is exhausted; otherwise the
	// budget only tracks usage.
	Enforce bool
	// Fallback replaces models once usage comes close to the limit.
	Fallback *kapv1alpha1.ModelFallback
}

// replacement returns the model that the budget's fallback names for a model.
func (b *Budget) replacement(provider, model string) string {
	for _, r := range b.Fallback.Models {
		if r.Provider == provider && (len(r.Replace) == 0 || match.AnyGlob(r.Replace, model)) {
			return r.With
		}
	}
	return model
}

const (
	leaseCheckInterval = 10 * time.Second
	// exhaustedRetry is how often an exhausted budget is checked again for a
	// raised limit or a new period.
	exhaustedRetry = 10 * time.Second
	// renewBefore renews leases this long before they expire.
	renewBefore = 45 * time.Second
	// lowWatermark renews a lease when less than this fraction of the last
	// grant remains.
	lowWatermark = 0.25
	syncTimeout  = 3 * time.Second
	// releaseTimeout is how long the final consumption is reported. It suffices to
	// notice a lost server and to reach another one, and is shorter than the default
	// termination grace period of pods.
	releaseTimeout       = 25 * time.Second
	releaseRetryInterval = time.Second
)

type state struct {
	budget Budget

	periodStart, periodEnd time.Time
	consumed               Amount
	reported               Amount
	allocCost, allocTokens *int64
	lastGrant              Amount
	// usage is the consumption of all pods at the last grant.
	usage                  Amount
	limitCost, limitTokens *int64
	expires                time.Time
	exhausted              bool
	checked                time.Time
	err                    string

	// renewing is closed when the renewal in flight completes.
	renewing chan struct{}
}

// available reports whether the allocation covers further consumption.
func (s *state) available(now time.Time) bool {
	if s.expires.IsZero() || !now.Before(s.expires) || !now.Before(s.periodEnd) {
		return false
	}
	if s.allocCost != nil && s.consumed.CostMicros >= *s.allocCost {
		return false
	}
	if s.allocTokens != nil && s.consumed.Tokens >= *s.allocTokens {
		return false
	}
	return true
}

// fallbackActive reports whether usage has reached the percentage of the limit from
// which on models are replaced. It counts what the pod consumed since the last grant,
// and what other pods had reported by then.
func (s *state) fallbackActive(now time.Time) bool {
	if s.budget.Fallback == nil || !now.Before(s.periodEnd) {
		return false
	}
	percent := s.budget.Fallback.AtPercent
	if percent == 0 {
		percent = kapv1alpha1.DefaultFallbackPercent
	}
	reached := func(limit *int64, used int64) bool {
		return limit != nil && float64(used)*100 >= float64(*limit)*float64(percent)
	}
	return reached(s.limitCost, s.usage.CostMicros+s.consumed.CostMicros-s.reported.CostMicros) ||
		reached(s.limitTokens, s.usage.Tokens+s.consumed.Tokens-s.reported.Tokens)
}

func (s *state) needsRenewal(now time.Time) bool {
	if s.expires.IsZero() || now.Add(renewBefore).After(s.expires) || !now.Before(s.periodEnd) {
		return true
	}
	if s.consumed != s.reported && now.Sub(s.checked) >= leaseCheckInterval {
		return true
	}
	low := func(alloc *int64, consumed, last int64) bool {
		return alloc != nil && last > 0 && float64(*alloc-consumed) < lowWatermark*float64(last)
	}
	return low(s.allocCost, s.consumed.CostMicros, s.lastGrant.CostMicros) ||
		low(s.allocTokens, s.consumed.Tokens, s.lastGrant.Tokens)
}

// Manager tracks the leases of the agent's budgets.
type Manager struct {
	client Client
	log    *slog.Logger
	now    func() time.Time

	mu      sync.Mutex
	budgets map[string]*state
	order   []string
	wake    chan struct{}
}

// NewManager creates a manager that obtains leases through client.
func NewManager(client Client, log *slog.Logger) *Manager {
	if log == nil {
		log = slog.Default()
	}
	return &Manager{client: client, log: log, now: time.Now, budgets: map[string]*state{}, wake: make(chan struct{}, 1)}
}

// Update sets the budgets that apply to the agent. The state of budgets that
// remain is kept.
func (m *Manager) Update(budgets []Budget) {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := make(map[string]*state, len(budgets))
	order := make([]string, 0, len(budgets))
	for _, b := range budgets {
		st := m.budgets[b.Name]
		if st == nil {
			st = &state{}
		}
		st.budget = b
		next[b.Name] = st
		order = append(order, b.Name)
	}
	m.budgets, m.order = next, order
	m.signal()
}

func (m *Manager) signal() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Denial explains why a model call is refused.
type Denial struct {
	Budget string
	Reason string
}

// Admit decides whether a model call may proceed. It waits for the server only
// when an enforced budget has no allocation left.
func (m *Manager) Admit(ctx context.Context) *Denial {
	m.mu.Lock()
	var pending []string
	now := m.now()
	for _, name := range m.order {
		st := m.budgets[name]
		if !st.budget.Enforce || st.available(now) {
			continue
		}
		if st.exhausted && now.Sub(st.checked) < exhaustedRetry && now.Before(st.periodEnd) {
			m.mu.Unlock()
			return &Denial{Budget: name, Reason: fmt.Sprintf("budget %q is exhausted for the current period", name)}
		}
		pending = append(pending, name)
	}
	m.mu.Unlock()
	if len(pending) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	m.renew(ctx, pending, func(st *state, now time.Time) bool { return !st.available(now) })

	m.mu.Lock()
	defer m.mu.Unlock()
	now = m.now()
	for _, name := range pending {
		st := m.budgets[name]
		if st == nil || st.available(now) {
			continue
		}
		switch {
		case st.exhausted:
			return &Denial{Budget: name, Reason: fmt.Sprintf("budget %q is exhausted for the current period", name)}
		case st.err != "":
			return &Denial{Budget: name, Reason: fmt.Sprintf("budget %q could not be checked: %s", name, st.err)}
		default:
			return &Denial{Budget: name, Reason: fmt.Sprintf("budget %q has no allocation available", name)}
		}
	}
	return nil
}

// Fallback returns the model to call instead of a requested one, and the budget that
// replaces it. The budget is empty if the model is not replaced. If several budgets
// replace models, each applies once to the result of the others.
func (m *Manager) Fallback(provider, model string) (replacement, budget string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	applied := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for _, name := range m.order {
			st := m.budgets[name]
			if applied[name] || !st.fallbackActive(now) {
				continue
			}
			if next := st.budget.replacement(provider, model); next != model {
				model, budget = next, name
				applied[name], changed = true, true
			}
		}
	}
	return model, budget
}

// Record adds the usage of a completed model call to every budget.
func (m *Manager) Record(tokens int64, cost money.Micros) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	low := false
	for _, st := range m.budgets {
		// Usage after the end of the period is reported with the old period
		// and moved to the new one when the server answers the claim.
		st.consumed.CostMicros += int64(cost)
		st.consumed.Tokens += tokens
		low = low || st.needsRenewal(now)
	}
	if low {
		m.signal()
	}
}

// Run renews leases in the background until ctx is canceled, then releases
// them so that their unused amounts become available to other pods.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(leaseCheckInterval / 2)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			m.release()
			return
		case <-t.C:
		case <-m.wake:
		}
		m.mu.Lock()
		now := m.now()
		var due []string
		for _, name := range m.order {
			st := m.budgets[name]
			if st.renewing != nil {
				continue
			}
			if st.exhausted && now.Sub(st.checked) < exhaustedRetry && st.consumed == st.reported {
				continue
			}
			if st.needsRenewal(now) {
				due = append(due, name)
			}
		}
		m.mu.Unlock()
		if len(due) > 0 {
			rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			m.renew(rctx, due, (*state).needsRenewal)
			cancel()
		}
	}
}

// renew claims new leases for the named budgets that are still due when the
// lock is taken: another renewal may have completed since the caller checked.
// Concurrent renewals of a budget wait for the one in flight.
func (m *Manager) renew(ctx context.Context, names []string, due func(*state, time.Time) bool) {
	m.mu.Lock()
	var claims []Claim
	var waits []chan struct{}
	done := make(chan struct{})
	now := m.now()
	for _, name := range names {
		st := m.budgets[name]
		if st == nil {
			continue
		}
		if st.renewing != nil {
			waits = append(waits, st.renewing)
			continue
		}
		if !due(st, now) {
			continue
		}
		st.renewing = done
		claims = append(claims, Claim{Budget: name, PeriodStart: st.periodStart, Consumed: st.consumed})
	}
	m.mu.Unlock()

	if len(claims) > 0 {
		grants, err := m.client.Lease(ctx, claims)
		m.apply(claims, grants, err)
		close(done)
	}
	for _, w := range waits {
		select {
		case <-w:
		case <-ctx.Done():
			return
		}
	}
}

func (m *Manager) apply(claims []Claim, grants []Grant, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	byName := make(map[string]*Grant, len(grants))
	for i := range grants {
		byName[grants[i].Budget] = &grants[i]
	}
	for _, c := range claims {
		st := m.budgets[c.Budget]
		if st == nil {
			continue
		}
		st.renewing = nil
		st.checked = now
		g := byName[c.Budget]
		switch {
		case err != nil:
			st.err = err.Error()
			m.log.Warn("renewing budget lease failed", "budget", c.Budget, "error", err)
			continue
		case g == nil:
			st.err = "the server did not answer the claim"
			continue
		case g.Error != "":
			st.err = g.Error
			m.log.Warn("budget lease refused", "budget", c.Budget, "error", g.Error)
			continue
		}
		st.err = ""
		if !g.PeriodStart.Equal(c.PeriodStart) && !c.PeriodStart.IsZero() {
			// The server moved to a new period; consumption reported for the
			// old one stays there.
			st.consumed = Amount{
				CostMicros: max(st.consumed.CostMicros-c.Consumed.CostMicros, 0),
				Tokens:     max(st.consumed.Tokens-c.Consumed.Tokens, 0),
			}
			st.reported = Amount{}
		} else {
			st.reported = c.Consumed
		}
		st.periodStart, st.periodEnd = g.PeriodStart, g.PeriodEnd
		st.allocCost, st.allocTokens = g.AllocatedCostMicros, g.AllocatedTokens
		st.lastGrant = Amount{}
		if g.AllocatedCostMicros != nil {
			st.lastGrant.CostMicros = *g.AllocatedCostMicros - c.Consumed.CostMicros
		}
		if g.AllocatedTokens != nil {
			st.lastGrant.Tokens = *g.AllocatedTokens - c.Consumed.Tokens
		}
		st.usage, st.limitCost, st.limitTokens = g.Usage, g.LimitCostMicros, g.LimitTokens
		st.expires = g.ExpiresAt
		st.exhausted = g.Exhausted
	}
}

// release reports the final consumption and returns the unused allocations. It
// retries, because consumption that is not reported is missing in the budget.
func (m *Manager) release() {
	m.mu.Lock()
	var claims []Claim
	for _, name := range m.order {
		st := m.budgets[name]
		if st.periodStart.IsZero() && st.consumed == (Amount{}) {
			continue
		}
		claims = append(claims, Claim{Budget: name, PeriodStart: st.periodStart, Consumed: st.consumed, Release: true})
	}
	m.mu.Unlock()
	if len(claims) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
	defer cancel()
	for {
		grants, err := m.client.Lease(ctx, claims)
		if err == nil {
			claims, err = unavailable(claims, grants)
		}
		if err == nil {
			return
		}
		if !errors.Is(err, ErrRefused) {
			select {
			case <-time.After(releaseRetryInterval):
				continue
			case <-ctx.Done():
			}
		}
		m.log.Error("releasing budget leases failed", "error", err)
		return
	}
}

// unavailable returns the claims that the server could not serve, and the error of
// one of them.
func unavailable(claims []Claim, grants []Grant) ([]Claim, error) {
	var failed []Claim
	var err error
	for _, c := range claims {
		i := slices.IndexFunc(grants, func(g Grant) bool { return g.Budget == c.Budget })
		if i >= 0 && grants[i].Unavailable {
			failed, err = append(failed, c), fmt.Errorf("budget %q: %s", c.Budget, grants[i].Error)
		}
	}
	return failed, err
}

// Status describes the lease of a budget.
type Status struct {
	Budget   string `json:"budget"`
	Enforced bool   `json:"enforced"`
	Consumed Amount `json:"consumed"`
	// Fallback reports that the budget replaces models.
	Fallback  bool      `json:"fallback,omitempty"`
	Exhausted bool      `json:"exhausted,omitempty"`
	Expires   time.Time `json:"expires,omitzero"`
	Error     string    `json:"error,omitempty"`
}

// Status returns the state of every budget's lease.
func (m *Manager) Status() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	out := make([]Status, 0, len(m.order))
	for _, name := range m.order {
		st := m.budgets[name]
		out = append(out, Status{Budget: name, Enforced: st.budget.Enforce, Consumed: st.consumed,
			Fallback: st.fallbackActive(now), Exhausted: st.exhausted, Expires: st.expires, Error: st.err})
	}
	return out
}
