package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func leaseReq(holder string, consumed int64) LeaseRequest {
	limit := int64(10000)
	return LeaseRequest{
		BudgetUID: "uid-1", Namespace: "team-a", Budget: "team", Agent: "triage", Holder: holder,
		PeriodStart: time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC), ConsumedCost: consumed,
		LimitCost: &limit, TTL: 2 * time.Minute,
	}
}

func TestGrantSize(t *testing.T) {
	for _, tt := range []struct{ limit, remaining, want int64 }{
		{10000, 10000, 500}, // capped at 5% of the limit
		{10000, 2000, 250},  // an eighth of the remainder
		{10000, 40, 10},     // at least 0.1% of the limit
		{10000, 5, 5},       // never more than remains
		{10000, 0, 0},
		{10000, -3, 0},
		{3, 3, 1},
	} {
		if got := grantSize(tt.limit, tt.remaining); got != tt.want {
			t.Errorf("grantSize(%d, %d) = %d, want %d", tt.limit, tt.remaining, got, tt.want)
		}
	}
}

func TestLeaseAllocatesWithinLimit(t *testing.T) {
	now := base
	s := testStore(t, func() time.Time { return now })
	ctx := context.Background()

	res, err := s.Lease(ctx, leaseReq("pod-a", 0))
	if err != nil {
		t.Fatal(err)
	}
	if res.AllocatedCost == nil || *res.AllocatedCost != 500 || res.AllocatedTokens != nil || res.Exhausted {
		t.Fatalf("first lease = %+v", res)
	}
	if !res.ExpiresAt.Equal(now.Add(2 * time.Minute)) {
		t.Errorf("expires at %v", res.ExpiresAt)
	}
	// Another pod's outstanding allocation is not available.
	other, _ := s.Lease(ctx, leaseReq("pod-b", 0))
	if *other.AllocatedCost != 500 {
		t.Errorf("second pod = %d", *other.AllocatedCost)
	}

	// Consume most of the budget; allocations shrink and stop at the limit.
	var last LeaseResult
	consumed := int64(0)
	for range 200 {
		consumed = *last.AllocatedCostOr(&res)
		last, err = s.Lease(ctx, leaseReq("pod-a", consumed))
		if err != nil {
			t.Fatal(err)
		}
		if last.Exhausted {
			break
		}
	}
	if !last.Exhausted {
		t.Fatal("budget never exhausted")
	}
	// pod-b still holds 500, so pod-a can consume at most 9500.
	if consumed != 9500 || *last.AllocatedCost != 9500 {
		t.Errorf("pod-a consumed %d, allocated %d", consumed, *last.AllocatedCost)
	}

	// When pod-b's lease expires, its allocation becomes available again.
	now = now.Add(3 * time.Minute)
	res, err = s.Lease(ctx, leaseReq("pod-a", consumed))
	if err != nil {
		t.Fatal(err)
	}
	if res.Exhausted || *res.AllocatedCost <= consumed {
		t.Errorf("expired allocation was not reclaimed: %+v", res)
	}
}

// AllocatedCostOr returns the allocated cost, or that of fallback before the
// first renewal.
func (r *LeaseResult) AllocatedCostOr(fallback *LeaseResult) *int64 {
	if r.AllocatedCost != nil {
		return r.AllocatedCost
	}
	return fallback.AllocatedCost
}

func TestLeaseReportsAreIdempotent(t *testing.T) {
	s := testStore(t, func() time.Time { return base })
	ctx := context.Background()
	for range 3 {
		if _, err := s.Lease(ctx, leaseReq("pod-a", 300)); err != nil {
			t.Fatal(err)
		}
	}
	// An older, delayed report does not reduce the consumption.
	if _, err := s.Lease(ctx, leaseReq("pod-a", 100)); err != nil {
		t.Fatal(err)
	}
	usage, err := s.BudgetUsage(ctx, "uid-1", leaseReq("", 0).PeriodStart)
	if err != nil {
		t.Fatal(err)
	}
	if len(usage) != 1 || usage[0].CostMicros != 300 {
		t.Errorf("usage = %+v", usage)
	}
}

func TestLeaseRelease(t *testing.T) {
	s := testStore(t, func() time.Time { return base })
	ctx := context.Background()
	if _, err := s.Lease(ctx, leaseReq("pod-a", 0)); err != nil {
		t.Fatal(err)
	}
	rel := leaseReq("pod-a", 120)
	rel.Release = true
	res, err := s.Lease(ctx, rel)
	if err != nil {
		t.Fatal(err)
	}
	if *res.AllocatedCost != 120 {
		t.Errorf("allocation after release = %d", *res.AllocatedCost)
	}
	// The released remainder is available to other pods at once: of a limit
	// of 700, 580 remain and the grant reaches its cap of 35. Had pod-a kept
	// its allocation, 200 would remain and the grant would be 25.
	limit := int64(700)
	req := leaseReq("pod-b", 0)
	req.LimitCost = &limit
	other, _ := s.Lease(ctx, req)
	if *other.AllocatedCost != 35 {
		t.Errorf("other pod allocated %d", *other.AllocatedCost)
	}
}

