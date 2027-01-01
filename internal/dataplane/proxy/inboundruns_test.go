package proxy

import (
	"context"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/oidc"
)

func originFrom(run string, depth int) *event.Origin {
	parent := event.RunRef{Namespace: "team-a", Agent: "caller", Run: run}
	return &event.Origin{Parent: parent, Root: parent, Depth: depth}
}

// begin starts or joins a run, and reports whether the run accepted the request.
func begin(f *inboundRuns, run string, origin *event.Origin, user *oidc.Token, minted bool) bool {
	_, err := f.begin(context.Background(), inboundRequest{run: run, minted: minted, origin: origin, user: user})
	return err == nil
}

func TestActiveRunAttributesConcurrentCalls(t *testing.T) {
	var f inboundRuns
	now := time.Now()
	if f.single() != "" {
		t.Error("no request returned a run")
	}
	begin(&f, "a", nil, nil, true)
	begin(&f, "a", nil, nil, true)
	if f.single() != "a" {
		t.Error("single run not returned")
	}
	begin(&f, "b", nil, nil, false)
	if f.single() != "" {
		t.Error("ambiguous runs returned a run")
	}
	if f.done("b", false, now) {
		t.Error("a run named by the client ended")
	}
	if f.done("a", false, now) || f.single() != "a" {
		t.Error("remaining request of run a not attributed")
	}
	if !f.done("a", false, now) || f.single() != "" {
		t.Error("finished run still active")
	}
}

func TestRunsFollowTasks(t *testing.T) {
	var f inboundRuns
	now := time.Now()
	begin(&f, "a", nil, nil, true)
	if ended := f.openTask("a", "t1", true, now); ended != "" {
		t.Errorf("run %q ended", ended)
	}
	if f.done("a", false, now) || f.single() != "a" {
		t.Error("the run ended before its task")
	}
	// A task that waits for the client keeps its run, but the agent does not
	// work on it.
	if run := f.updateTask("t1", false); run != "a" || f.single() != "" {
		t.Errorf("run of the task = %q, single = %q", run, f.single())
	}
	if run, ok := f.taskRun("t1", nil); !ok || run != "a" {
		t.Errorf("taskRun() = %q, %v", run, ok)
	}
	// An agent that continues the task gets a run of its own.
	if _, ok := f.taskRun("t1", originFrom("r1", 1)); ok {
		t.Error("a call of an agent joined the run of a user")
	}
	begin(&f, "b", originFrom("r1", 1), nil, true)
	if ended := f.openTask("b", "t1", true, now); ended != "a" {
		t.Errorf("ended run = %q, want a", ended)
	}
	if run, ok := f.taskRun("t1", originFrom("r1", 1)); !ok || run != "b" {
		t.Errorf("taskRun() of the same call = %q, %v", run, ok)
	}
	for _, other := range []*event.Origin{nil, originFrom("r2", 1), originFrom("r1", 2)} {
		if _, ok := f.taskRun("t1", other); ok {
			t.Errorf("a request with origin %+v joined the run", other)
		}
	}
	if ended := f.closeTask("t1", now); ended != "" {
		t.Errorf("run %q ended during a request", ended)
	}
	if !f.done("b", false, now) {
		t.Error("run b did not end")
	}
	if f.closeTask("t1", now) != "" || f.updateTask("t1", true) != "" || f.openTask("gone", "t2", true, now) != "" || len(f.tasks) != 0 {
		t.Error("unknown tasks or runs are tracked")
	}
}

func TestOriginsOutliveRuns(t *testing.T) {
	var f inboundRuns
	now := time.Now()
	begin(&f, "a", originFrom("r1", 2), nil, true)
	begin(&f, "b", originFrom("r2", 5), nil, true)
	begin(&f, "user", nil, nil, true)
	if o := f.deepest(); o == nil || o.Depth != 5 {
		t.Errorf("deepest() = %+v", o)
	}
	f.done("b", false, now)
	if o := f.deepest(); o == nil || o.Depth != 2 {
		t.Errorf("deepest() after the end of a run = %+v", o)
	}
	if o, known := f.origin("b"); !known || o.Depth != 5 {
		t.Errorf("origin of an ended run = %+v, %v", o, known)
	}
	if o, known := f.origin("user"); !known || o != nil {
		t.Errorf("origin of a user's run = %+v, %v", o, known)
	}
	if _, known := f.origin("other"); known {
		t.Error("an unknown run is known")
	}
	// A client cannot shed the origin of a run by naming it.
	begin(&f, "b", nil, nil, false)
	if o, _ := f.origin("b"); o == nil || o.Depth != 5 {
		t.Errorf("origin of a continued run = %+v", o)
	}
	f.done("b", false, now)
	f.openTask("a", "t1", true, now)
	f.done("a", false, now)
	f.expire([]string{"a", "unknown"}, now, now.Add(-time.Minute))
	if len(f.runs) != 1 || len(f.tasks) != 0 || len(f.ended) != 2 {
		t.Errorf("after the expiry: %d runs, %d tasks, %d ended", len(f.runs), len(f.tasks), len(f.ended))
	}
	f.expire(nil, now, now.Add(time.Minute))
	if len(f.ended) != 0 {
		t.Error("ended runs are kept")
	}
}
