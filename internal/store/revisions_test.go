package store

import (
	"context"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

func TestRevisionStats(t *testing.T) {
	s := testStore(t, func() time.Time { return base.Add(2 * time.Hour) })
	ctx := context.Background()
	// run records a run of a revision that takes ten seconds: a model call and,
	// with failed set, a tool call that the tool server did not answer.
	run := func(id, revision string, start time.Time, failed, ended bool) {
		t.Helper()
		steps := []event.Step{model("m-"+id, id, start, 1000)}
		if failed {
			steps = append(steps, event.Step{ID: "t-" + id, Namespace: "team-a", Agent: "triage", RunID: id, Kind: event.KindToolCall,
				Time: start.Add(time.Second), Decision: event.Decision{Allowed: true}, Error: "connection refused"})
		}
		if ended {
			steps = append(steps, event.Step{ID: "e-" + id, Namespace: "team-a", Agent: "triage", RunID: id, Kind: event.KindRunEnded,
				Time: start.Add(10 * time.Second)})
		}
		for i := range steps {
			steps[i].Revision = revision
		}
		if err := s.Record(ctx, steps); err != nil {
			t.Fatal(err)
		}
	}
	run("before", "triage-2", base.Add(-time.Hour), true, true)
	run("spans", "triage-2", base.Add(-5*time.Second), false, true)
	run("first", "triage-2", base.Add(time.Minute), true, true)
	run("second", "triage-2", base.Add(time.Hour), false, true)
	run("running", "triage-2", base.Add(time.Hour), true, false)
	run("stable", "triage-1", base.Add(time.Hour), true, true)
	for id, v := range map[string]float64{"first": 0.5, "second": 1, "running": 0} {
		if _, err := s.ScoreRun(ctx, "team-a", "triage", id, "helpful", Score{Value: v, Scorer: "judge"}); err != nil {
			t.Fatal(err)
		}
	}
	one, err := s.GetRun(ctx, "team-a", "triage", "second")
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.RevisionStats(ctx, RevisionQuery{Namespace: "team-a", Agent: "triage", Revision: "triage-2", Since: base, StepSince: base.Add(30 * time.Minute),
		Scores: []string{"helpful", "absent"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Runs != 3 || got.StepRuns != 1 || got.Calls != 4 || got.Errors != 1 || got.ToolCalls != 1 || got.ToolErrors != 0 || got.Steps != 4 || got.Denials != 0 {
		t.Errorf("stats = %+v", got)
	}
	if got.Seconds != 30 || got.CostMicros != 3*one.CostMicros || got.Tokens != 3*(one.InputTokens+one.OutputTokens) || one.CostMicros == 0 {
		t.Errorf("stats = %+v, one run = %+v", got, one)
	}
	if len(got.Scores) != 1 || got.Scores["helpful"] != (ScoreStats{Runs: 2, Sum: 1.5}) {
		t.Errorf("scores = %+v", got.Scores)
	}

	none, err := s.RevisionStats(ctx, RevisionQuery{Namespace: "team-a", Agent: "triage", Revision: "triage-9", Since: base, StepSince: base})
	if err != nil || none.Runs != 0 || none.Seconds != 0 {
		t.Errorf("stats of an unknown revision = %+v, %v", none, err)
	}
}
