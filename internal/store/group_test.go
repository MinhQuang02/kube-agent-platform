package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

func TestNextGroup(t *testing.T) {
	batch := func(steps, payload int, o *AnomalyOptions) *pendingBatch {
		return &pendingBatch{steps: make([]event.Step, steps), payload: payload, detect: o}
	}
	detect, same, other := &AnomalyOptions{MinRuns: 1}, &AnomalyOptions{MinRuns: 1}, &AnomalyOptions{MinRuns: 2}
	for name, tc := range map[string]struct {
		pending []*pendingBatch
		want    []int
	}{
		"all together":      {[]*pendingBatch{batch(5, 0, detect), batch(5, 0, same), batch(5, 0, detect)}, []int{3}},
		"number of steps":   {[]*pendingBatch{batch(1500, 0, nil), batch(500, 0, nil), batch(1, 0, nil)}, []int{2, 1}},
		"size of payloads":  {[]*pendingBatch{batch(1, 6<<20, nil), batch(1, 6<<20, nil)}, []int{1, 1}},
		"oversized batch":   {[]*pendingBatch{batch(5000, 20<<20, nil), batch(1, 0, nil)}, []int{1, 1}},
		"different options": {[]*pendingBatch{batch(1, 0, nil), batch(1, 0, detect), batch(1, 0, other)}, []int{1, 1, 1}},
	} {
		g := &groups{pending: tc.pending, active: 1}
		var got []int
		for group := g.next(); len(group) > 0; group = g.next() {
			got = append(got, len(group))
		}
		if fmt.Sprint(got) != fmt.Sprint(tc.want) || g.active != 0 {
			t.Errorf("%s: groups = %v with %d active, want %v", name, got, g.active, tc.want)
		}
	}
}

// TestRecordInGroups records batches of many sidecars, among them several of the
// same agent and one with a step that the database rejects.
func TestRecordInGroups(t *testing.T) {
	s := testStore(t, func() time.Time { return base.Add(time.Minute) })
	ctx := context.Background()
	const agents, pods, batches = 10, 3, 4
	var wg sync.WaitGroup
	for a := range agents {
		for p := range pods {
			wg.Go(func() {
				for b := range batches {
					var steps []event.Step
					for i := range 5 {
						st := model(fmt.Sprintf("s-%d-%d-%d-%d", a, p, b, i), "run-1", base.Add(time.Duration(i)*time.Second), 1000)
						st.Agent = fmt.Sprintf("agent-%d", a)
						if a == 3 && p == 1 && b == 2 && i == 0 {
							st.Request = json.RawMessage(`{"n":1e999999}`)
						}
						steps = append(steps, st)
					}
					if err := s.Record(ctx, steps); err != nil {
						t.Error(err)
					}
				}
			})
		}
	}
	wg.Wait()
	for a := range agents {
		agent := fmt.Sprintf("agent-%d", a)
		records, err := s.AuditRecords(ctx, "team-a", agent, 1, 100)
		if err != nil {
			t.Fatal(err)
		}
		if r := audit.Verify(records, nil, audit.VerifyOptions{Namespace: "team-a", Agent: agent}); len(records) != pods*batches*5 || len(r.Problems) > 0 {
			t.Errorf("%s has %d records, want %d; problems: %v", agent, len(records), pods*batches*5, r.Problems)
		}
		run, err := s.GetRun(ctx, "team-a", agent, "run-1")
		if err != nil || run.ModelCalls != pods*batches*5 {
			t.Errorf("run of %s = %+v, %v", agent, run, err)
		}
	}
}

// Each anomaly is returned to one of the callers whose steps are recorded together.
func TestRecordInGroupsReturnsAnomalies(t *testing.T) {
	s := testStore(t, func() time.Time { return base.Add(time.Minute) })
	ctx := context.Background()
	o := AnomalyOptions{Window: 30 * 24 * time.Hour, LearningPeriod: 0, MinRuns: 1, Factor: 3}
	tool := func(agent, id, name string) event.Step {
		return event.Step{ID: id, Time: base, Kind: event.KindToolCall, Namespace: "team-a", Agent: agent, RunID: "r",
			Server: "tickets", Tool: name, Decision: event.Decision{Allowed: true}}
	}
	var mu sync.Mutex
	found := map[string]int{}
	var wg sync.WaitGroup
	for a := range 8 {
		agent := fmt.Sprintf("agent-%d", a)
		if err := s.Record(ctx, []event.Step{tool(agent, "known-"+agent, "search")}); err != nil {
			t.Fatal(err)
		}
		for p := range 3 {
			wg.Go(func() {
				anomalies, err := s.RecordAndDetect(ctx, []event.Step{tool(agent, fmt.Sprintf("new-%s-%d", agent, p), "delete")}, o)
				if err != nil {
					t.Error(err)
				}
				mu.Lock()
				defer mu.Unlock()
				for _, an := range anomalies {
					if an.Agent != agent {
						t.Errorf("the caller for %s received an anomaly of %s", agent, an.Agent)
					}
					found[an.Agent]++
				}
			})
		}
	}
	wg.Wait()
	for a := range 8 {
		if agent := fmt.Sprintf("agent-%d", a); found[agent] != 1 {
			t.Errorf("anomalies of %s = %d, want 1", agent, found[agent])
		}
	}
}

func TestRecordReturnsWhenTheCallerLeaves(t *testing.T) {
	s := testStore(t, func() time.Time { return base.Add(time.Minute) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Record(ctx, []event.Step{model("s1", "run-1", base, 1000)}); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// A later batch is recorded, and steps of the first one are not counted twice.
	if err := s.Record(context.Background(), []event.Step{model("s1", "run-1", base, 1000), model("s2", "run-1", base, 1000)}); err != nil {
		t.Fatal(err)
	}
	if run, err := s.GetRun(context.Background(), "team-a", "triage", "run-1"); err != nil || run.ModelCalls != 2 {
		t.Errorf("run = %+v, %v; want 2 calls", run, err)
	}
}
