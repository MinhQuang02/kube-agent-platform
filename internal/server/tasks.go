package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/task"
)

// +kubebuilder:rbac:groups=kap.dev,resources=agenttasks,verbs=get;list;watch

// indexTaskRun indexes AgentTasks by the run that executes them.
const indexTaskRun = ".status.runID"

func taskRun(o client.Object) []string {
	if id := o.(*kapv1alpha1.AgentTask).Status.RunID; id != "" {
		return []string{id}
	}
	return nil
}

// taskOfPod returns the AgentTask that a pod executes, or nil. The controller
// assigns pods to tasks by recording the pod's UID as the run of the task; nothing
// that can be set on the pod itself determines its task.
func taskOfPod(ctx context.Context, r client.Reader, namespace, podUID string) (*kapv1alpha1.AgentTask, error) {
	tasks := &kapv1alpha1.AgentTaskList{}
	if err := r.List(ctx, tasks, client.InNamespace(namespace), client.MatchingFields{indexTaskRun: podUID}); err != nil {
		return nil, err
	}
	if len(tasks.Items) == 0 {
		return nil, nil
	}
	return &tasks.Items[0], nil
}

// TrimTask removes what the server does not need from the AgentTasks in its cache:
// the input of finished tasks and the record of field managers.
func TrimTask(obj any) (any, error) {
	if t, ok := obj.(*kapv1alpha1.AgentTask); ok {
		t.ManagedFields = nil
		if t.IsFinished() {
			t.Spec.Input = ""
		}
	}
	return obj, nil
}

// TasksHandler tells the sidecars of Task agents which task their pod executes.
//
// A sidecar sends GET task.ServerPath with its projected service account token.
// The handler responds as soon as the pod has a task, waiting up to the requested
// duration, and with 204 No Content if it has none by then.
type TasksHandler struct {
	Auth Authenticator
	Pods *PodVerifier
	// Reader reads AgentTasks from a cache that indexes them with indexTaskRun.
	Reader client.Reader
	// Notifier signals changes of AgentTasks.
	Notifier *Notifier
	MaxWait  time.Duration
	Logger   *slog.Logger
}

func (h *TasksHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	log := h.Logger
	if log == nil {
		log = slog.Default()
	}
	ctx := r.Context()
	caller, agent, ok := identify(w, r, h.Auth, h.Pods, log)
	if !ok {
		return
	}
	var wait time.Duration
	if v := r.URL.Query().Get("wait"); v != "" {
		var err error
		if wait, err = time.ParseDuration(v); err != nil || wait < 0 {
			http.Error(w, "invalid wait duration", http.StatusBadRequest)
			return
		}
	}
	timer := time.NewTimer(min(wait, h.MaxWait))
	defer timer.Stop()
	respond := func() bool {
		changed, stop := h.Notifier.Watch(tasksTopic(caller.Namespace))
		defer stop()
		assigned, err := taskOfPod(ctx, h.Reader, caller.Namespace, caller.PodUID)
		switch {
		case err != nil:
			log.Error("reading the task of a pod failed", "namespace", caller.Namespace, "pod", caller.PodName, "error", err)
			http.Error(w, "the task could not be read", http.StatusInternalServerError)
			return true
		case assigned != nil && assigned.Spec.Agent == agent && !assigned.IsFinished():
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(task.Assignment{Name: assigned.Name, Input: assigned.Spec.Input})
			return true
		}
		select {
		case <-changed:
			return false
		case <-timer.C:
			w.WriteHeader(http.StatusNoContent)
		case <-ctx.Done():
		}
		return true
	}
	for !respond() {
	}
}
