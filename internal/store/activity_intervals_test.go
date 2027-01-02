package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

func TestActivityIntervals(t *testing.T) {
	now := time.Date(2026, 12, 19, 18, 30, 0, 0, time.UTC)
	s := testStore(t, func() time.Time { return now })
	ctx := context.Background()
	other := model("o1", "run-o", now.Add(-10*time.Minute), 7)
	other.Namespace, other.Agent = "team-b", "writer"
	second := model("b1", "run-b", now.Add(-5*time.Minute), 11)
	second.Agent = "builder"
	if err := s.Record(ctx, []event.Step{
		model("s0", "run-0", now.Add(-24*time.Hour), 9000),
		model("s1", "run-1", now.Add(-150*time.Minute), 1000), // 16:00
		model("s2", "run-1", now.Add(-149*time.Minute), 500),
		model("s3", "run-1", now.Add(-20*time.Minute), 30), // 18:10
		{ID: "s4", Time: now.Add(-20 * time.Minute), Kind: event.KindEgress, Namespace: "team-a", Agent: "triage", RunID: "run-1",
			Host: "example.com", Decision: event.Decision{Allowed: false, Source: "Capability"}},
		{ID: "s5", Time: now.Add(-19 * time.Minute), Kind: event.KindRunEnded, Namespace: "team-a", Agent: "triage", RunID: "run-1",
			Decision: event.Decision{Allowed: true}},
		second, other,
	}); err != nil {
		t.Fatal(err)
	}
	hanoi, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	if err != nil {
		t.Fatal(err)
	}
	hour := func(h int) time.Time { return time.Date(2026, 12, 19, h, 0, 0, 0, time.UTC) }

	type interval struct {
		namespace           string
		start               time.Time
		runs, steps, denied int64
		cost                int64
	}
	for name, tc := range map[string]struct {
		query ActivityQuery
		want  []interval
	}{
		"hours of all namespaces": {
			// The interval that began 24 hours ago is not complete and left out.
			query: ActivityQuery{Since: now.Add(-24 * time.Hour)},
			want: []interval{
				{"team-a", hour(16), 0, 2, 0, 1500},
				{"team-a", hour(18), 1, 3, 1, 41},
				{"team-b", hour(18), 0, 1, 0, 7},
			},
		},
		"hours of an agent": {
			query: ActivityQuery{Namespace: "team-a", Agent: "triage", Since: now.Add(-24 * time.Hour)},
			want:  []interval{{"team-a", hour(16), 0, 2, 0, 1500}, {"team-a", hour(18), 1, 2, 1, 30}},
		},
		"days in UTC": {
			query: ActivityQuery{Namespace: "team-a", Since: now.Add(-7 * 24 * time.Hour), Daily: true},
			want:  []interval{{"team-a", hour(-24), 0, 1, 0, 9000}, {"team-a", hour(0), 1, 5, 1, 1541}},
		},
		// Midnight is at 17:00 UTC.
		"days in another time zone": {
			query: ActivityQuery{Namespace: "team-a", Since: now.Add(-7 * 24 * time.Hour), Daily: true, Location: hanoi},
			want:  []interval{{"team-a", hour(-7), 0, 3, 0, 10500}, {"team-a", hour(17), 1, 3, 1, 41}},
		},
		"nothing": {query: ActivityQuery{Namespace: "team-c"}, want: []interval{}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := s.ActivityIntervals(ctx, tc.query)
			if err != nil {
				t.Fatal(err)
			}
			have := make([]interval, len(got))
			for i, g := range got {
				have[i] = interval{g.Namespace, g.Start.UTC(), g.RunsEnded, g.Steps, g.Denials, g.CostMicros}
			}
			if !reflect.DeepEqual(have, tc.want) {
				t.Errorf("intervals =\n%+v, want\n%+v", have, tc.want)
			}
		})
	}

	unknown := time.FixedZone("Mars/Olympus", 0)
	if _, err := s.ActivityIntervals(ctx, ActivityQuery{Daily: true, Location: unknown}); !errors.Is(err, ErrTimeZone) {
		t.Errorf("error = %v, want an unknown time zone", err)
	}
}
