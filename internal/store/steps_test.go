package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

func TestListSteps(t *testing.T) {
	s := testStore(t, func() time.Time { return base.Add(time.Hour) })
	ctx := context.Background()
	denied := model("s2", "run-1", base.Add(time.Second), 0)
	denied.Kind, denied.Usage, denied.Decision = event.KindToolCall, nil, event.Decision{Source: "Policy"}
	exec := event.Step{ID: "rt-1", Time: base.Add(2 * time.Second), Kind: event.KindProcessExec, Namespace: "team-a",
		Agent: "triage", Pod: "triage-abc", Decision: event.Decision{Allowed: true}, Process: &event.Process{Binary: "/bin/sh"}}
	other := model("s4", "run-2", base.Add(3*time.Second), 10)
	other.Namespace, other.Agent = "team-b", "billing"
	if err := s.Record(ctx, []event.Step{model("s1", "run-1", base, 10), denied, exec, other}); err != nil {
		t.Fatal(err)
	}

	ids := func(q StepQuery) string {
		t.Helper()
		page, err := s.ListSteps(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, st := range page.Steps {
			out = append(out, st.ID)
		}
		return fmt.Sprint(out)
	}
	no := false
	for _, tt := range []struct {
		name string
		q    StepQuery
		want string
	}{
		{"all", StepQuery{}, "[s4 rt-1 s2 s1]"},
		{"namespace", StepQuery{Namespace: "team-a"}, "[rt-1 s2 s1]"},
		{"agent", StepQuery{Namespace: "team-b", Agent: "billing"}, "[s4]"},
		{"run", StepQuery{Namespace: "team-a", RunID: "run-1"}, "[s2 s1]"},
		{"pod", StepQuery{Namespace: "team-a", Pod: "triage-abc"}, "[rt-1]"},
		{"kind", StepQuery{Kind: string(event.KindProcessExec)}, "[rt-1]"},
		{"denied", StepQuery{Allowed: &no}, "[s2]"},
		{"since", StepQuery{Since: base.Add(2 * time.Second)}, "[s4 rt-1]"},
	} {
		if got := ids(tt.q); got != tt.want {
			t.Errorf("%s: steps = %s, want %s", tt.name, got, tt.want)
		}
	}

	first, err := s.ListSteps(ctx, StepQuery{Namespace: "team-a", Limit: 2})
	if err != nil || len(first.Steps) != 2 || first.Next == "" {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	second, err := s.ListSteps(ctx, StepQuery{Namespace: "team-a", Limit: 2, Cursor: first.Next})
	if err != nil || len(second.Steps) != 1 || second.Steps[0].ID != "s1" || second.Next != "" {
		t.Errorf("second page = %+v, %v", second, err)
	}
	if _, err := s.ListSteps(ctx, StepQuery{Cursor: "not a cursor"}); !errors.Is(err, ErrInvalidCursor) {
		t.Errorf("invalid cursor: %v", err)
	}
	page, _ := s.ListSteps(ctx, StepQuery{Pod: "triage-abc"})
	if len(page.Steps) != 1 || page.Steps[0].Process == nil || page.Steps[0].Process.Binary != "/bin/sh" {
		t.Errorf("step details were not preserved: %+v", page.Steps)
	}
}
