package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/task"
)

func newTasksHandler(t *testing.T, tasks ...client.Object) (*TasksHandler, client.Client) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objects()...).WithObjects(tasks...).
		WithStatusSubresource(&kapv1alpha1.AgentTask{}).WithIndex(&kapv1alpha1.AgentTask{}, indexTaskRun, taskRun).Build()
	return &TasksHandler{
		Auth: staticAuth{
			"agent":    {Namespace: "team-a", ServiceAccount: "kap-agent-triage", PodName: "triage-abc", PodUID: "uid-1"},
			"impostor": {Namespace: "team-a", ServiceAccount: "default", PodName: "impostor", PodUID: "uid-2"},
		},
		Pods: &PodVerifier{Reader: c}, Reader: c, Notifier: &Notifier{}, MaxWait: 5 * time.Second,
	}, c
}

func agentTask(name, agent, run string) *kapv1alpha1.AgentTask {
	return &kapv1alpha1.AgentTask{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team-a"},
		Spec:       kapv1alpha1.AgentTaskSpec{Agent: agent, Input: "input of " + name},
		Status:     kapv1alpha1.AgentTaskStatus{Phase: kapv1alpha1.AgentTaskPending, RunID: run},
	}
}

func getTask(h http.Handler, token, query string) (*httptest.ResponseRecorder, task.Assignment) {
	req := httptest.NewRequest(http.MethodGet, task.ServerPath+query, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var out task.Assignment
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}

func TestTasksHandler(t *testing.T) {
	h, c := newTasksHandler(t, agentTask("other-pod", "triage", "uid-9"), agentTask("waiting", "triage", ""),
		agentTask("impostors", "triage", "uid-2"))
	if w, _ := getTask(h, "agent", ""); w.Code != http.StatusNoContent {
		t.Fatalf("pod without a task: %d %s", w.Code, w.Body)
	}
	for token, want := range map[string]int{"nobody": http.StatusUnauthorized, "impostor": http.StatusForbidden} {
		if w, _ := getTask(h, token, ""); w.Code != want {
			t.Errorf("%s: %d, want %d", token, w.Code, want)
		}
	}
	if w, _ := getTask(h, "agent", "?wait=soon"); w.Code != http.StatusBadRequest {
		t.Errorf("invalid wait: %d", w.Code)
	}

	// The response arrives as soon as the controller assigns the pod to a task.
	time.AfterFunc(50*time.Millisecond, func() {
		assigned := &kapv1alpha1.AgentTask{}
		if err := c.Get(context.Background(), types.NamespacedName{Namespace: "team-a", Name: "waiting"}, assigned); err != nil {
			t.Error(err)
		}
		assigned.Status.RunID = "uid-1"
		if err := c.Status().Update(context.Background(), assigned); err != nil {
			t.Error(err)
		}
		h.Notifier.Notify(tasksTopic("team-a"))
	})
	start := time.Now()
	w, got := getTask(h, "agent", "?wait=5s")
	if w.Code != http.StatusOK || got != (task.Assignment{Name: "waiting", Input: "input of waiting"}) {
		t.Fatalf("task = %d %s", w.Code, w.Body)
	}
	if waited := time.Since(start); waited > 4*time.Second {
		t.Errorf("the handler responded after %s", waited)
	}
}

func TestTasksHandlerIgnoresTasksOfOtherAgents(t *testing.T) {
	finished := agentTask("finished", "triage", "uid-1")
	finished.Status.Phase = kapv1alpha1.AgentTaskFailed
	for _, other := range []*kapv1alpha1.AgentTask{agentTask("foreign", "research", "uid-1"), finished} {
		h, _ := newTasksHandler(t, other)
		if w, _ := getTask(h, "agent", ""); w.Code != http.StatusNoContent {
			t.Errorf("%s: %d %s", other.Name, w.Code, w.Body)
		}
	}
}

func TestTrimTask(t *testing.T) {
	running, done := agentTask("running", "triage", "uid-1"), agentTask("done", "triage", "uid-2")
	running.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "kubectl"}}
	done.Status.Phase = kapv1alpha1.AgentTaskSucceeded
	for _, o := range []*kapv1alpha1.AgentTask{running, done} {
		if _, err := TrimTask(o); err != nil {
			t.Fatal(err)
		}
	}
	if running.ManagedFields != nil || running.Spec.Input == "" || done.Spec.Input != "" {
		t.Errorf("running = %+v, done = %+v", running, done)
	}
	if out, err := TrimTask("tombstone"); err != nil || out != "tombstone" {
		t.Errorf("other objects: %v, %v", out, err)
	}
}

// TestTaskUsageOfSandboxes checks that usage is reported for tasks whose pods
// started before the task and carry no label.
func TestTaskUsageOfSandboxes(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "worker-abcde", Namespace: "team-a", UID: "sandbox-uid"}}
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(pod, agentTask("summarize", "worker", "sandbox-uid")).
		WithStatusSubresource(&kapv1alpha1.AgentTask{}).WithIndex(&kapv1alpha1.AgentTask{}, indexTaskRun, taskRun).Build()
	u := &TaskUsage{Pods: c, Tasks: c}
	err := u.Record(context.Background(), []event.Step{{Kind: event.KindRunEnded, Namespace: "team-a", Agent: "worker",
		Mode: kapv1alpha1.AgentModeTask, Pod: pod.Name, RunID: "sandbox-uid", RunUsage: &event.RunUsage{Steps: 2, Tokens: 40}}})
	if err != nil {
		t.Fatal(err)
	}
	got := &kapv1alpha1.AgentTask{}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "team-a", Name: "summarize"}, got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Usage == nil || got.Status.Usage.Steps != 2 || got.Status.Usage.Tokens != 40 {
		t.Errorf("usage = %+v", got.Status.Usage)
	}
}
