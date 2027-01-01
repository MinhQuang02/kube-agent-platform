//go:build load

package load

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	mathrand "math/rand/v2"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/budget"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
	"github.com/MinhQuang02/kube-agent-platform/internal/sidecar"
)

// markerLabel is the label of agents whose value shows which change of the agent a
// configuration contains.
const markerLabel = "load-marker"

const (
	stepsPerRun  = 10
	inputTokens  = 1200
	outputTokens = 300
	costMicros   = 4500
)

// totals count what simulated sidecars emitted.
type totals struct {
	// steps includes the RunEnded steps, and calls only model and tool calls.
	steps, calls, runs, cost, tokens atomic.Int64
}

// simulated is the sidecar of an agent's pod, without its proxy.
type simulated struct {
	namespace, agent, pod string

	source  *sidecar.ServerSource
	sink    *sidecar.ServerSink
	budgets *budget.Manager
	totals  *totals
	// cost is that of the sidecar's calls in millionths of a dollar, and denied
	// counts the calls that budgets did not admit.
	cost, denied atomic.Int64

	mu      sync.Mutex
	marker  string
	applied time.Time
	waiting map[string]chan time.Time
}

func newSimulated(t *testing.T, p *platform, dir, namespace, agent, pod, token string, sum *totals) *simulated {
	t.Helper()
	file := filepath.Join(dir, namespace+"-"+agent)
	writeFile(t, file, []byte(token))
	log := slog.New(slog.DiscardHandler)
	server, err := sidecar.NewServer(p.serverURL(), file, p.ca)
	if err != nil {
		t.Fatal(err)
	}
	s := &simulated{namespace: namespace, agent: agent, pod: pod, totals: sum, waiting: map[string]chan time.Time{},
		source:  &sidecar.ServerSource{Server: server, Logger: log},
		sink:    sidecar.NewServerSink(sidecar.ServerSinkOptions{Server: server, Logger: log}),
		budgets: budget.NewManager(sidecar.NewLeaseClient(server), log),
	}
	return s
}

// run keeps the connections to the server until ctx ends.
func (s *simulated) run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { s.source.Run(ctx, s.apply) })
	wg.Go(func() { s.sink.Run(ctx) })
	wg.Go(func() { s.budgets.Run(ctx) })
	wg.Wait()
}

func (s *simulated) apply(b *config.Bundle) error {
	budgets := make([]budget.Budget, 0, len(b.Budgets))
	for _, ref := range b.Budgets {
		budgets = append(budgets, budget.Budget{Name: ref.Name, Enforce: ref.Enforce, Fallback: ref.Fallback})
	}
	s.budgets.Update(budgets)
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.applied.IsZero() {
		s.applied = now
	}
	s.marker = b.Agent.Labels[markerLabel]
	if ch, ok := s.waiting[s.marker]; ok {
		ch <- now
		delete(s.waiting, s.marker)
	}
	return nil
}

// await returns a channel that receives the time at which the sidecar applies a
// configuration with the marker.
func (s *simulated) await(marker string) <-chan time.Time {
	ch := make(chan time.Time, 1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.marker == marker {
		ch <- time.Now()
	} else {
		s.waiting[marker] = ch
	}
	return ch
}

// firstApplied returns when the sidecar received its first configuration.
func (s *simulated) firstApplied() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.applied
}

// work emits the steps of runs at a mean rate until ctx ends, and then ends the
// last run.
func (s *simulated) work(ctx context.Context, perSecond float64) {
	interval := time.Duration(float64(time.Second) / perSecond)
	started := time.Now()
	runID, steps, cost, tokens := randomID(), int64(0), int64(0), int64(0)
	end := func() {
		if steps == 0 {
			return
		}
		s.emit(event.Step{Kind: event.KindRunEnded, RunID: runID, Decision: event.Decision{Allowed: true},
			RunUsage: &event.RunUsage{Steps: steps, ToolCalls: steps / 2, Tokens: tokens, CostMicros: cost, StartedAt: started}})
		s.totals.runs.Add(1)
		started = time.Now()
		runID, steps, cost, tokens = randomID(), 0, 0, 0
	}
	defer end()
	for {
		// The jitter keeps the sidecars from sending in step.
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval/2 + mathrand.N(interval)):
		}
		if steps%2 == 0 {
			if s.budgets.Admit(ctx) != nil {
				s.denied.Add(1)
				continue
			}
			s.emit(event.Step{Kind: event.KindModelCall, RunID: runID, Provider: "models", Model: "model-1", Endpoint: "chat.completions",
				Usage:    &event.Usage{InputTokens: inputTokens, OutputTokens: outputTokens, CostMicros: costMicros},
				Decision: event.Decision{Allowed: true}, StatusCode: 200, DurationMS: 800})
			s.budgets.Record(inputTokens+outputTokens, money.Micros(costMicros))
			s.totals.cost.Add(costMicros)
			s.cost.Add(costMicros)
			s.totals.tokens.Add(inputTokens + outputTokens)
			cost += costMicros
			tokens += inputTokens + outputTokens
		} else {
			s.emit(event.Step{Kind: event.KindToolCall, RunID: runID, Server: "tools", Tool: "search",
				Decision: event.Decision{Allowed: true}, StatusCode: 200, DurationMS: 120})
		}
		s.totals.calls.Add(1)
		if steps++; steps == stepsPerRun {
			end()
		}
	}
}

func (s *simulated) emit(step event.Step) {
	step.ID, step.Time = randomID(), time.Now()
	step.Namespace, step.Agent, step.Pod, step.Mode = s.namespace, s.agent, s.pod, kapv1beta1.AgentModeService
	s.totals.steps.Add(1)
	s.sink.Emit(step)
}

func randomID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
