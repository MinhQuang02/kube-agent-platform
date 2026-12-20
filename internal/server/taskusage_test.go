package server

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

func TestTaskUsageReportsTheRunOfTheTask(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "summarize-x7k2p", Namespace: "team-a", UID: "pod-uid",
		Labels: map[string]string{kapv1alpha1.LabelAgentTask: "summarize"},
	}}
	task := &kapv1alpha1.AgentTask{
		ObjectMeta: metav1.ObjectMeta{Name: "summarize", Namespace: "team-a"},
		Spec:       kapv1alpha1.AgentTaskSpec{Agent: "summarizer"},
		Status:     kapv1alpha1.AgentTaskStatus{Phase: kapv1alpha1.AgentTaskSucceeded, RunID: "pod-uid"},
	}
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(pod, task).
		WithStatusSubresource(&kapv1alpha1.AgentTask{}).Build()
	u := &TaskUsage{Pods: c, Tasks: c}

	ended := func(run string, mode kapv1alpha1.AgentMode) event.Step {
		return event.Step{
			Kind: event.KindRunEnded, Namespace: "team-a", Agent: "summarizer", Mode: mode, Pod: pod.Name, RunID: run,
			RunUsage: &event.RunUsage{Steps: 16, Tokens: 2704, CostMicros: 3216},
		}
	}
	steps := []event.Step{
		{Kind: event.KindModelCall, Namespace: "team-a", Pod: pod.Name, RunID: "pod-uid", Mode: kapv1alpha1.AgentModeTask},
		// A run that the agent named itself is not the task's.
		ended("conversation-1", kapv1alpha1.AgentModeTask),
		ended("pod-uid", kapv1alpha1.AgentModeTask),
	}
	if err := u.Record(context.Background(), steps); err != nil {
		t.Fatal(err)
	}
	got := &kapv1alpha1.AgentTask{}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "team-a", Name: "summarize"}, got); err != nil {
		t.Fatal(err)
	}
	want := kapv1alpha1.RunUsage{Steps: 16, Tokens: 2704, Cost: "0.003216"}
	if got.Status.Usage == nil || *got.Status.Usage != want {
		t.Errorf("usage = %+v, want %+v", got.Status.Usage, want)
	}
	if got.Status.Phase != kapv1alpha1.AgentTaskSucceeded || got.Status.RunID != "pod-uid" {
		t.Errorf("other status fields changed: %+v", got.Status)
	}
}

func TestTaskUsageIgnoresOtherRuns(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithStatusSubresource(&kapv1alpha1.AgentTask{}).Build()
	u := &TaskUsage{Pods: c, APIReader: c, Tasks: c}
	steps := []event.Step{
		// A service agent's run, and the run of a pod that no longer exists.
		{Kind: event.KindRunEnded, Namespace: "team-a", Mode: kapv1alpha1.AgentModeService, Pod: "svc", RunID: "r1",
			RunUsage: &event.RunUsage{Steps: 1}},
		{Kind: event.KindRunEnded, Namespace: "team-a", Mode: kapv1alpha1.AgentModeTask, Pod: "gone", RunID: "r2",
			RunUsage: &event.RunUsage{Steps: 1}},
	}
	if err := u.Record(context.Background(), steps); err != nil {
		t.Fatal(err)
	}
}
