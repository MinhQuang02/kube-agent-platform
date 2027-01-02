package store

import (
	"context"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

func TestRecentActivity(t *testing.T) {
	// A step recorded when it happened, within the last week but not the
	// last 24 hours.
	now := base.Add(-30 * time.Hour)
	s := testStore(t, func() time.Time { return now })
	ctx := context.Background()
	if err := s.Record(ctx, []event.Step{model("s5", "run-2", now, 2000)}); err != nil {
		t.Fatal(err)
	}

	now = base.Add(30 * time.Minute)
	other := model("o1", "run-o", base, 7)
	other.Namespace, other.Agent = "team-b", "writer"
	steps := []event.Step{
		// Within the last 24 hours.
		model("s1", "run-1", base, 1000),
		model("s2", "run-1", base.Add(10*time.Minute), 500),
		{ID: "s3", Time: base.Add(20 * time.Minute), Kind: event.KindEgress, Namespace: "team-a", Agent: "triage", RunID: "run-1",
			Host: "example.com", Decision: event.Decision{Allowed: false, Source: "Capability"}},
		{ID: "s4", Time: base.Add(21 * time.Minute), Kind: event.KindRunEnded, Namespace: "team-a", Agent: "triage", RunID: "run-1",
			Decision: event.Decision{Allowed: true}},
		other,
	}
	if err := s.Record(ctx, steps); err != nil {
		t.Fatal(err)
	}
	// Recording a batch again changes nothing.
	if err := s.Record(ctx, steps[:2]); err != nil {
		t.Fatal(err)
	}
	// Steps of the same hour in a later batch add to the hour.
	if err := s.Record(ctx, []event.Step{model("s6", "run-3", base.Add(25*time.Minute), 1)}); err != nil {
		t.Fatal(err)
	}

	all, err := s.RecentActivity(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all[0].Namespace != "team-a" || all[1].Namespace != "team-b" {
		t.Fatalf("activity = %+v", all)
	}
	a := all[0]
	wantDay := Activity{RunsEnded: 1, Steps: 4, ModelCalls: 3, Egress: 1, Denials: 1, InputTokens: 300, OutputTokens: 30, CostMicros: 1501}
	if a.Day != wantDay {
		t.Errorf("day = %+v, want %+v", a.Day, wantDay)
	}
	wantWeek := wantDay
	wantWeek.Steps, wantWeek.ModelCalls, wantWeek.InputTokens, wantWeek.OutputTokens, wantWeek.CostMicros = 5, 4, 400, 40, 3501
	if a.Week != wantWeek {
		t.Errorf("week = %+v, want %+v", a.Week, wantWeek)
	}
	if a.Month != wantWeek {
		t.Errorf("month = %+v, want %+v", a.Month, wantWeek)
	}
	if !a.LastStepAt.Equal(base.Add(25 * time.Minute)) {
		t.Errorf("last step = %v", a.LastStepAt)
	}

	namespaced, err := s.RecentActivity(ctx, "team-b", "writer")
	if err != nil {
		t.Fatal(err)
	}
	if len(namespaced) != 1 || namespaced[0].Agent != "writer" || namespaced[0].Day.CostMicros != 7 {
		t.Errorf("team-b activity = %+v", namespaced)
	}

	// Six days later the steps have left the 24-hour window, and retention
	// removes the hours older than its cutoff.
	now = base.Add(6 * 24 * time.Hour)
	if err := s.Maintain(ctx, 6*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	all, err = s.RecentActivity(ctx, "team-a", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].Day != (Activity{}) || all[0].Week.Steps != 4 || all[0].Week.RunsEnded != 1 {
		t.Errorf("activity six days later = %+v", all)
	}
	var expired int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM kap_agent_hourly WHERE hour < $1`, base).Scan(&expired); err != nil {
		t.Fatal(err)
	}
	if expired != 0 {
		t.Errorf("%d expired hours remain", expired)
	}
}
