package proxy

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/task"
)

// fakeTasks delivers a task when assigned is closed.
type fakeTasks struct {
	assigned chan struct{}
	calls    int
	err      error
}

func (f *fakeTasks) Task(ctx context.Context) (*task.Assignment, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-f.assigned:
		return &task.Assignment{Name: "ticket-7", Input: "classify ticket 7"}, nil
	}
}

func TestServeTask(t *testing.T) {
	b := testBundle("http://llm", "http://mcp")
	b.Agent.Spec.Mode = kapv1alpha1.AgentModeTask
	tasks := &fakeTasks{assigned: make(chan struct{})}
	p, rec := newTestProxy(t, b, func(o *Options) { o.Tasks = tasks })
	h := p.Handler()

	if w := serve(h, http.MethodGet, "/task?wait=10ms", "", nil); w.Code != http.StatusNoContent {
		t.Fatalf("without a task: %d %s", w.Code, w.Body)
	}
	for _, target := range []string{"/task?wait=soon", "/task?wait=-1s"} {
		if w := serve(h, http.MethodGet, target, "", nil); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", target, w.Code)
		}
	}
	if w := serve(h, http.MethodPost, "/task", "", nil); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodGet {
		t.Errorf("POST: %d", w.Code)
	}

	time.AfterFunc(20*time.Millisecond, func() { close(tasks.assigned) })
	calls := tasks.calls
	for range 2 {
		w := serve(h, http.MethodGet, "/task", "", nil)
		if w.Code != http.StatusOK || w.Body.String() != "classify ticket 7" || w.Header().Get(HeaderTask) != "ticket-7" {
			t.Errorf("task = %d %q %v", w.Code, w.Body, w.Header())
		}
	}
	if tasks.calls != calls+1 {
		t.Errorf("the task was fetched %d times", tasks.calls-calls)
	}
	if steps := rec.all(); len(steps) != 0 {
		t.Errorf("reading the task was recorded: %+v", steps)
	}
}

func TestServeTaskUnavailable(t *testing.T) {
	service := testBundle("http://llm", "http://mcp")
	p, _ := newTestProxy(t, service, func(o *Options) { o.Tasks = &fakeTasks{} })
	if w := serve(p.Handler(), http.MethodGet, "/task", "", nil); w.Code != http.StatusNotFound {
		t.Errorf("service agent: %d", w.Code)
	}
	b := testBundle("http://llm", "http://mcp")
	b.Agent.Spec.Mode = kapv1alpha1.AgentModeTask
	p, _ = newTestProxy(t, b)
	if w := serve(p.Handler(), http.MethodGet, "/task", "", nil); w.Code != http.StatusNotFound {
		t.Errorf("without a server: %d", w.Code)
	}
	p, _ = newTestProxy(t, b, func(o *Options) { o.Tasks = &fakeTasks{err: errors.New("boom")} })
	if w := serve(p.Handler(), http.MethodGet, "/task", "", nil); w.Code != http.StatusBadGateway {
		t.Errorf("failure: %d", w.Code)
	}
	if w := serve(New(Options{Tasks: &fakeTasks{}}).Handler(), http.MethodGet, "/task", "", nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("without a configuration: %d", w.Code)
	}
}
