package controller

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	sandboxextv1beta1 "sigs.k8s.io/agent-sandbox/extensions/api/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// fakeInjector marks the templates that it receives.
type fakeInjector struct{}

func (fakeInjector) InjectTemplate(_ context.Context, agent *kapv1alpha1.Agent, tpl *corev1.PodTemplateSpec) error {
	env := corev1.EnvVar{Name: "INJECTED", Value: fmt.Sprintf("%s with %d tools", agent.Name, len(agent.Spec.Tools))}
	tpl.Spec.Containers[0].Env = append(tpl.Spec.Containers[0].Env, env)
	return nil
}

func createPooledAgent(t *testing.T, ns string, mutate func(*kapv1alpha1.Agent)) *kapv1alpha1.Agent {
	t.Helper()
	return createAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Name = "worker"
		a.Spec.Mode = kapv1alpha1.AgentModeTask
		a.Spec.Runtime = &kapv1alpha1.RuntimeSpec{RuntimeClassName: ptr.To("gvisor"), WarmPool: &kapv1alpha1.WarmPoolSpec{Size: 2}}
		if mutate != nil {
			mutate(a)
		}
	})
}

// poolOf waits until the agent reports a warm pool other than the one named not,
// and returns it.
func poolOf(t *testing.T, agent *kapv1alpha1.Agent, not string) *sandboxextv1beta1.SandboxWarmPool {
	t.Helper()
	pool := &sandboxextv1beta1.SandboxWarmPool{}
	eventually(t, "warm pool", func() error {
		current := &kapv1alpha1.Agent{}
		if err := get(t, agent.Namespace, agent.Name, current); err != nil {
			return err
		}
		if st := current.Status.WarmPool; st == nil || st.Name == not || current.Status.ObservedGeneration != current.Generation {
			return fmt.Errorf("status = %+v", current.Status)
		}
		return get(t, agent.Namespace, current.Status.WarmPool.Name, pool)
	})
	return pool
}

// bindClaim assigns a sandbox to the claim of a task the way agent-sandbox does, and
// returns the pod of the sandbox.
func bindClaim(t *testing.T, ns, name, sandbox string, labels map[string]string) *corev1.Pod {
	t.Helper()
	pod := createSandboxPod(t, ns, sandbox, labels)
	// The sandbox was ready before the task was created.
	setClaim(t, ns, name, sandbox, metav1.Condition{Type: "Ready", Status: metav1.ConditionTrue, Reason: "DependenciesReady",
		LastTransitionTime: metav1.NewTime(time.Now().Add(-time.Hour))})
	return pod
}

func createSandboxPod(t *testing.T, ns, sandbox string, labels map[string]string) *corev1.Pod {
	t.Helper()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: sandbox, Namespace: ns, Labels: labels, OwnerReferences: []metav1.OwnerReference{{
			APIVersion: "agents.x-k8s.io/v1beta1", Kind: "Sandbox", Name: sandbox, UID: types.UID(sandbox), Controller: ptr.To(true),
		}}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "agent", Image: "agent:1"}}},
	}
	if err := k8sClient.Create(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	return pod
}

func setClaim(t *testing.T, ns, name, sandbox string, conds ...metav1.Condition) {
	t.Helper()
	eventually(t, "claim status update", func() error { return updateClaim(t, ns, name, sandbox, conds...) })
}

func updateClaim(t *testing.T, ns, name, sandbox string, conds ...metav1.Condition) error {
	t.Helper()
	claim := &sandboxextv1beta1.SandboxClaim{}
	if err := get(t, ns, name, claim); err != nil {
		return err
	}
	claim.Status.SandboxStatus.Name = sandbox
	for _, c := range conds {
		meta.SetStatusCondition(&claim.Status.Conditions, c)
	}
	return k8sClient.Status().Update(context.Background(), claim)
}

