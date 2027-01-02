package server

import (
	"context"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

const (
	// fleetCacheTTL is shorter than the interval at which the console refreshes its pages.
	fleetCacheTTL = 10 * time.Second
	// fleetQueryTimeout bounds queries, which continue when the request that caused them ends.
	fleetQueryTimeout = 30 * time.Second
)

// CachedFleet shares the results of a FleetStore between requests. Totals of many agents
// read all hours of the retention period, and every open console asks for them repeatedly.
// Callers must not change the results.
type CachedFleet struct {
	FleetStore

	queries singleflight.Group
	mu      sync.Mutex
	results map[string]fleetResult
	now     func() time.Time // replaced by tests
}

type fleetResult struct {
	value   any
	expires time.Time
}

// RecentActivity implements FleetStore. The activity of a single agent is cheap to read and
// not shared.
func (c *CachedFleet) RecentActivity(ctx context.Context, namespace, agent string) ([]store.AgentActivity, error) {
	if agent != "" {
		return c.FleetStore.RecentActivity(ctx, namespace, agent)
	}
	return cached(ctx, c, "recent/"+namespace, func(ctx context.Context) ([]store.AgentActivity, error) {
		return c.FleetStore.RecentActivity(ctx, namespace, "")
	})
}

// ActivityIntervals implements FleetStore.
func (c *CachedFleet) ActivityIntervals(ctx context.Context, q store.ActivityQuery) ([]store.ActivityInterval, error) {
	if q.Agent != "" {
		return c.FleetStore.ActivityIntervals(ctx, q)
	}
	zone := ""
	if q.Daily {
		if q.Location != nil {
			zone = q.Location.String()
		}
	} else {
		// The same hours start after any time within an hour, so requests for the last day
		// share a result.
		q.Since = q.Since.Truncate(time.Hour)
	}
	key := fmt.Sprintf("intervals/%s/%d/%t/%s", q.Namespace, q.Since.UnixNano(), q.Daily, zone)
	return cached(ctx, c, key, func(ctx context.Context) ([]store.ActivityInterval, error) {
		return c.FleetStore.ActivityIntervals(ctx, q)
	})
}

// cached returns the result of a recent or concurrent query with the key, or runs the query.
func cached[T any](ctx context.Context, c *CachedFleet, key string, query func(context.Context) (T, error)) (T, error) {
	if v, ok := c.get(key); ok {
		return v.(T), nil
	}
	result := c.queries.DoChan(key, func() (any, error) {
		// An earlier query may have ended since the first look.
		if v, ok := c.get(key); ok {
			return v, nil
		}
		// Another request may wait for the result after this one is canceled.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fleetQueryTimeout)
		defer cancel()
		v, err := query(ctx)
		if err == nil {
			c.put(key, v)
		}
		return v, err
	})
	var zero T
	select {
	case r := <-result:
		if r.Err != nil {
			return zero, r.Err
		}
		return r.Val.(T), nil
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

func (c *CachedFleet) get(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.results[key]
	if !ok || !c.time().Before(r.expires) {
		return nil, false
	}
	return r.value, true
}

func (c *CachedFleet) put(key string, v any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.time()
	if c.results == nil {
		c.results = map[string]fleetResult{}
	}
	for k, r := range c.results {
		if !now.Before(r.expires) {
			delete(c.results, k)
		}
	}
	c.results[key] = fleetResult{value: v, expires: now.Add(fleetCacheTTL)}
}

func (c *CachedFleet) time() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}
