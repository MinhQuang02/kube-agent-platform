package store

import (
	"context"
	"sync"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

const (
	// maxGroups is the number of transactions that record steps at a time.
	maxGroups = 2
	// maxGroupSteps and maxGroupPayload bound the steps that one transaction
	// records, and the size of their payloads. A larger batch is recorded alone.
	maxGroupSteps   = 2000
	maxGroupPayload = 8 << 20
	// groupTimeout bounds a transaction. It is independent of the callers, since
	// one of them leaving must not fail the others.
	groupTimeout = time.Minute
)

// groups records the batches that are submitted while the transactions of earlier
// ones are in progress together. A transaction costs about the same for the steps of
// one sidecar as for those of a hundred, so that the database keeps up with large
// fleets, while single batches are recorded without delay.
type groups struct {
	mu      sync.Mutex
	pending []*pendingBatch
	active  int
}

type pendingBatch struct {
	steps   []event.Step
	payload int
	detect  *AnomalyOptions

	done      chan struct{}
	anomalies []Anomaly
	err       error
}

// recordInGroup records steps, if possible together with those of concurrent calls.
// If ctx ends earlier, the steps may still be recorded.
func (s *Store) recordInGroup(ctx context.Context, steps []event.Step, detect *AnomalyOptions) ([]Anomaly, error) {
	b := &pendingBatch{steps: steps, detect: detect, done: make(chan struct{})}
	for i := range steps {
		b.payload += len(steps[i].Request) + len(steps[i].Response)
	}
	g := &s.groups
	g.mu.Lock()
	g.pending = append(g.pending, b)
	if g.active < maxGroups {
		g.active++
		go s.recordGroups()
	}
	g.mu.Unlock()
	select {
	case <-b.done:
		return b.anomalies, b.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// recordGroups records pending batches until there are none.
func (s *Store) recordGroups() {
	for {
		group := s.groups.next()
		if len(group) == 0 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), groupTimeout)
		s.recordGroup(ctx, group)
		cancel()
	}
}

// next takes the batches of the next transaction, oldest first. Without any, the
// calling goroutine is no longer active.
func (g *groups) next() []*pendingBatch {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.pending) == 0 {
		g.active--
		return nil
	}
	n, steps, payload := 0, 0, 0
	for ; n < len(g.pending); n++ {
		b := g.pending[n]
		if n > 0 && (steps+len(b.steps) > maxGroupSteps || payload+b.payload > maxGroupPayload || !sameOptions(b.detect, g.pending[0].detect)) {
			break
		}
		steps, payload = steps+len(b.steps), payload+b.payload
	}
	group := g.pending[:n:n]
	g.pending = g.pending[n:]
	return group
}

func sameOptions(a, b *AnomalyOptions) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func (s *Store) recordGroup(ctx context.Context, group []*pendingBatch) {
	defer func() {
		for _, b := range group {
			close(b.done)
		}
	}()
	if len(group) > 1 {
		var steps []event.Step
		for _, b := range group {
			steps = append(steps, b.steps...)
		}
		anomalies, err := s.recordBatch(ctx, steps, group[0].detect)
		if err == nil {
			distribute(anomalies, group)
			return
		}
		if !isInvalidData(err) {
			for _, b := range group {
				b.err = err
			}
			return
		}
		// Only the batch with the invalid step is divided.
	}
	for _, b := range group {
		b.anomalies, b.err = s.recordDivided(ctx, b.steps, b.detect)
	}
}

// distribute returns every anomaly to one batch with steps of its agent.
func distribute(anomalies []Anomaly, group []*pendingBatch) {
	if len(anomalies) == 0 {
		return
	}
	owners := map[chainKey]*pendingBatch{}
	for _, b := range group {
		for i := range b.steps {
			if k := (chainKey{b.steps[i].Namespace, b.steps[i].Agent}); owners[k] == nil {
				owners[k] = b
			}
		}
	}
	for _, a := range anomalies {
		if b := owners[chainKey{a.Namespace, a.Agent}]; b != nil {
			b.anomalies = append(b.anomalies, a)
		}
	}
}
