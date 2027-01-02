package server

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// countingFleet counts queries, which wait for release if it is set.
type countingFleet struct {
	mu      sync.Mutex
	recent  int
	hours   int
	err     error
	started chan struct{}
	release chan struct{}
}

func (f *countingFleet) RecentActivity(ctx context.Context, namespace, _ string) ([]store.AgentActivity, error) {
	f.mu.Lock()
	f.recent++
	err := f.err
	f.mu.Unlock()
	if f.release != nil {
		f.started <- struct{}{}
		<-f.release
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return []store.AgentActivity{{Namespace: namespace, Agent: "triage"}}, err
}

func (f *countingFleet) ActivityIntervals(context.Context, store.ActivityQuery) ([]store.ActivityInterval, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hours++
	return nil, f.err
}

func TestCachedFleet(t *testing.T) {
	clock := now
	fleet := &countingFleet{}
	c := &CachedFleet{FleetStore: fleet, now: func() time.Time { return clock }}
	recent := func(namespace, agent string, want int) {
		t.Helper()
		got, err := c.RecentActivity(t.Context(), namespace, agent)
		if err != nil || len(got) != 1 || got[0].Namespace != namespace {
			t.Fatalf("activity of %q = %v, %v", namespace, got, err)
		}
		if fleet.recent != want {
			t.Errorf("%d queries after reading %s/%s, want %d", fleet.recent, namespace, agent, want)
		}
	}
	recent("", "", 1)
	recent("", "", 1)
	recent("team-a", "", 2)
	recent("team-a", "", 2)
	recent("team-a", "triage", 3)
	recent("team-a", "triage", 4)
	clock = clock.Add(fleetCacheTTL)
	recent("", "", 5)
	if len(c.results) != 1 {
		t.Errorf("%d results are kept, want only the current one", len(c.results))
	}

	hours := func(q store.ActivityQuery, want int) {
		t.Helper()
		if _, err := c.ActivityIntervals(t.Context(), q); err != nil {
			t.Fatal(err)
		}
		if fleet.hours != want {
			t.Errorf("%d queries after %+v, want %d", fleet.hours, q, want)
		}
	}
	since := now.Truncate(time.Hour).Add(-24 * time.Hour)
	hours(store.ActivityQuery{Since: since.Add(20 * time.Minute)}, 1)
	hours(store.ActivityQuery{Since: since.Add(40 * time.Minute)}, 1)
	hours(store.ActivityQuery{Since: since, Daily: true}, 2)
	hours(store.ActivityQuery{Since: since.Add(30 * time.Minute), Daily: true}, 3)
	hours(store.ActivityQuery{Since: since, Daily: true, Location: time.FixedZone("UTC+1", 3600)}, 4)
	hours(store.ActivityQuery{Since: since, Agent: "triage"}, 5)
	hours(store.ActivityQuery{Since: since, Agent: "triage"}, 6)
}

func TestCachedFleetDoesNotKeepErrors(t *testing.T) {
	fleet := &countingFleet{err: errors.New("unavailable")}
	c := &CachedFleet{FleetStore: fleet}
	if _, err := c.RecentActivity(t.Context(), "", ""); err == nil {
		t.Fatal("the error is not returned")
	}
	fleet.err = nil
	if _, err := c.RecentActivity(t.Context(), "", ""); err != nil {
		t.Errorf("after the store recovered: %v", err)
	}
}

func TestCachedFleetSharesQueries(t *testing.T) {
	fleet := &countingFleet{started: make(chan struct{}, 2), release: make(chan struct{})}
	c := &CachedFleet{FleetStore: fleet}
	canceled, cancel := context.WithCancel(t.Context())
	first := make(chan error, 1)
	go func() {
		_, err := c.RecentActivity(canceled, "", "")
		first <- err
	}()
	<-fleet.started
	second := make(chan error, 1)
	go func() {
		_, err := c.RecentActivity(t.Context(), "", "")
		second <- err
	}()
	// The request that caused the query leaves without failing the other one.
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Errorf("canceled request: %v", err)
	}
	close(fleet.release)
	if err := <-second; err != nil {
		t.Errorf("waiting request: %v", err)
	}
	if fleet.recent != 1 {
		t.Errorf("%d queries, want 1", fleet.recent)
	}
}
