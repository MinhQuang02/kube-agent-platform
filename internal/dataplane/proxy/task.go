package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/task"
)

// HeaderTask carries the name of the AgentTask in the response of the task
// endpoint.
const HeaderTask = "X-Kap-Task"

// Tasks obtains the task that the pod executes.
type Tasks interface {
	// Task waits for the task of the pod. It returns the context's error if the
	// context ends first.
	Task(ctx context.Context) (*task.Assignment, error)
}

// serveTask responds with the input of the pod's task as soon as the pod has one.
// Pods of a warm pool start before their task exists. A client that cannot wait
// for any length of time limits it with the query parameter "wait", and receives
// 204 No Content if the pod has no task by then.
func (p *Proxy) serveTask(w http.ResponseWriter, r *http.Request) {
	s := p.cfg.Load()
	switch {
	case r.Method != http.MethodGet:
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	case s == nil:
		http.Error(w, "the sidecar has no configuration yet", http.StatusServiceUnavailable)
		return
	case s.Agent.Mode != kapv1alpha1.AgentModeTask:
		http.Error(w, "the agent does not execute tasks: its mode is "+string(s.Agent.Mode), http.StatusNotFound)
		return
	case p.tasks == nil:
		http.Error(w, "tasks are not available: the sidecar is not connected to the platform server", http.StatusNotFound)
		return
	}
	ctx := r.Context()
	if v := r.URL.Query().Get("wait"); v != "" {
		wait, err := time.ParseDuration(v)
		if err != nil || wait < 0 {
			http.Error(w, "invalid wait duration", http.StatusBadRequest)
			return
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, wait)
		defer cancel()
	}
	assigned := p.assigned.Load()
	if assigned == nil {
		t, err := p.tasks.Task(ctx)
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			w.WriteHeader(http.StatusNoContent)
			return
		case err != nil:
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if p.assigned.CompareAndSwap(nil, t) {
			p.tracker.RestartRoot()
		}
		assigned = p.assigned.Load()
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set(HeaderTask, assigned.Name)
	_, _ = io.WriteString(w, assigned.Input)
}
