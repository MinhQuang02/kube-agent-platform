package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

func TestScoreRun(t *testing.T) {
	now := base.Add(time.Minute)
	s := testStore(t, func() time.Time { return now })
	ctx := context.Background()
	if err := s.Record(ctx, []event.Step{model("s1", "run-1", base, 1000)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ScoreRun(ctx, "team-a", "triage", "run-9", "helpfulness", Score{Value: 1}); !errors.Is(err, ErrNotFound) {
		t.Errorf("score of an unknown run = %v", err)
	}
	if _, err := s.ScoreRun(ctx, "team-a", "triage", "run-1", "helpfulness", Score{Value: 0.4, Scorer: "judge"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ScoreRun(ctx, "team-a", "triage", "run-1", "accuracy", Score{Value: 1, Scorer: "alice", Comment: "correct"}); err != nil {
		t.Fatal(err)
	}
	// A later score with the same name replaces the first.
	now = now.Add(time.Minute)
	if _, err := s.ScoreRun(ctx, "team-a", "triage", "run-1", "helpfulness", Score{Value: 0.8, Scorer: "judge"}); err != nil {
		t.Fatal(err)
	}
	// Further steps keep the scores.
	if err := s.Record(ctx, []event.Step{model("s2", "run-1", base.Add(time.Second), 1000)}); err != nil {
		t.Fatal(err)
	}
	run, err := s.GetRun(ctx, "team-a", "triage", "run-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Scores) != 2 || run.Steps != 2 {
		t.Fatalf("run = %+v", run)
	}
	if got := run.Scores["helpfulness"]; got.Value != 0.8 || got.Scorer != "judge" || !got.Time.Equal(now) {
		t.Errorf("helpfulness = %+v, want the later score", got)
	}
	if got := run.Scores["accuracy"]; got.Value != 1 || got.Comment != "correct" || got.Scorer != "alice" {
		t.Errorf("accuracy = %+v", got)
	}

	for i := len(run.Scores); i < MaxRunScores; i++ {
		if _, err := s.ScoreRun(ctx, "team-a", "triage", "run-1", fmt.Sprintf("s-%d", i), Score{Value: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ScoreRun(ctx, "team-a", "triage", "run-1", "one-more", Score{Value: 1}); !errors.Is(err, ErrTooManyScores) {
		t.Errorf("score beyond the maximum = %v", err)
	}
	if _, err := s.ScoreRun(ctx, "team-a", "triage", "run-1", "accuracy", Score{Value: 0}); err != nil {
		t.Errorf("replacing a score of a run with the maximum number = %v", err)
	}
}
