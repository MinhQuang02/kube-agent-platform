package controller

import (
	"context"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	sandboxextv1beta1 "sigs.k8s.io/agent-sandbox/extensions/api/v1beta1"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// TestTasksStartWithTheCurrentAgent checks that a task which is created right after
// a change of its agent does not start with the earlier settings that the cache may
// still hold.
func TestTasksStartWithTheCurrentAgent(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, kapv1alpha1.AddToScheme, sandboxextv1beta1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	version := func(image string, generation, observed int64, pool *kapv1alpha1.WarmPoolSpec) *kapv1alpha1.Agent {
		a := &kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: "team-a", UID: "agent-uid", Generation: generation},
			Spec: kapv1alpha1.AgentSpec{
				Mode: kapv1alpha1.AgentModeTask,
				Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "agent", Image: image}}},
				}},
			},
			Status: kapv1alpha1.AgentStatus{ObservedGeneration: observed},
		}
		if pool != nil {
			a.Spec.Runtime = &kapv1alpha1.RuntimeSpec{WarmPool: pool}
			a.Status.WarmPool = &kapv1alpha1.WarmPoolStatus{Name: "worker-old", Size: pool.Size}
		}
		return a
	}
	sandboxes := &Sandboxes{}
	sandboxes.installed.Store(true)
	start := func(t *testing.T, cached, current *kapv1alpha1.Agent) (*kapv1alpha1.AgentTask, client.Client) {
		t.Helper()
		task := &kapv1alpha1.AgentTask{
			ObjectMeta: metav1.ObjectMeta{Name: "task", Namespace: "team-a", UID: "task-uid"},
			Spec:       kapv1alpha1.AgentTaskSpec{Agent: "worker"},
		}
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cached, task).Build()
		r := &AgentTaskReconciler{Client: c, Sandboxes: sandboxes,
			APIReader: fake.NewClientBuilder().WithScheme(scheme).WithObjects(current).Build()}
		if _, err := r.start(context.Background(), task); err != nil {
			t.Fatal(err)
		}
		return task, c
	}

	t.Run("in a warm pool", func(t *testing.T) {
		pool := &kapv1alpha1.WarmPoolSpec{Size: 1}
		task, c := start(t, version("worker:1", 1, 1, pool), version("worker:2", 2, 1, pool))
		if task.Status.SandboxClaimName != "" {
			t.Errorf("the task claimed a sandbox of the earlier settings: %+v", task.Status)
		}
		claims := &sandboxextv1beta1.SandboxClaimList{}
		if err := c.List(context.Background(), claims); err != nil || len(claims.Items) != 0 {
			t.Errorf("claims = %+v, %v", claims.Items, err)
		}
		ready := task.Status.Conditions[0]
		if ready.Status != metav1.ConditionFalse || ready.Reason != kapv1alpha1.ReasonWaitingForSandboxes {
			t.Errorf("condition = %+v", ready)
		}
	})

	t.Run("as a Job", func(t *testing.T) {
		_, c := start(t, version("worker:1", 1, 1, nil), version("worker:2", 2, 1, nil))
		job := &batchv1.Job{}
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: "task"}, job); err != nil {
			t.Fatal(err)
		}
		if image := job.Spec.Template.Spec.Containers[0].Image; image != "worker:2" {
			t.Errorf("image = %q, want that of the current agent", image)
		}
	})
}