func TestWarmPoolFollowsTheAgent(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createPooledAgent(t, ns, nil)
	pool := poolOf(t, agent, "")
	if ptr.Deref(pool.Spec.Replicas, 0) != 2 || pool.Spec.TemplateRef.Name != pool.Name || !metav1.IsControlledBy(pool, agent) {
		t.Errorf("pool = %+v", pool)
	}
	tpl := &sandboxextv1beta1.SandboxTemplate{}
	if err := get(t, ns, pool.Name, tpl); err != nil {
		t.Fatal(err)
	}
	pod := tpl.Spec.PodTemplate
	if pod.ObjectMeta.Labels[kapv1alpha1.LabelAgent] != "worker" || pod.Spec.ServiceAccountName != "kap-agent-worker" ||
		pod.Spec.RestartPolicy != corev1.RestartPolicyNever || ptr.Deref(pod.Spec.RuntimeClassName, "") != "gvisor" {
		t.Errorf("pod template = %+v", pod)
	}
	if env := pod.Spec.Containers[0].Env; len(env) == 0 || env[len(env)-1].Value != "worker with 0 tools" {
		t.Errorf("the template lacks the data plane: %+v", env)
	}
	if tpl.Spec.NetworkPolicyManagement != sandboxextv1beta1.NetworkPolicyManagementUnmanaged || ptr.Deref(tpl.Spec.Service, true) {
		t.Errorf("template = %+v", tpl.Spec)
	}
	waitForAgentCondition(t, agent, kapv1alpha1.ConditionWarmPoolReady, metav1.ConditionFalse, kapv1alpha1.ReasonWaitingForSandboxes)

	pool.Status.Replicas, pool.Status.ReadyReplicas = 2, 2
	if err := k8sClient.Status().Update(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	current := waitForAgentCondition(t, agent, kapv1alpha1.ConditionWarmPoolReady, metav1.ConditionTrue, kapv1alpha1.ReasonSandboxesReady)
	if want := (kapv1alpha1.WarmPoolStatus{Name: pool.Name, Size: 2, Ready: 2}); *current.Status.WarmPool != want {
		t.Errorf("status = %+v, want %+v", current.Status.WarmPool, want)
	}

	// The size changes the pool, and what the pods are replaces it.
	updateAgent(t, agent, func(a *kapv1alpha1.Agent) { a.Spec.Runtime.WarmPool.Size = 3 })
	eventually(t, "resized pool", func() error {
		if err := get(t, ns, pool.Name, pool); err != nil {
			return err
		}
		if n := ptr.Deref(pool.Spec.Replicas, 0); n != 3 {
			return fmt.Errorf("%d replicas", n)
		}
		return nil
	})
	updateAgent(t, agent, func(a *kapv1alpha1.Agent) { a.Spec.Tools = []kapv1alpha1.ToolAccess{{Server: "github"}} })
	replaced := poolOf(t, agent, pool.Name)
	waitForAbsent(t, ns, pool.Name, &sandboxextv1beta1.SandboxWarmPool{})
	waitForAbsent(t, ns, pool.Name, &sandboxextv1beta1.SandboxTemplate{})

	updateAgent(t, agent, func(a *kapv1alpha1.Agent) { a.Spec.Suspend = true })
	eventually(t, "empty pool of the suspended agent", func() error {
		if err := get(t, ns, replaced.Name, replaced); err != nil {
			return err
		}
		if n := ptr.Deref(replaced.Spec.Replicas, -1); n != 0 {
			return fmt.Errorf("%d replicas", n)
		}
		return nil
	})

	updateAgent(t, agent, func(a *kapv1alpha1.Agent) { a.Spec.Runtime.WarmPool = nil })
	waitForAbsent(t, ns, replaced.Name, &sandboxextv1beta1.SandboxWarmPool{})
	waitForAbsent(t, ns, replaced.Name, &sandboxextv1beta1.SandboxTemplate{})
	eventually(t, "status without a pool", func() error {
		if err := get(t, ns, agent.Name, current); err != nil {
			return err
		}
		if status, _ := conditionStatus(current.Status.Conditions, kapv1alpha1.ConditionWarmPoolReady); current.Status.WarmPool != nil || status != "" {
			return fmt.Errorf("status = %+v", current.Status)
		}
		return nil
	})
}

func TestTaskRunsInASandbox(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createPooledAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Spec.Limits = &kapv1alpha1.RunLimits{MaxDuration: &metav1.Duration{Duration: time.Minute}}
	})
	pool := poolOf(t, agent, "")
	labels := map[string]string{kapv1alpha1.LabelAgent: "worker"}

	task := createTask(t, ns, "ok", "worker")
	claim := &sandboxextv1beta1.SandboxClaim{}
	eventually(t, "claim", func() error { return get(t, ns, "ok", claim) })
	if claim.Spec.WarmPoolRef.Name != pool.Name || len(claim.Spec.Env) != 0 || !metav1.IsControlledBy(claim, task) {
		t.Errorf("claim = %+v", claim)
	}
	if l := claim.Spec.Lifecycle; l == nil || l.ShutdownTime == nil || l.ShutdownPolicy != sandboxextv1beta1.ShutdownPolicyRetain ||
		time.Until(l.ShutdownTime.Time) > time.Minute || time.Until(l.ShutdownTime.Time) < 30*time.Second {
		t.Errorf("lifecycle = %+v", l)
	}
	waitForTaskPhase(t, task, kapv1alpha1.AgentTaskPending, kapv1alpha1.ReasonSandboxClaimed)

	pod := bindClaim(t, ns, "ok", "worker-abcde", labels)
	running := waitForTaskPhase(t, task, kapv1alpha1.AgentTaskRunning, kapv1alpha1.ReasonSandboxClaimed)
	if st := running.Status; st.RunID != string(pod.UID) || st.PodName != pod.Name || st.SandboxClaimName != "ok" || st.JobName != "" || st.StartTime == nil || st.StartTime.Before(&task.CreationTimestamp) {
		t.Errorf("status = %+v", st)
	}
	if err := get(t, ns, "ok", &batchv1.Job{}); !apierrors.IsNotFound(err) {
		t.Errorf("a Job was created for a task in a sandbox: %v", err)
	}

	setClaim(t, ns, "ok", pod.Name, metav1.Condition{Type: "Finished", Status: metav1.ConditionTrue, Reason: "PodSucceeded"},
		metav1.Condition{Type: "Ready", Status: metav1.ConditionFalse, Reason: "PodSucceeded"})
	done := waitForTaskPhase(t, task, kapv1alpha1.AgentTaskSucceeded, kapv1alpha1.ReasonSandboxSucceeded)
	if done.Status.CompletionTime == nil {
		t.Errorf("status = %+v", done.Status)
	}

	failing := createTask(t, ns, "fails", "worker")
	pod = bindClaim(t, ns, "fails", "worker-fghij", labels)
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "agent", State: corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{ExitCode: 3, Reason: "Error"}}}}
	if err := k8sClient.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	waitForTaskPhase(t, failing, kapv1alpha1.AgentTaskRunning, "")
	setClaim(t, ns, "fails", pod.Name, metav1.Condition{Type: "Finished", Status: metav1.ConditionTrue, Reason: "PodFailed", Message: "Pod failed"})
	if done := waitForTaskPhase(t, failing, kapv1alpha1.AgentTaskFailed, kapv1alpha1.ReasonSandboxFailed); !strings.Contains(done.Status.Message, "exited with code 3") &&
		done.Status.Message != "Pod failed" {
		t.Errorf("message = %q", done.Status.Message)
	}

	unserved := createTask(t, ns, "unserved", "worker")
	setClaim(t, ns, "unserved", "", metav1.Condition{Type: "Ready", Status: metav1.ConditionFalse, Reason: sandboxextv1beta1.ClaimExpiredReason})
	if done := waitForTaskPhase(t, unserved, kapv1alpha1.AgentTaskTerminated, kapv1alpha1.ReasonRunTerminated); !strings.HasPrefix(done.Status.Message, "no sandbox became available") {
		t.Errorf("message = %q", done.Status.Message)
	}

	expiring := createTask(t, ns, "expires", "worker")
	pod = bindClaim(t, ns, "expires", "worker-klmno", labels)
	waitForTaskPhase(t, expiring, kapv1alpha1.AgentTaskRunning, "")
	setClaim(t, ns, "expires", pod.Name, metav1.Condition{Type: "Ready", Status: metav1.ConditionFalse, Reason: sandboxextv1beta1.ClaimExpiredReason})
	if done := waitForTaskPhase(t, expiring, kapv1alpha1.AgentTaskTerminated, kapv1alpha1.ReasonRunTerminated); done.Status.Message != "maximum run duration exceeded" {
		t.Errorf("message = %q", done.Status.Message)
	}
}

