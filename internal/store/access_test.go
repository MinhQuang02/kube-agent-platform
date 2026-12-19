package store

import (
	"context"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

func TestAccessSince(t *testing.T) {
	now := base.Add(-24 * time.Hour)
	s := testStore(t, func() time.Time { return now })
	ctx := context.Background()
	step := func(id string, kind event.Kind, at time.Time, allowed bool, source policy.Source, f func(*event.Step)) event.Step {
		st := event.Step{ID: id, Time: at, Kind: kind, Namespace: "team-a", Agent: "triage", RunID: "run-1",
			Decision: event.Decision{Allowed: allowed, Source: source}}
		f(&st)
		return st
	}
	gpt := func(st *event.Step) { st.Provider, st.Model = "openai", "gpt-5" }
	search := func(st *event.Step) { st.Server, st.Tool = "tickets", "search" }
	// The day before.
	if err := s.Record(ctx, []event.Step{step("y1", event.KindModelCall, now, true, "", gpt)}); err != nil {
		t.Fatal(err)
	}
	now = base
	steps := []event.Step{
		step("s1", event.KindModelCall, base, true, "", gpt),
		step("s2", event.KindModelCall, base.Add(time.Minute), false, policy.SourceCapability,
			func(st *event.Step) { st.Provider, st.Model = "openai", "o3" }),
		// Denials by limits are not access decisions.
		step("s3", event.KindModelCall, base.Add(2*time.Minute), false, policy.SourceLimit, gpt),
		step("s4", event.KindToolCall, base.Add(3*time.Minute), true, "", search),
		step("s5", event.KindToolCall, base.Add(4*time.Minute), false, policy.SourcePolicy, search),
		// Tool server requests other than tool calls have no tool.
		step("s6", event.KindToolCall, base.Add(5*time.Minute), true, "", func(st *event.Step) { st.Server = "tickets" }),
		step("s7", event.KindEgress, base.Add(6*time.Minute), false, policy.SourceCapability,
			func(st *event.Step) { st.Host = "example.com" }),
		step("s8", event.KindRunEnded, base.Add(7*time.Minute), true, "", func(*event.Step) {}),
	}
	if err := s.Record(ctx, steps); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(ctx, steps); err != nil {
		t.Fatal(err)
	}

	got, err := s.AccessSince(ctx, "team-a", "", base.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		kind, target    string
		allowed, denied int64
	}
	want := []row{
		{"Host", "example.com", 0, 1},
		{"Model", "openai/gpt-5", 2, 0},
		{"Model", "openai/o3", 0, 1},
		{"Tool", "tickets/search", 1, 1},
	}
	if len(got) != len(want) {
		t.Fatalf("access = %+v", got)
	}
	for i, w := range want {
		g := got[i]
		if g.Kind != w.kind || g.Target != w.target || g.Allowed != w.allowed || g.Denied != w.denied {
			t.Errorf("access[%d] = %+v, want %+v", i, g, w)
		}
	}
	if got[3].LastAllowed == nil || !got[3].LastAllowed.Equal(base.Add(3*time.Minute)) ||
		got[3].LastDenied == nil || !got[3].LastDenied.Equal(base.Add(4*time.Minute)) {
		t.Errorf("tool times = %v, %v", got[3].LastAllowed, got[3].LastDenied)
	}
	if got[0].LastAllowed != nil {
		t.Errorf("host last allowed = %v", got[0].LastAllowed)
	}

	// Only today.
	today, err := s.AccessSince(ctx, "", "triage", base)
	if err != nil {
		t.Fatal(err)
	}
	if len(today) != 4 || today[1].Allowed != 1 {
		t.Errorf("today = %+v", today)
	}

	// Retention removes the days entirely older than the cutoff.
	now = base.Add(24 * time.Hour)
	if err := s.Maintain(ctx, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	all, err := s.AccessSince(ctx, "", "", base.Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 4 || all[1].Allowed != 1 {
		t.Errorf("after retention = %+v", all)
	}
}