func TestLeaseAcrossPeriods(t *testing.T) {
	s := testStore(t, func() time.Time { return base.Add(24 * time.Hour) })
	ctx := context.Background()
	req := leaseReq("pod-a", 0)
	if _, err := s.Lease(ctx, req); err != nil {
		t.Fatal(err)
	}
	// The pod reports its final consumption of the old period while the
	// server is already in the next one.
	next := leaseReq("pod-a", 400)
	next.ClaimPeriod = req.PeriodStart
	next.PeriodStart = req.PeriodStart.Add(24 * time.Hour)
	res, err := s.Lease(ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	if *res.AllocatedCost != 500 {
		t.Errorf("allocation in the new period = %d", *res.AllocatedCost)
	}
	old, _ := s.BudgetUsage(ctx, "uid-1", req.PeriodStart)
	cur, _ := s.BudgetUsage(ctx, "uid-1", next.PeriodStart)
	if len(old) != 1 || old[0].CostMicros != 400 || len(cur) != 1 || cur[0].CostMicros != 0 {
		t.Errorf("old period %+v, new period %+v", old, cur)
	}
}

func TestLeaseTokenAndSubjectLimits(t *testing.T) {
	s := testStore(t, func() time.Time { return base })
	ctx := context.Background()
	tokens := int64(1000)
	req := leaseReq("pod-a", 0)
	req.LimitCost, req.LimitTokens = nil, &tokens
	req.ConsumedTokens = 1000
	req.Subject = "triage"
	res, err := s.Lease(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if res.AllocatedCost != nil || !res.Exhausted || *res.AllocatedTokens != 1000 {
		t.Errorf("token-limited lease = %+v", res)
	}
	// Each subject of a per-agent budget has its own ledger.
	req.Subject, req.Agent, req.Holder, req.ConsumedTokens = "billing", "billing", "pod-b", 0
	res, _ = s.Lease(ctx, req)
	if res.Exhausted {
		t.Error("another agent's consumption exhausted the budget")
	}
}

func TestConcurrentLeasesStayWithinLimit(t *testing.T) {
	s := testStore(t, func() time.Time { return base })
	ctx := context.Background()
	var wg sync.WaitGroup
	var mu sync.Mutex
	total := int64(0)
	for i := range 40 {
		wg.Go(func() {
			res, err := s.Lease(ctx, leaseReq(fmt.Sprintf("pod-%d", i), 0))
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			total += *res.AllocatedCost
			mu.Unlock()
		})
	}
	wg.Wait()
	if total > 10000 {
		t.Errorf("allocated %d of a limit of 10000", total)
	}
}

func TestBudgetAlerts(t *testing.T) {
	s := testStore(t, func() time.Time { return base })
	ctx := context.Background()
	period := leaseReq("", 0).PeriodStart
	if _, err := s.Lease(ctx, leaseReq("pod-a", 8500)); err != nil {
		t.Fatal(err)
	}
	ok, err := s.MarkAlerted(ctx, "uid-1", "", period, 80)
	if err != nil || !ok {
		t.Fatalf("first alert: %v %v", ok, err)
	}
	if ok, _ := s.MarkAlerted(ctx, "uid-1", "", period, 80); ok {
		t.Error("threshold reported twice")
	}
	if ok, _ := s.MarkAlerted(ctx, "uid-1", "", period, 50); ok {
		t.Error("a lower threshold was reported after a higher one")
	}
	if ok, _ := s.MarkAlerted(ctx, "uid-1", "", period, 100); !ok {
		t.Error("a higher threshold was not reported")
	}
	usage, _ := s.BudgetUsage(ctx, "uid-1", period)
	if len(usage) != 1 || usage[0].AlertedPercent != 100 || usage[0].CostMicros != 8500 {
		t.Errorf("usage = %+v", usage)
	}
}

func TestLeaseReportsUsageOfAllPods(t *testing.T) {
	now := base
	s := testStore(t, func() time.Time { return now })
	ctx := context.Background()
	if _, err := s.Lease(ctx, leaseReq("pod-a", 300)); err != nil {
		t.Fatal(err)
	}
	res, err := s.Lease(ctx, leaseReq("pod-b", 40))
	if err != nil || res.UsedCost != 340 {
		t.Errorf("lease = %+v, %v", res, err)
	}
}