// TestSandboxedTaskRunsOnce checks that a task that lost its pod or its sandbox is
// not executed again.
func TestSandboxedTaskRunsOnce(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createPooledAgent(t, ns, nil)
	poolOf(t, agent, "")
	labels := map[string]string{kapv1alpha1.LabelAgent: "worker"}

	lost := createTask(t, ns, "lost-pod", "worker")
	pod := bindClaim(t, ns, "lost-pod", "worker-lost1", labels)
	waitForTaskPhase(t, lost, kapv1alpha1.AgentTaskRunning, "")
	if err := k8sClient.Delete(context.Background(), pod, client.GracePeriodSeconds(0)); err != nil {
		t.Fatal(err)
	}
	waitForAbsent(t, ns, pod.Name, &corev1.Pod{})
	// The sandbox replaces its pod. The controller deletes the claim as soon as it
	// notices that the first pod is gone, which may be before the replacement.
	createSandboxPod(t, ns, pod.Name, labels)
	eventually(t, "claim status update", func() error {
		return client.IgnoreNotFound(updateClaim(t, ns, "lost-pod", pod.Name,
			metav1.Condition{Type: "Ready", Status: metav1.ConditionFalse, Reason: "DependenciesNotReady"}))
	})
	done := waitForTaskPhase(t, lost, kapv1alpha1.AgentTaskFailed, kapv1alpha1.ReasonSandboxFailed)
	if done.Status.RunID != string(pod.UID) || done.Status.Message != "the pod of the task was deleted" {
		t.Errorf("status = %+v", done.Status)
	}
	waitForAbsent(t, ns, "lost-pod", &sandboxextv1beta1.SandboxClaim{})

	released := createTask(t, ns, "lost-claim", "worker")
	bindClaim(t, ns, "lost-claim", "worker-lost2", labels)
	waitForTaskPhase(t, released, kapv1alpha1.AgentTaskRunning, "")
	if err := k8sClient.Delete(context.Background(), &sandboxextv1beta1.SandboxClaim{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "lost-claim"}}); err != nil {
		t.Fatal(err)
	}
	if done := waitForTaskPhase(t, released, kapv1alpha1.AgentTaskFailed, kapv1alpha1.ReasonSandboxFailed); done.Status.Message != "the sandbox of the task was deleted" {
		t.Errorf("message = %q", done.Status.Message)
	}
	waitForAbsent(t, ns, "lost-claim", &sandboxextv1beta1.SandboxClaim{})

	// A pod that is not the agent's does not receive the task.
	foreign := createTask(t, ns, "foreign", "worker")
	bindClaim(t, ns, "foreign", "worker-other", map[string]string{kapv1alpha1.LabelAgent: "other"})
	time.Sleep(500 * time.Millisecond)
	if current := waitForTaskPhase(t, foreign, kapv1alpha1.AgentTaskPending, kapv1alpha1.ReasonSandboxClaimed); current.Status.RunID != "" {
		t.Errorf("status = %+v", current.Status)
	}
}

