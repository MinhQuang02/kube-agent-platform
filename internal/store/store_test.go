package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// testStore opens a store in a schema of its own. The tests run only if
// KAP_TEST_DATABASE_URL names a PostgreSQL database they may write to.
func testStore(t *testing.T, now func() time.Time) *Store {
	t.Helper()
	base := os.Getenv("KAP_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("KAP_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("kap_test_%d", time.Now().UnixNano())
	conn, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		_ = conn.Close(context.Background())
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	s, err := Open(ctx, Options{URL: u.String(), Now: now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

var base = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

func model(id, run string, at time.Time, cost int64) event.Step {
	return event.Step{
		ID: id, Time: at, Kind: event.KindModelCall, Namespace: "team-a", Agent: "triage", Mode: "Service", RunID: run,
		Provider: "openai", Model: "gpt", Decision: event.Decision{Allowed: true},
		Usage: &event.Usage{InputTokens: 100, OutputTokens: 10, CostMicros: cost},
	}
}

// Agents choose the names of the tools and the IDs of the runs that they use, and
// servers what they answer. Nothing of it may keep steps out of the records.
func TestRecordAcceptsAnyStep(t *testing.T) {
	// Text that the database cannot compress to fit into an index.
	r := rand.New(rand.NewPCG(1, 2))
	long := make([]byte, 20_000)
	for i := range long {
		long[i] = byte('!' + r.IntN(90))
	}
	deep := strings.Repeat("[", 9_000) + strings.Repeat("]", 9_000)
	for name, step := range map[string]event.Step{
		"NUL character":       {Kind: event.KindToolCall, RunID: "r", Server: "tickets", Tool: "a\x00b"},
		"NUL in a payload":    {Kind: event.KindToolCall, RunID: "r", Server: "tickets", Tool: "a", Request: json.RawMessage(`{"a":"\u0000"}`)},
		"surrogate":           {Kind: event.KindToolCall, RunID: "r", Server: "tickets", Tool: "a", Response: json.RawMessage(`{"a":"\ud800"}`)},
		"number in a payload": {Kind: event.KindToolCall, RunID: "r", Server: "tickets", Tool: "a", Request: json.RawMessage(`{"a":1e999999}`)},
		"deep payload":        {Kind: event.KindToolCall, RunID: "r", Server: "tickets", Tool: "a", Request: json.RawMessage(deep)},
		"invalid payload":     {Kind: event.KindToolCall, RunID: "r", Server: "tickets", Tool: "a", Request: json.RawMessage(`{"a"`)},
		"long tool name":      {Kind: event.KindToolCall, RunID: "r", Server: "tickets", Tool: string(long)},
		"long run ID":         {Kind: event.KindToolCall, RunID: string(long), Server: "tickets", Tool: "x"},
		"long host":           {Kind: event.KindEgress, RunID: "r", Host: string(long)},
		"long path":           {Kind: event.KindFileAccess, RunID: "r", Path: string(long), Process: &event.Process{Binary: string(long)}},
		"token overflow":      {Kind: event.KindModelCall, RunID: "r", Provider: "p", Model: "m", Usage: &event.Usage{InputTokens: 9e18}},
	} {
		t.Run(name, func(t *testing.T) {
			s := testStore(t, func() time.Time { return base.Add(time.Minute) })
			ctx := context.Background()
			step.Time, step.Namespace, step.Agent, step.Decision.Allowed = base, "team-a", "triage", true
			var batch []event.Step
			for i := range 5 {
				batch = append(batch, model(fmt.Sprintf("good-%d", i), "run-1", base.Add(time.Duration(i)*time.Second), 1000))
				step.ID = fmt.Sprintf("bad-%d", i)
				batch = append(batch, step)
			}
			// The batch is delivered twice, as after a lost response.
			for range 2 {
				if err := s.Record(ctx, batch); err != nil {
					t.Fatal(err)
				}
			}
			records, err := s.AuditRecords(ctx, "team-a", "triage", 1, 100)
			if err != nil {
				t.Fatal(err)
			}
			if r := audit.Verify(records, nil, audit.VerifyOptions{Namespace: "team-a", Agent: "triage"}); len(records) != 10 || len(r.Problems) > 0 {
				t.Errorf("%d steps are in the audit chain, want 10; problems: %v", len(records), r.Problems)
			}
			if run, err := s.GetRun(ctx, "team-a", "triage", "run-1"); err != nil || run.ModelCalls != 5 || run.CostMicros != 5000 {
				t.Errorf("run = %+v, %v; want the totals of 5 calls", run, err)
			}
		})
	}
}

func TestRecordAggregatesRuns(t *testing.T) {
	s := testStore(t, func() time.Time { return base.Add(time.Minute) })
	ctx := context.Background()
	steps := []event.Step{
		model("s1", "run-1", base, 1000),
		{ID: "s2", Time: base.Add(time.Second), Kind: event.KindToolCall, Namespace: "team-a", Agent: "triage", RunID: "run-1",
			Server: "tickets", Tool: "close", Decision: event.Decision{Allowed: false, Source: "Policy", Reason: "denied"}},
		{ID: "s3", Time: base.Add(2 * time.Second), Kind: event.KindEgress, Namespace: "team-a", Agent: "triage", RunID: "run-1",
			Host: "example.com", Decision: event.Decision{Allowed: true}},
		// Steps without a run are recorded but not aggregated.
		{ID: "s4", Time: base, Kind: event.KindEgress, Namespace: "team-a", Agent: "triage", Decision: event.Decision{Allowed: true}},
	}
	if err := s.Record(ctx, steps); err != nil {
		t.Fatal(err)
	}
	// Redelivered steps are counted once.
	if err := s.Record(ctx, steps[:2]); err != nil {
		t.Fatal(err)
	}
	ended := event.Step{ID: "s5", Time: base.Add(3 * time.Second), Kind: event.KindRunEnded, Namespace: "team-a", Agent: "triage",
		RunID: "run-1", Decision: event.Decision{Allowed: true}, RunUsage: &event.RunUsage{Steps: 3}}
	if err := s.Record(ctx, []event.Step{model("s6", "run-1", base.Add(2500*time.Millisecond), 500), ended}); err != nil {
		t.Fatal(err)
	}

	r, err := s.GetRun(ctx, "team-a", "triage", "run-1")
	if err != nil {
		t.Fatal(err)
	}
	want := Run{
		Namespace: "team-a", Agent: "triage", ID: "run-1", Mode: "Service",
		Steps: 4, ModelCalls: 2, ToolCalls: 1, Egress: 1, Denials: 1, InputTokens: 200, OutputTokens: 20, CostMicros: 1500,
	}
	got := *r
	if !got.StartedAt.Equal(base) || !got.LastStepAt.Equal(base.Add(3*time.Second)) || got.EndedAt == nil || !got.EndedAt.Equal(base.Add(3*time.Second)) {
		t.Errorf("times = %v %v %v", got.StartedAt, got.LastStepAt, got.EndedAt)
	}
	got.StartedAt, got.LastStepAt, got.EndedAt = time.Time{}, time.Time{}, nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("run = %+v\nwant  %+v", got, want)
	}

	recorded, err := s.Steps(ctx, r, 0)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, st := range recorded {
		ids = append(ids, st.ID)
	}
	if fmt.Sprint(ids) != "[s1 s2 s3 s6 s5]" {
		t.Errorf("steps = %v", ids)
	}
	if recorded[1].Decision.Reason != "denied" || recorded[1].Tool != "close" {
		t.Errorf("step details were not preserved: %+v", recorded[1])
	}

	if _, err := s.GetRun(ctx, "team-a", "triage", "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing run: %v", err)
	}
	if r, err := s.GetRun(ctx, "team-a", "", "run-1"); err != nil || r.Agent != "triage" {
		t.Errorf("run by ID = %+v, %v", r, err)
	}
	if _, err := s.GetRun(ctx, "team-b", "", "run-1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("run of another namespace: %v", err)
	}
	if _, err := s.GetRun(ctx, "team-a", "triage", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("steps without a run formed a run: %v", err)
	}
}

func TestRecordClampsStepTimes(t *testing.T) {
	now := base
	s := testStore(t, func() time.Time { return now })
	ctx := context.Background()
	if err := s.Record(ctx, []event.Step{
		model("past", "run-past", base.AddDate(-1, 0, 0), 1),
		model("future", "run-future", base.AddDate(1, 0, 0), 1),
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"run-past", "run-future"} {
		r, err := s.GetRun(ctx, "team-a", "triage", id)
		if err != nil {
			t.Fatal(err)
		}
		if !r.StartedAt.Equal(base) {
			t.Errorf("%s started at %v, want the time of receipt", id, r.StartedAt)
		}
	}
}

func TestRecordConcurrently(t *testing.T) {
	s := testStore(t, func() time.Time { return base })
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for w := range 8 {
		wg.Go(func() {
			var batch []event.Step
			for i := range 50 {
				batch = append(batch, model(fmt.Sprintf("w%d-%d", w, i), "shared", base.Add(time.Duration(i)*time.Millisecond), 10))
			}
			errs <- s.Record(ctx, batch)
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	r, err := s.GetRun(ctx, "team-a", "triage", "shared")
	if err != nil {
		t.Fatal(err)
	}
	if r.Steps != 400 || r.CostMicros != 4000 {
		t.Errorf("run = %+v", r)
	}
}

func TestListRuns(t *testing.T) {
	s := testStore(t, func() time.Time { return base.Add(time.Hour) })
	ctx := context.Background()
	var steps []event.Step
	for i := range 5 {
		st := model(fmt.Sprintf("a%d", i), fmt.Sprintf("run-a%d", i), base.Add(time.Duration(i)*time.Minute), 1)
		steps = append(steps, st)
	}
	other := model("b0", "run-b0", base.Add(90*time.Second), 1)
	other.Agent = "billing"
	elsewhere := model("c0", "run-c0", base, 1)
	elsewhere.Namespace = "team-b"
	steps = append(steps, other, elsewhere)
	if err := s.Record(ctx, steps); err != nil {
		t.Fatal(err)
	}

	page, err := s.ListRuns(ctx, RunQuery{Namespace: "team-a", Limit: 4})
	if err != nil {
		t.Fatal(err)
	}
	if got := runIDs(page.Runs); got != "[run-a4 run-a3 run-a2 run-b0]" || page.Next == "" {
		t.Fatalf("first page = %s, next %q", got, page.Next)
	}
	page, err = s.ListRuns(ctx, RunQuery{Namespace: "team-a", Limit: 4, Cursor: page.Next})
	if err != nil {
		t.Fatal(err)
	}
	if got := runIDs(page.Runs); got != "[run-a1 run-a0]" || page.Next != "" {
		t.Fatalf("second page = %s, next %q", got, page.Next)
	}

	page, err = s.ListRuns(ctx, RunQuery{Namespace: "team-a", Agent: "billing"})
	if err != nil || runIDs(page.Runs) != "[run-b0]" {
		t.Errorf("agent filter = %v, %v", page.Runs, err)
	}
	page, err = s.ListRuns(ctx, RunQuery{Namespace: "team-a", Since: base.Add(3 * time.Minute)})
	if err != nil || runIDs(page.Runs) != "[run-a4 run-a3]" {
		t.Errorf("since filter = %s, %v", runIDs(page.Runs), err)
	}
	page, err = s.ListRuns(ctx, RunQuery{Namespace: "team-c"})
	if err != nil || page.Runs == nil || len(page.Runs) != 0 {
		t.Errorf("empty namespace = %#v, %v", page.Runs, err)
	}
	// Runs of all namespaces; run-c0 and run-a0 started at the same time.
	page, err = s.ListRuns(ctx, RunQuery{Limit: 6})
	if err != nil || runIDs(page.Runs) != "[run-a4 run-a3 run-a2 run-b0 run-a1 run-c0]" {
		t.Fatalf("all namespaces = %s, %v", runIDs(page.Runs), err)
	}
	page, err = s.ListRuns(ctx, RunQuery{Limit: 6, Cursor: page.Next})
	if err != nil || runIDs(page.Runs) != "[run-a0]" || page.Next != "" {
		t.Errorf("all namespaces, second page = %s, %v", runIDs(page.Runs), err)
	}
	if _, err := s.ListRuns(ctx, RunQuery{Namespace: "team-a", Cursor: "not-a-cursor"}); !errors.Is(err, ErrInvalidCursor) {
		t.Errorf("invalid cursor: %v", err)
	}
}

func runIDs(runs []Run) string {
	ids := make([]string, len(runs))
	for i := range runs {
		ids[i] = runs[i].ID
	}
	return fmt.Sprint(ids)
}

func TestMaintainAppliesRetention(t *testing.T) {
	now := base
	s := testStore(t, func() time.Time { return now })
	ctx := context.Background()
	if err := s.Record(ctx, []event.Step{
		model("old", "run-old", base.Add(-36*time.Hour), 1),
		model("new", "run-new", base, 1),
	}); err != nil {
		t.Fatal(err)
	}
	// Time moves on: partitions for the new day are created and data older
	// than the retention period is removed.
	now = base.Add(48 * time.Hour)
	if err := s.Maintain(ctx, 72*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetRun(ctx, "team-a", "triage", "run-old"); err != nil {
		t.Errorf("run within retention was removed: %v", err)
	}
	if err := s.Record(ctx, []event.Step{model("later", "run-later", now.Add(2*24*time.Hour), 1)}); err != nil {
		t.Errorf("recording into a new partition: %v", err)
	}

	if err := s.Maintain(ctx, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"run-old", "run-new"} {
		if _, err := s.GetRun(ctx, "team-a", "triage", id); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s survived retention: %v", id, err)
		}
	}
	var partitions int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_inherits WHERE inhparent = 'kap_steps'::regclass
		AND inhrelid::regclass::text <= 'kap_steps_p20261219'`).Scan(&partitions); err != nil {
		t.Fatal(err)
	}
	if partitions != 0 {
		t.Errorf("%d expired partitions remain", partitions)
	}
}

func TestOpenIsIdempotent(t *testing.T) {
	s := testStore(t, func() time.Time { return base })
	if err := s.migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	var versions int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM kap_schema_migrations`).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if versions != len(files) {
		t.Errorf("migrations recorded = %d, want %d", versions, len(files))
	}
}

func TestRecordCountsRuntimeEventsApart(t *testing.T) {
	s := testStore(t, func() time.Time { return base.Add(time.Minute) })
	ctx := context.Background()
	runtime := func(id string, kind event.Kind, at time.Time) event.Step {
		return event.Step{ID: id, Time: at, Kind: kind, Namespace: "team-a", Agent: "builder", Mode: "Task", RunID: "pod-uid",
			Pod: "builder-x", Decision: event.Decision{Allowed: true}, Process: &event.Process{Binary: "/bin/sh"}}
	}
	call := model("s1", "pod-uid", base.Add(time.Second), 1000)
	call.Agent = "builder"
	steps := []event.Step{
		runtime("rt-1", event.KindProcessExec, base),
		call,
		runtime("rt-2", event.KindNetworkConnect, base.Add(2*time.Second)),
		runtime("rt-3", event.KindFileAccess, base.Add(3*time.Second)),
	}
	if err := s.Record(ctx, steps); err != nil {
		t.Fatal(err)
	}
	r, err := s.GetRun(ctx, "team-a", "builder", "pod-uid")
	if err != nil {
		t.Fatal(err)
	}
	if r.Steps != 1 || r.ModelCalls != 1 || r.RuntimeEvents != 3 || r.Denials != 0 {
		t.Errorf("run = %+v", r)
	}
	// The run starts with its pod's first process.
	if !r.StartedAt.Equal(base) || !r.LastStepAt.Equal(base.Add(3*time.Second)) {
		t.Errorf("times = %v %v", r.StartedAt, r.LastStepAt)
	}
	recorded, err := s.Steps(ctx, r, 0)
	if err != nil || len(recorded) != 4 || recorded[0].Process == nil || recorded[0].Process.Binary != "/bin/sh" {
		t.Errorf("steps = %+v, %v", recorded, err)
	}

	activity, err := s.RecentActivity(ctx, "team-a", "builder")
	if err != nil || len(activity) != 1 {
		t.Fatalf("activity = %+v, %v", activity, err)
	}
	if day := activity[0].Day; day.Steps != 1 || day.ModelCalls != 1 {
		t.Errorf("activity counts runtime events as steps: %+v", day)
	}
}

func TestRunsOfAgentCalls(t *testing.T) {
	s := testStore(t, func() time.Time { return base })
	ctx := context.Background()
	front := event.RunRef{Namespace: "team-a", Agent: "front", Run: "f1"}
	planner := event.RunRef{Namespace: "team-a", Agent: "planner", Run: "p1"}
	step := func(id string, ref event.RunRef, kind event.Kind, origin *event.Origin, at time.Duration) event.Step {
		return event.Step{ID: id, Time: base.Add(at), Kind: kind, Namespace: ref.Namespace, Agent: ref.Agent, RunID: ref.Run,
			Origin: origin, Decision: event.Decision{Allowed: true}}
	}
	toPlanner := &event.Origin{Parent: front, Root: front, Depth: 1}
	toResearcher := &event.Origin{Parent: planner, Root: front, Depth: 2}
	researcher := event.RunRef{Namespace: "team-b", Agent: "researcher", Run: "r1"}
	call := step("a", front, event.KindAgentCall, nil, 0)
	call.Peer = "team-a/planner"
	// The end of a run may be recorded in a later batch.
	for _, batch := range [][]event.Step{
		{call, step("b", planner, event.KindModelCall, toPlanner, time.Second), step("c", researcher, event.KindRunEnded, toResearcher, 2*time.Second)},
		{step("d", planner, event.KindRunEnded, toPlanner, 3*time.Second), step("e", event.RunRef{Namespace: "team-a", Agent: "front", Run: "f2"}, event.KindEgress, nil, 4*time.Second)},
	} {
		if err := s.Record(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	r, err := s.GetRun(ctx, "team-b", "researcher", "r1")
	if err != nil || r.Origin == nil || *r.Origin != *toResearcher {
		t.Fatalf("run = %+v, %v", r, err)
	}
	if r, err := s.GetRun(ctx, "team-a", "front", "f1"); err != nil || r.Origin != nil || r.AgentCalls != 1 || r.Steps != 1 {
		t.Errorf("root run = %+v, %v", r, err)
	}
	for _, tt := range []struct {
		q    RunQuery
		want string
	}{
		{RunQuery{Root: front}, "[r1 p1]"},
		{RunQuery{Root: front, Namespace: "team-a"}, "[p1]"},
		{RunQuery{Parent: planner}, "[r1]"},
		{RunQuery{Parent: event.RunRef{Namespace: "team-a", Agent: "front"}}, "[p1]"},
		{RunQuery{Root: event.RunRef{Namespace: "team-b", Agent: "front", Run: "f1"}}, "[]"},
	} {
		page, err := s.ListRuns(ctx, tt.q)
		if err != nil {
			t.Fatal(err)
		}
		if got := runIDs(page.Runs); got != tt.want {
			t.Errorf("runs of %+v = %q, want %q", tt.q, got, tt.want)
		}
	}
	activity, err := s.RecentActivity(ctx, "team-a", "front")
	if err != nil || len(activity) != 1 || activity[0].Day.AgentCalls != 1 || activity[0].Day.Steps != 2 {
		t.Errorf("activity = %+v, %v", activity, err)
	}
}

func TestRunsOfRevisions(t *testing.T) {
	s := testStore(t, func() time.Time { return base.Add(time.Minute) })
	ctx := context.Background()
	step := func(id, run, revision string, kind event.Kind, change func(*event.Step)) event.Step {
		st := event.Step{ID: id, Time: base, Kind: kind, Namespace: "team-a", Agent: "triage", RunID: run, Revision: revision,
			Decision: event.Decision{Allowed: true}, StatusCode: 200}
		if change != nil {
			change(&st)
		}
		return st
	}
	if err := s.Record(ctx, []event.Step{
		step("1", "run-1", "triage-1", event.KindModelCall, nil),
		step("2", "run-1", "triage-1", event.KindModelCall, func(st *event.Step) { st.StatusCode = 503 }),
		step("3", "run-1", "triage-1", event.KindToolCall, func(st *event.Step) { st.StatusCode, st.Error = 0, "connection refused" }),
		step("4", "run-1", "triage-1", event.KindToolCall, func(st *event.Step) { st.ToolResultErr = true }),
		// Rejected requests are denials, and rejections by the upstream are
		// answers.
		step("5", "run-1", "triage-1", event.KindToolCall, func(st *event.Step) { st.Decision.Allowed, st.StatusCode = false, 503 }),
		step("6", "run-1", "triage-1", event.KindModelCall, func(st *event.Step) { st.StatusCode = 429 }),
		step("7", "run-2", "triage-2", event.KindModelCall, nil),
		step("8", "run-3", "", event.KindModelCall, nil),
	}); err != nil {
		t.Fatal(err)
	}
	// Later steps of a run add to its counts and do not change its revision.
	if err := s.Record(ctx, []event.Step{
		step("9", "run-1", "", event.KindModelCall, func(st *event.Step) { st.StatusCode = 500 }),
	}); err != nil {
		t.Fatal(err)
	}
	page, err := s.ListRuns(ctx, RunQuery{Namespace: "team-a", Agent: "triage", Revision: "triage-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Runs) != 1 {
		t.Fatalf("got runs %s, want run-1", runIDs(page.Runs))
	}
	r := page.Runs[0]
	if r.ID != "run-1" || r.Revision != "triage-1" || r.Errors != 3 || r.ToolErrors != 1 || r.Denials != 1 {
		t.Errorf("got run %+v, want revision triage-1 with 3 errors, 1 tool error and 1 denial", r)
	}
	if page, err = s.ListRuns(ctx, RunQuery{Namespace: "team-a"}); err != nil || len(page.Runs) != 3 {
		t.Errorf("got %d runs without a revision filter, error %v; want 3", len(page.Runs), err)
	}
}

func TestRunsOfUsers(t *testing.T) {
	s := testStore(t, func() time.Time { return base })
	ctx := context.Background()
	alice := &event.User{Issuer: "https://login", Subject: "u-1", Name: "alice@example.com"}
	contractor := &event.User{Issuer: "https://partners", Subject: "u-1", Name: "alice@partner.example"}
	step := func(id, run string, kind event.Kind, user *event.User, at time.Duration) event.Step {
		return event.Step{ID: id, Time: base.Add(at), Kind: kind, Namespace: "team-a", Agent: "support", RunID: run,
			User: user, Decision: event.Decision{Allowed: true}}
	}
	for _, batch := range [][]event.Step{
		{step("a", "r1", event.KindToolCall, alice, 0), step("b", "r2", event.KindToolCall, contractor, time.Second), step("c", "r3", event.KindToolCall, nil, 2*time.Second)},
		// Runtime events do not carry the user.
		{step("d", "r1", event.KindRunEnded, alice, 3*time.Second), step("e", "r2", event.KindProcessExec, nil, 3*time.Second)},
	} {
		if err := s.Record(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	for run, want := range map[string]*event.User{"r1": alice, "r2": contractor, "r3": nil} {
		r, err := s.GetRun(ctx, "team-a", "support", run)
		if err != nil || (r.User == nil) != (want == nil) || (want != nil && *r.User != *want) {
			t.Errorf("run %s = %+v, %v", run, r, err)
		}
	}
	for _, tt := range []struct {
		q    UserQuery
		want string
	}{
		{UserQuery{}, "[r3 r2 r1]"},
		{UserQuery{Any: "u-1"}, "[r2 r1]"},
		{UserQuery{Any: "alice@example.com"}, "[r1]"},
		{UserQuery{Subject: "u-1", Issuer: "https://partners"}, "[r2]"},
		{UserQuery{Subject: "alice@example.com"}, "[]"},
	} {
		page, err := s.ListRuns(ctx, RunQuery{User: tt.q})
		if err != nil {
			t.Fatal(err)
		}
		if got := runIDs(page.Runs); got != tt.want {
			t.Errorf("runs of %+v = %q, want %q", tt.q, got, tt.want)
		}
	}

	req := approvalRequest("r1", `{"amount":1}`)
	req.User = alice
	a, _, err := s.RequestApproval(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if a, err = s.GetApproval(ctx, a.Namespace, a.ID); err != nil || a.User == nil || *a.User != *alice {
		t.Errorf("approval = %+v, %v", a, err)
	}
	if a, _, err = s.RequestApproval(ctx, approvalRequest("r3", `{"amount":1}`)); err != nil || a.User != nil {
		t.Errorf("approval of a run without a user = %+v, %v", a, err)
	}
}
