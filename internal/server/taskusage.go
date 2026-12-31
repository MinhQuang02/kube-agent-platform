package server

import (
	"context"
	"encoding/json"
	"log/slog"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
)

// +kubebuilder:rbac:groups=kap.dev,resources=agenttasks/status,verbs=patch

// TaskUsage reports the usage of a task's run in the status of its AgentTask
// when the sidecar of the task's pod reports the end of the run.
type TaskUsage struct {
	// Pods reads the pods of tasks and the AgentTasks. The pod of a Job carries the
	// name of its AgentTask in a label, and the AgentTask of a sandbox names its
	// pod. APIReader reads pods that the cache does not hold yet.
	Pods      client.Reader
	APIReader client.Reader
	// Tasks patches the status of AgentTasks.
	Tasks  client.StatusClient
	Logger *slog.Logger
}

// Record implements Recorder. Failures are logged rather than returned, so that
// the sidecar does not send the batch again for the other recorders.
func (u *TaskUsage) Record(ctx context.Context, steps []event.Step) error {
	for i := range steps {
		s := &steps[i]
		if s.Kind != event.KindRunEnded || s.RunUsage == nil || s.Mode != kapv1alpha1.AgentModeTask || s.Pod == "" {
			continue
		}
		if err := u.report(ctx, s); err != nil {
			u.log().Error("reporting the usage of a task failed", "namespace", s.Namespace, "pod", s.Pod, "run", s.RunID, "error", err)
		}
	}
	return nil
}

func (u *TaskUsage) report(ctx context.Context, s *event.Step) error {
	key := types.NamespacedName{Namespace: s.Namespace, Name: s.Pod}
	pod := &corev1.Pod{}
	err := u.Pods.Get(ctx, key, pod)
	if apierrors.IsNotFound(err) && u.APIReader != nil {
		err = u.APIReader.Get(ctx, key, pod)
	}
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	// The run of a task's pod is identified by the pod's UID; other runs of
	// the pod, named by the agent, are not the task's.
	if s.RunID != string(pod.UID) {
		return nil
	}
	name := pod.Labels[kapv1alpha1.LabelAgentTask]
	if name == "" {
		executed, err := taskOfPod(ctx, u.Pods, s.Namespace, string(pod.UID))
		if err != nil || executed == nil {
			return err
		}
		name = executed.Name
	}
	usage := kapv1alpha1.RunUsage{
		Steps:  int32(min(s.RunUsage.Steps, int64(^uint32(0)>>1))),
		Tokens: s.RunUsage.Tokens,
		Cost:   kapv1alpha1.Money(money.Micros(s.RunUsage.CostMicros).String()),
	}
	patch, err := json.Marshal(map[string]any{"status": map[string]any{"usage": usage}})
	if err != nil {
		return err
	}
	task := &kapv1alpha1.AgentTask{}
	task.Namespace, task.Name = s.Namespace, name
	err = u.Tasks.Status().Patch(ctx, task, client.RawPatch(types.MergePatchType, patch), client.FieldOwner(FieldManager))
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (u *TaskUsage) log() *slog.Logger {
	if u.Logger != nil {
		return u.Logger
	}
	return slog.Default()
}