func TestTaskWaitingForAReplacedPoolIsClaimedAgain(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createPooledAgent(t, ns, nil)
	pool := poolOf(t, agent, "")
	createTask(t, ns, "waiting", "worker")
	eventually(t, "claim", func() error { return get(t, ns, "waiting", &sandboxextv1beta1.SandboxClaim{}) })

	updateAgent(t, agent, func(a *kapv1alpha1.Agent) { a.Spec.Workload.Template.Spec.Containers[0].Image = "agent:2" })
	replaced := poolOf(t, agent, pool.Name)
	// agent-sandbox reports that the pool of the claim is gone.
	setClaim(t, ns, "waiting", "", metav1.Condition{Type: "Ready", Status: metav1.ConditionFalse, Reason: "WarmPoolNotFound"})
	eventually(t, "claim of the current pool", func() error {
		claim := &sandboxextv1beta1.SandboxClaim{}
		if err := get(t, ns, "waiting", claim); err != nil {
			return err
		}
		if claim.Spec.WarmPoolRef.Name != replaced.Name {
			return fmt.Errorf("claim of pool %s, want %s", claim.Spec.WarmPoolRef.Name, replaced.Name)
		}
		return nil
	})
}

func TestTerminatedTaskReleasesItsSandbox(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	poolOf(t, createPooledAgent(t, ns, nil), "")
	task := createTask(t, ns, "stop-me", "worker")
	bindClaim(t, ns, "stop-me", "worker-stop1", map[string]string{kapv1alpha1.LabelAgent: "worker"})
	waitForTaskPhase(t, task, kapv1alpha1.AgentTaskRunning, "")
	eventually(t, "annotate task", func() error {
		current := &kapv1alpha1.AgentTask{}
		if err := get(t, ns, task.Name, current); err != nil {
			return err
		}
		current.Annotations = map[string]string{AnnotationTerminate: "enough"}
		return k8sClient.Update(context.Background(), current)
	})
	if done := waitForTaskPhase(t, task, kapv1alpha1.AgentTaskTerminated, kapv1alpha1.ReasonRunTerminated); done.Status.Message != "enough" {
		t.Errorf("message = %q", done.Status.Message)
	}
	waitForAbsent(t, ns, "stop-me", &sandboxextv1beta1.SandboxClaim{})
}

