package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

var detect = AnomalyOptions{Window: 14 * 24 * time.Hour, LearningPeriod: 72 * time.Hour, MinRuns: 20, Factor: 3}

// advance moves the clock and creates the partitions of the new day, like
// periodic maintenance.
func advance(t *testing.T, s *Store, c *clock, d time.Duration) {
	t.Helper()
	c.Advance(d)
	if err := s.ensurePartitions(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func toolStep(id, agent, run, tool string, at time.Time) event.Step {
	return event.Step{ID: id, Time: at, Kind: event.KindToolCall, Namespace: "team-a", Agent: agent, RunID: run,
		Server: "tickets", Tool: tool, Decision: event.Decision{Allowed: true}}
}

func TestDetectNewAccess(t *testing.T) {
	c := &clock{now: base}
	s := testStore(t, c.Now)
	ctx := context.Background()
	record := func(steps ...event.Step) []Anomaly {
		t.Helper()
		got, err := s.RecordAndDetect(ctx, steps, detect)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	// Everything is new to an agent that is still learning.
	if got := record(toolStep("a1", "triage", "run-1", "search", base)); len(got) != 0 {
		t.Fatalf("first use by a new agent = %+v", got)
	}
	advance(t, s, c, 48*time.Hour)
	if got := record(toolStep("a2", "triage", "run-2", "list", c.Now())); len(got) != 0 {
		t.Fatalf("new tool in the learning period = %+v", got)
	}

	advance(t, s, c, 48*time.Hour)
	at := c.Now()
	denied := toolStep("b0", "triage", "run-3", "close_all", at)
	denied.Decision = event.Decision{Source: policy.SourcePolicy}
	batch := []event.Step{
		denied,
		toolStep("b1", "triage", "run-3", "search", at),
		toolStep("b2", "triage", "run-3", "close_all", at.Add(time.Second)),
		toolStep("b3", "triage", "run-4", "close_all", at.Add(2*time.Second)),
		// Another agent has its own history.
		toolStep("b4", "writer", "run-9", "close_all", at),
	}
	got := record(batch...)
	if len(got) != 1 {
		t.Fatalf("anomalies = %+v, want the first allowed use of close_all by triage", got)
	}
	a := got[0]
	if a.Type != recordsv1alpha1.AnomalyNewAccess || a.Namespace != "team-a" || a.Agent != "triage" || a.Run != "run-3" ||
		!a.Time.Equal(at.Add(time.Second)) || a.Access == nil || *a.Access != (recordsv1alpha1.AnomalousAccess{Kind: "Tool", Target: "tickets/close_all"}) {
		t.Errorf("anomaly = %+v, access %+v", a, a.Access)
	}
	// A batch that is delivered again, and later uses, report nothing.
	if got := record(batch...); len(got) != 0 {
		t.Errorf("repeated batch = %+v", got)
	}
	if got := record(toolStep("b5", "triage", "run-5", "close_all", at.Add(time.Minute))); len(got) != 0 {
		t.Errorf("second use = %+v", got)
	}

	// Steps recorded without detection extend the history all the same.
	if err := s.Record(ctx, []event.Step{toolStep("b6", "triage", "run-5", "reopen", at.Add(time.Minute))}); err != nil {
		t.Fatal(err)
	}
	if got := record(toolStep("b7", "triage", "run-5", "reopen", at.Add(2*time.Minute))); len(got) != 0 {
		t.Errorf("known tool = %+v", got)
	}

	// A target not used for longer than the window is new again.
	advance(t, s, c, 13*24*time.Hour)
	if got := record(toolStep("c1", "triage", "run-6", "list", c.Now())); len(got) != 1 || got[0].Access.Target != "tickets/list" {
		t.Errorf("target last used before the window = %+v", got)
	}
}

func TestDetectNewAccessOfAgentsWithManyTargets(t *testing.T) {
	c := &clock{now: base}
	s := testStore(t, c.Now)
	ctx := context.Background()
	host := func(i int, at time.Time) event.Step {
		return event.Step{ID: fmt.Sprintf("h%d", i), Time: at, Kind: event.KindEgress, Namespace: "team-a", Agent: "browser", RunID: "run-1",
			Host: fmt.Sprintf("site-%d.example.com", i), Port: 443, Decision: event.Decision{Allowed: true}}
	}
	steps := make([]event.Step, 0, maxKnownTargets)
	for i := range maxKnownTargets {
		steps = append(steps, host(i, base))
	}
	if err := s.Record(ctx, steps); err != nil {
		t.Fatal(err)
	}
	advance(t, s, c, 96*time.Hour)
	if got, err := s.RecordAndDetect(ctx, []event.Step{host(1000, c.Now())}, detect); err != nil || len(got) != 0 {
		t.Errorf("another host of an agent that uses many = %+v, %v", got, err)
	}
	// Its tools are still compared.
	if got, err := s.RecordAndDetect(ctx, []event.Step{toolStep("t1", "browser", "run-2", "search", c.Now())}, detect); err != nil || len(got) != 1 {
		t.Errorf("first tool = %+v, %v", got, err)
	}
}

func TestDetectNewPrograms(t *testing.T) {
	c := &clock{now: base}
	s := testStore(t, c.Now)
	ctx := context.Background()
	exec := func(id, binary string) event.Step {
		return event.Step{ID: id, Time: c.Now(), Kind: event.KindProcessExec, Namespace: "team-a", Agent: "triage", RunID: "run-1",
			Process: &event.Process{Binary: binary}, Decision: event.Decision{Allowed: true}}
	}
	record := func(steps ...event.Step) []Anomaly {
		t.Helper()
		got, err := s.RecordAndDetect(ctx, steps, detect)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	record(toolStep("t1", "triage", "run-1", "search", base))
	advance(t, s, c, 96*time.Hour)
	// The agent has a history of requests, but its programs are observed for
	// the first time.
	if got := record(exec("p1", "/usr/bin/python3")); len(got) != 0 {
		t.Fatalf("first observed program = %+v", got)
	}
	advance(t, s, c, 96*time.Hour)
	file := event.Step{ID: "f1", Time: c.Now(), Kind: event.KindFileAccess, Namespace: "team-a", Agent: "triage", RunID: "run-1",
		Path: "/etc/shadow", Decision: event.Decision{Allowed: true}}
	got := record(exec("p2", "/usr/bin/python3"), exec("p3", "/usr/bin/nc"), file)
	if len(got) != 2 {
		t.Fatalf("anomalies = %+v", got)
	}
	seen := map[string]bool{}
	for _, a := range got {
		seen[a.Access.Kind+" "+a.Access.Target] = true
	}
	if !seen["Program /usr/bin/nc"] || !seen["File /etc/shadow"] {
		t.Errorf("anomalies = %v", seen)
	}
	// Access graphs compare grants with requests only.
	access, err := s.AccessSince(ctx, "team-a", "", base)
	if err != nil || len(access) != 1 || access[0].Kind != AccessTool {
		t.Errorf("AccessSince() = %+v, %v", access, err)
	}
}

// recordRun records a run with a number of tool calls and a cost.
func recordRun(t *testing.T, s *Store, run string, tools int, cost int64, at time.Time, d time.Duration) []Anomaly {
	t.Helper()
	steps := []event.Step{{ID: run + "-m", Time: at, Kind: event.KindModelCall, Namespace: "team-a", Agent: "triage", RunID: run,
		Provider: "openai", Model: "gpt-5", Usage: &event.Usage{InputTokens: 100, OutputTokens: 20, CostMicros: cost},
		Decision: event.Decision{Allowed: true}}}
	for i := range tools {
		steps = append(steps, toolStep(fmt.Sprintf("%s-t%d", run, i), "triage", run, "search", at))
	}
	steps = append(steps, event.Step{ID: run + "-end", Time: at.Add(d), Kind: event.KindRunEnded, Namespace: "team-a", Agent: "triage",
		RunID: run, Decision: event.Decision{Allowed: true}})
	got, err := s.RecordAndDetect(context.Background(), steps, detect)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestDetectRunOutliers(t *testing.T) {
	s := testStore(t, func() time.Time { return base })
	at := base.Add(-2 * time.Hour)
	for i := range detect.MinRuns - 1 {
		if got := recordRun(t, s, fmt.Sprintf("run-%d", i), 6, 70_000, at.Add(time.Duration(i)*time.Minute), 10*time.Second); len(got) != 0 {
			t.Fatalf("ordinary run = %+v", got)
		}
	}
	if got := recordRun(t, s, "early", 60, 70_000, at, 10*time.Second); len(got) != 0 {
		t.Fatalf("outlier without a baseline = %+v", got)
	}

	// 60 tool calls are far more than 3 times the 95th percentile; the cost
	// and the duration are ordinary.
	got := recordRun(t, s, "loop", 60, 80_000, base.Add(-time.Hour), 20*time.Second)
	if len(got) != 1 {
		t.Fatalf("anomalies = %+v", got)
	}
	m := got[0].Metric
	if got[0].Type != recordsv1alpha1.AnomalyRunOutlier || got[0].Run != "loop" || !got[0].Time.Equal(base.Add(-time.Hour+20*time.Second)) ||
		m == nil || m.Name != "toolCalls" || m.Value != 60 || m.Runs != int64(detect.MinRuns) || m.Percentile95 != 9 || m.Threshold != 27 {
		t.Errorf("anomaly = %+v, metric %+v", got[0], m)
	}
	// A run that ends again is reported once.
	again := event.Step{ID: "loop-end-2", Time: base.Add(-30 * time.Minute), Kind: event.KindRunEnded, Namespace: "team-a", Agent: "triage",
		RunID: "loop", Decision: event.Decision{Allowed: true}}
	if got, err := s.RecordAndDetect(context.Background(), []event.Step{again}, detect); err != nil ||
		len(got) != 1 || got[0].Metric.Name != "durationMs" {
		t.Errorf("second end = %+v, %v; want only the duration, which grew", got, err)
	}
	if got := recordRun(t, s, "costly", 6, 900_000, base.Add(-20*time.Minute), 5*time.Minute); len(got) != 2 ||
		got[0].Metric.Name != "costMicros" || got[1].Metric.Name != "durationMs" {
		t.Errorf("costly and long run = %+v", got)
	}
}

func TestListAnomalies(t *testing.T) {
	c := &clock{now: base}
	s := testStore(t, c.Now)
	ctx := context.Background()
	if err := s.Record(ctx, []event.Step{toolStep("a1", "triage", "run-0", "search", base), toolStep("a2", "writer", "run-0", "search", base)}); err != nil {
		t.Fatal(err)
	}
	advance(t, s, c, 96*time.Hour)
	at := c.Now()
	if _, err := s.RecordAndDetect(ctx, []event.Step{
		toolStep("b1", "triage", "run-1", "one", at.Add(-3*time.Minute)),
		toolStep("b2", "triage", "run-2", "two", at.Add(-2*time.Minute)),
		toolStep("b3", "writer", "run-3", "three", at.Add(-time.Minute)),
	}, detect); err != nil {
		t.Fatal(err)
	}
	targets := func(q AnomalyQuery) (got []string, next string) {
		t.Helper()
		page, err := s.ListAnomalies(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range page.Anomalies {
			got = append(got, a.Access.Target)
		}
		return got, page.Next
	}
	for name, tt := range map[string]struct {
		q    AnomalyQuery
		want string
	}{
		"all":       {AnomalyQuery{}, "[tickets/three tickets/two tickets/one]"},
		"namespace": {AnomalyQuery{Namespace: "team-b"}, "[]"},
		"agent":     {AnomalyQuery{Namespace: "team-a", Agent: "triage"}, "[tickets/two tickets/one]"},
		"run":       {AnomalyQuery{Namespace: "team-a", Run: "run-1"}, "[tickets/one]"},
		"type":      {AnomalyQuery{Type: recordsv1alpha1.AnomalyRunOutlier}, "[]"},
		"since":     {AnomalyQuery{Since: at.Add(-90 * time.Second)}, "[tickets/three]"},
	} {
		if got, _ := targets(tt.q); fmt.Sprint(got) != tt.want {
			t.Errorf("%s = %v, want %s", name, got, tt.want)
		}
	}
	first, next := targets(AnomalyQuery{Limit: 2})
	rest, end := targets(AnomalyQuery{Limit: 2, Cursor: next})
	if fmt.Sprint(first, rest) != "[tickets/three tickets/two] [tickets/one]" || next == "" || end != "" {
		t.Errorf("pages = %v, %v, cursors %q, %q", first, rest, next, end)
	}
	if _, err := s.ListAnomalies(ctx, AnomalyQuery{Cursor: "x"}); !errors.Is(err, ErrInvalidCursor) {
		t.Errorf("invalid cursor error = %v", err)
	}

	page, err := s.ListAnomalies(ctx, AnomalyQuery{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if a, err := s.GetAnomaly(ctx, "team-a", page.Anomalies[0].ID); err != nil || a.Access.Target != "tickets/three" {
		t.Errorf("GetAnomaly() = %+v, %v", a, err)
	}
	if _, err := s.GetAnomaly(ctx, "team-b", page.Anomalies[0].ID); !errors.Is(err, ErrAnomalyNotFound) {
		t.Errorf("anomaly of another namespace error = %v", err)
	}
	advance(t, s, c, 48*time.Hour)
	if err := s.Maintain(ctx, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if got, _ := targets(AnomalyQuery{}); len(got) != 0 {
		t.Errorf("anomalies after the retention period = %v", got)
	}
}

func TestFallbackIsNotNewAccess(t *testing.T) {
	c := &clock{now: base}
	s := testStore(t, c.Now)
	ctx := context.Background()
	call := func(id, model string, fallback *event.Fallback) []Anomaly {
		t.Helper()
		got, err := s.RecordAndDetect(ctx, []event.Step{{ID: id, Kind: event.KindModelCall, Namespace: "team-a", Agent: "triage", RunID: "run-" + id,
			Time: c.Now(), Provider: "openai", Model: model, Fallback: fallback, Decision: event.Decision{Allowed: true}}}, detect)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	call("m1", "gpt-5", nil)
	advance(t, s, c, 96*time.Hour)
	call("m2", "gpt-5", nil)
	if got := call("m3", "gpt-5-mini", &event.Fallback{RequestedModel: "gpt-5", Budget: "team"}); len(got) != 0 {
		t.Errorf("a model that a budget chose = %+v", got)
	}
	if got := call("m4", "gpt-4o", nil); len(got) != 1 || got[0].Access.Target != "openai/gpt-4o" {
		t.Errorf("a model that the agent chose = %+v", got)
	}
}
