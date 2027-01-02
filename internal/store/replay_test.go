package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

func TestReplay(t *testing.T) {
	s := testStore(t, func() time.Time { return base.Add(time.Hour) })
	ctx := context.Background()
	payload := json.RawMessage(`{"amount": 5}`)
	call := model("s2", "run-1", base.Add(2*time.Second), 10)
	call.Request, call.Response = payload, payload
	tool := event.Step{ID: "s3", Time: base.Add(3 * time.Second), Kind: event.KindToolCall, Namespace: "team-a", Agent: "triage",
		RunID: "run-2", Server: "shop", Tool: "refund", Request: payload, Response: payload, Decision: event.Decision{Allowed: true}}
	exec := event.Step{ID: "s4", Time: base.Add(4 * time.Second), Kind: event.KindProcessExec, Namespace: "team-a", Agent: "triage",
		Decision: event.Decision{Allowed: true}, Process: &event.Process{Binary: "/bin/sh"}}
	otherAgent := model("s5", "run-3", base.Add(5*time.Second), 10)
	otherAgent.Agent = "billing"
	otherNamespace := model("s6", "run-4", base.Add(6*time.Second), 10)
	otherNamespace.Namespace = "team-b"
	late := model("s7", "run-2", base.Add(7*time.Second), 10)
	// Steps arrive in any order.
	steps := []event.Step{late, tool, call, model("s1", "run-1", base.Add(time.Second), 10), exec, otherAgent, otherNamespace}
	if err := s.Record(ctx, steps); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name      string
		agents    []string
		since     time.Duration
		until     time.Duration
		max       int
		want      string
		truncated bool
		earlier   string
	}{
		{name: "one agent", agents: []string{"triage"}, until: time.Minute, max: 10, want: "[s1 s2 s3 s7]", earlier: "[]"},
		{name: "two agents", agents: []string{"billing", "triage"}, until: time.Minute, max: 10, want: "[s1 s2 s3 s5 s7]", earlier: "[]"},
		{name: "no agent", until: time.Minute, max: 10, want: "[]", earlier: "[]"},
		{name: "part of a run", agents: []string{"triage"}, since: 2 * time.Second, until: time.Minute, max: 10, want: "[s2 s3 s7]", earlier: "[run-1]"},
		{name: "until", agents: []string{"triage"}, until: 3 * time.Second, max: 10, want: "[s1 s2]", earlier: "[]"},
		{name: "exactly the maximum", agents: []string{"triage"}, until: time.Minute, max: 4, want: "[s1 s2 s3 s7]", earlier: "[]"},
		{name: "more than the maximum", agents: []string{"triage"}, until: time.Minute, max: 1, want: "[s7]", truncated: true, earlier: "[run-2]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := ReplayQuery{Namespace: "team-a", Agents: tt.agents, Since: base.Add(tt.since), Until: base.Add(tt.until), MaxSteps: tt.max}
			period, err := s.ReplayPeriod(ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			if period.Truncated != tt.truncated || (!tt.truncated && !period.From.Equal(q.Since)) {
				t.Errorf("period = %+v, want truncated = %v", period, tt.truncated)
			}
			earlier := []string{}
			for _, r := range period.Earlier {
				earlier = append(earlier, r.Run)
			}
			if got := fmt.Sprint(earlier); got != tt.earlier {
				t.Errorf("earlier runs = %s, want %s", got, tt.earlier)
			}
			ids := []string{}
			err = s.Replay(ctx, q, period.From, func(step *event.Step) error {
				ids = append(ids, step.ID)
				if step.Response != nil || (step.Request != nil) != (step.Kind == event.KindToolCall) {
					t.Errorf("payloads of %s %s: request %s, response %s", step.Kind, step.ID, step.Request, step.Response)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprint(ids); got != tt.want {
				t.Errorf("steps = %s, want %s", got, tt.want)
			}
		})
	}

	stop := errors.New("stop")
	q := ReplayQuery{Namespace: "team-a", Agents: []string{"triage"}, Since: base, Until: base.Add(time.Minute), MaxSteps: 10}
	if err := s.Replay(ctx, q, base, func(*event.Step) error { return stop }); !errors.Is(err, stop) {
		t.Errorf("error of the callback = %v, want it returned", err)
	}
}