func TestWarmPoolRunsTheStableRevision(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createPooledAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Spec.Rollout = &kapv1alpha1.RolloutSpec{Steps: []kapv1alpha1.RolloutStep{{Weight: 100}}, Promotion: kapv1alpha1.RolloutPromotionManual}
	})
	pool := poolOf(t, agent, "")
	tpl := &sandboxextv1beta1.SandboxTemplate{}
	if err := get(t, ns, pool.Name, tpl); err != nil {
		t.Fatal(err)
	}
	stable := tpl.Spec.PodTemplate.ObjectMeta.Labels[kapv1alpha1.LabelRevision]
	if stable != "worker-1" {
		t.Errorf("revision of the sandboxes = %q", stable)
	}

	// Every new task runs the candidate, in a pod of its own.
	updateAgent(t, agent, func(a *kapv1alpha1.Agent) { a.Spec.Workload.Template.Spec.Containers[0].Image = "agent:2" })
	eventually(t, "candidate", func() error {
		current := &kapv1alpha1.Agent{}
		if err := get(t, ns, agent.Name, current); err != nil {
			return err
		}
		if st := current.Status; st.CandidateRevision != "worker-2" || st.WarmPool == nil || st.WarmPool.Name != pool.Name || st.WarmPool.Revision != "worker-1" {
			return fmt.Errorf("status = %+v", current.Status)
		}
		return nil
	})
	createTask(t, ns, "candidate", "worker")
	job := &batchv1.Job{}
	eventually(t, "job of the candidate", func() error { return get(t, ns, "candidate", job) })
	if job.Spec.Template.Labels[kapv1alpha1.LabelRevision] != "worker-2" {
		t.Errorf("labels = %v", job.Spec.Template.Labels)
	}
}

func TestWarmPoolNeedsATaskAgent(t *testing.T) {
	requireEnvtest(t)
	agent := managedAgent(kapv1alpha1.AgentModeService)
	agent.Namespace = newNamespace(t)
	agent.Spec.Runtime = &kapv1alpha1.RuntimeSpec{WarmPool: &kapv1alpha1.WarmPoolSpec{Size: 1}}
	if err := k8sClient.Create(context.Background(), agent); err == nil || !strings.Contains(err.Error(), "runtime.warmPool is only supported for managed Task agents") {
		t.Errorf("err = %v", err)
	}
}
