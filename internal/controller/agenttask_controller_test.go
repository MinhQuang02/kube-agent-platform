package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

func createTask(t *testing.T, ns, name, agent string) *kapv1alpha1.AgentTask {
	t.Helper()
	task := &kapv1alpha1.AgentTask{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       kapv1alpha1.AgentTaskSpec{Agent: agent, Input: "classify ticket 7"},
	}
	if err := k8sClient.Create(context.Background(), task); err != nil {
		t.Fatalf("creating task: %v", err)
	}
	return task
}

func waitForTaskPhase(t *testing.T, task *kapv1alpha1.AgentTask, phase kapv1alpha1.AgentTaskPhase, reason string) *kapv1alpha1.AgentTask {
	t.Helper()
	current := &kapv1alpha1.AgentTask{}
	eventually(t, fmt.Sprintf("task phase %s", phase), func() error {
		if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(task), current); err != nil {
			return err
		}
		_, gotReason := conditionStatus(current.Status.Conditions, kapv1alpha1.ConditionReady)
		if current.Status.Phase != phase || (reason != "" && gotReason != reason) {
			return fmt.Errorf("phase %q (%s)", current.Status.Phase, gotReason)
		}
		return nil
	})
	return current
}

// setJobStatus updates the status of a Job the way the Job controller would.
func setJobStatus(t *testing.T, ns, name string, mutate func(*batchv1.JobStatus)) {
	t.Helper()
	eventually(t, "job status update", func() error {
		job := &batchv1.Job{}
		if err := get(t, ns, name, job); err != nil {
			return err
		}
		mutate(&job.Status)
		return k8sClient.Status().Update(context.Background(), job)
	})
}

func jobCondition(condType batchv1.JobConditionType, reason string) batchv1.JobCondition {
	now := metav1.Now()
	return batchv1.JobCondition{
		Type: condType, Status: corev1.ConditionTrue, Reason: reason,
		LastProbeTime: now, LastTransitionTime: now,
	}
}

func TestAgentTaskLifecycle(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	createAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Name = "worker"
		a.Spec.Mode = kapv1alpha1.AgentModeTask
		a.Spec.Limits = &kapv1alpha1.RunLimits{MaxDuration: &metav1.Duration{Duration: time.Minute}}
	})

	task := createTask(t, ns, "ok", "worker")
	job := &batchv1.Job{}
	eventually(t, "job", func() error { return get(t, ns, "ok", job) })
	env := job.Spec.Template.Spec.Containers[0].Env
	if env[len(env)-1].Name != kapv1alpha1.EnvTaskInput || env[len(env)-1].Value != "classify ticket 7" {
		t.Errorf("task input env = %v", env)
	}
	if ptr.Deref(job.Spec.ActiveDeadlineSeconds, 0) != 60 {
		t.Errorf("activeDeadlineSeconds = %v", job.Spec.ActiveDeadlineSeconds)
	}
	waitForTaskPhase(t, task, kapv1alpha1.AgentTaskPending, kapv1alpha1.ReasonJobCreated)

	start := metav1.NewTime(time.Now().Add(-time.Second).Truncate(time.Second))
	setJobStatus(t, ns, "ok", func(s *batchv1.JobStatus) {
		s.StartTime = &start
		s.Active = 1
		s.Ready = ptr.To[int32](1)
	})
	waitForTaskPhase(t, task, kapv1alpha1.AgentTaskRunning, "")

	setJobStatus(t, ns, "ok", func(s *batchv1.JobStatus) {
		end := metav1.Now()
		s.Active = 0
		s.Ready = ptr.To[int32](0)
		s.Succeeded = 1
		s.CompletionTime = &end
		s.Conditions = []batchv1.JobCondition{
			jobCondition(batchv1.JobSuccessCriteriaMet, batchv1.JobReasonCompletionsReached),
			jobCondition(batchv1.JobComplete, batchv1.JobReasonCompletionsReached),
		}
	})
	done := waitForTaskPhase(t, task, kapv1alpha1.AgentTaskSucceeded, kapv1alpha1.ReasonJobSucceeded)
	if done.Status.CompletionTime == nil || done.Status.StartTime == nil {
		t.Errorf("task times not recorded: %+v", done.Status)
	}
}

func TestAgentTaskDeadlineIsTermination(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	createAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Name = "worker"
		a.Spec.Mode = kapv1alpha1.AgentModeTask
	})
	task := createTask(t, ns, "slow", "worker")
	eventually(t, "job", func() error { return get(t, ns, "slow", &batchv1.Job{}) })

	start := metav1.NewTime(time.Now().Add(-time.Minute).Truncate(time.Second))
	setJobStatus(t, ns, "slow", func(s *batchv1.JobStatus) {
		s.StartTime = &start
		s.Failed = 1
		s.Conditions = []batchv1.JobCondition{
			jobCondition(batchv1.JobFailureTarget, batchv1.JobReasonDeadlineExceeded),
			jobCondition(batchv1.JobFailed, batchv1.JobReasonDeadlineExceeded),
		}
	})
	done := waitForTaskPhase(t, task, kapv1alpha1.AgentTaskTerminated, kapv1alpha1.ReasonRunTerminated)
	if done.Status.Message != "maximum run duration exceeded" {
		t.Errorf("message = %q", done.Status.Message)
	}
}

func TestAgentTaskTerminateAnnotation(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	createAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Name = "worker"
		a.Spec.Mode = kapv1alpha1.AgentModeTask
	})
	task := createTask(t, ns, "kill-me", "worker")
	eventually(t, "job", func() error { return get(t, ns, "kill-me", &batchv1.Job{}) })

	eventually(t, "annotate task", func() error {
		current := &kapv1alpha1.AgentTask{}
		if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(task), current); err != nil {
			return err
		}
		if current.Annotations == nil {
			current.Annotations = map[string]string{}
		}
		current.Annotations[AnnotationTerminate] = "runaway tool loop"
		return k8sClient.Update(context.Background(), current)
	})
	done := waitForTaskPhase(t, task, kapv1alpha1.AgentTaskTerminated, kapv1alpha1.ReasonRunTerminated)
	if done.Status.Message != "runaway tool loop" {
		t.Errorf("message = %q", done.Status.Message)
	}
	waitForAbsent(t, ns, "kill-me", &batchv1.Job{})
}

func TestAgentTaskWaitsForValidAgent(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	task := createTask(t, ns, "early", "later")
	waitForTaskPhase(t, task, kapv1alpha1.AgentTaskPending, kapv1alpha1.ReasonAgentNotFound)

	agent := createAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Name = "later"
		a.Spec.Mode = kapv1alpha1.AgentModeTask
		a.Spec.Suspend = true
	})
	waitForTaskPhase(t, task, kapv1alpha1.AgentTaskPending, kapv1alpha1.ReasonAgentSuspended)
	if err := get(t, ns, "early", &batchv1.Job{}); !apierrors.IsNotFound(err) {
		t.Fatalf("job created for suspended agent: %v", err)
	}

	updateAgent(t, agent, func(a *kapv1alpha1.Agent) { a.Spec.Suspend = false })
	eventually(t, "job after resume", func() error { return get(t, ns, "early", &batchv1.Job{}) })
}

func TestAgentTaskSpecIsImmutable(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	task := createTask(t, ns, "immutable", "worker")
	// The controller updates the task's status concurrently, so retry on
	// conflicts until the API server evaluates the immutability rule.
	eventually(t, "immutability rejection", func() error {
		current := &kapv1alpha1.AgentTask{}
		if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(task), current); err != nil {
			return err
		}
		current.Spec.Input = "changed"
		err := k8sClient.Update(context.Background(), current)
		if apierrors.IsInvalid(err) {
			return nil
		}
		return fmt.Errorf("update not rejected as invalid: %w", err)
	})
}
