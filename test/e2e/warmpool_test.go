//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// taskScript makes a tool call before it reads its task, as agents that prepare
// their tools do, and calls the model for the task. The input "fail" makes it fail.
const taskScript = callFunctions + `
list warm-up ""
echo READY
input=$(curl -sS --retry 10 --retry-connrefused "$KAP_TASK_URL")
echo "INPUT $input"
curl -sS -o /tmp/out -D /tmp/headers -X POST "$OPENAI_BASE_URL/chat/completions" \
  -H 'Content-Type: application/json' -d '{"model":"mock-1","messages":[{"role":"user","content":"hi"}]}'
report answer
[ "$input" != fail ] || exit 3
[ "$input" != wait ] || sleep 600
`

// waitForWarmPool waits until every sandbox of an agent's pool is ready, and
// returns the UIDs of the pods.
func waitForWarmPool(t *testing.T, agent *kapv1alpha1.Agent) []types.UID {
	t.Helper()
	var uids []types.UID
	eventually(t, "the sandboxes of "+agent.Name+" to be ready", func(ctx context.Context) error {
		current := &kapv1alpha1.Agent{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(agent), current); err != nil {
			return err
		}
		if !meta.IsStatusConditionTrue(current.Status.Conditions, kapv1alpha1.ConditionWarmPoolReady) {
			return fmt.Errorf("pool = %+v, conditions = %+v", current.Status.WarmPool, current.Status.Conditions)
		}
		pods := &corev1.PodList{}
		if err := c.List(ctx, pods, client.InNamespace(agent.Namespace), client.MatchingLabels{kapv1alpha1.LabelAgent: agent.Name}); err != nil {
			return err
		}
		uids = nil
		for i := range pods.Items {
			if pods.Items[i].Status.Phase == corev1.PodRunning && pods.Items[i].DeletionTimestamp == nil {
				uids = append(uids, pods.Items[i].UID)
			}
		}
		if len(uids) < int(agent.Spec.Runtime.WarmPool.Size) {
			return fmt.Errorf("%d pods are running", len(uids))
		}
		return nil
	})
	return uids
}

func startTask(t *testing.T, ns, name, agent, input string) *kapv1alpha1.AgentTask {
	t.Helper()
	task := &kapv1alpha1.AgentTask{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       kapv1alpha1.AgentTaskSpec{Agent: agent, Input: input},
	}
	if err := c.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	return task
}

// waitForPhase waits until a task has one of the phases and returns it.
func waitForPhase(t *testing.T, task *kapv1alpha1.AgentTask, phases ...kapv1alpha1.AgentTaskPhase) *kapv1alpha1.AgentTask {
	t.Helper()
	current := &kapv1alpha1.AgentTask{}
	eventually(t, fmt.Sprintf("task %s to be %v", task.Name, phases), func(ctx context.Context) error {
		if err := c.Get(ctx, client.ObjectKeyFromObject(task), current); err != nil {
			return err
		}
		if !slices.Contains(phases, current.Status.Phase) {
			return fmt.Errorf("status = %+v", current.Status)
		}
		return nil
	})
	return current
}

// TestWarmPool checks that tasks run in the sandboxes that agent-sandbox keeps
// ready, governed like the pods of Jobs, and each in a sandbox of its own. It
// needs agent-sandbox, and runs only if KAP_E2E_AGENT_SANDBOX is set.
func TestWarmPool(t *testing.T) {
	if os.Getenv("KAP_E2E_AGENT_SANDBOX") == "" {
		t.Skip("set KAP_E2E_AGENT_SANDBOX to test warm pools with agent-sandbox")
	}
	ns := namespace(t)
	ctx := context.Background()
	governedMocks(t, ns)
	newAgent := func(name string, size int32, limit time.Duration) *kapv1alpha1.Agent {
		agent := &kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: kapv1alpha1.AgentSpec{
				Mode: kapv1alpha1.AgentModeTask,
				Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{container(curlImage, "sh", "-c", taskScript)}},
				}},
				Models: []kapv1alpha1.ModelAccess{{Provider: "mock", Allow: []string{"mock-1"}}},
				Tools:  []kapv1alpha1.ToolAccess{{Server: "mock-tools"}},
				Limits: &kapv1alpha1.RunLimits{MaxDuration: &metav1.Duration{Duration: limit}},
			},
		}
		if size > 0 {
			agent.Spec.Runtime = &kapv1alpha1.RuntimeSpec{WarmPool: &kapv1alpha1.WarmPoolSpec{Size: size}}
		}
		if err := c.Create(ctx, agent); err != nil {
			t.Fatal(err)
		}
		return agent
	}
	worker, stuck, cold := newAgent("worker", 1, 2*time.Minute), newAgent("stuck", 1, 25*time.Second), newAgent("cold", 0, 2*time.Minute)

	// The pod of the pool existed before the task, which it executes with the
	// grants of the agent.
	warm := waitForWarmPool(t, worker)
	started := time.Now()
	first := waitForPhase(t, startTask(t, ns, "first", worker.Name, "first task"), kapv1alpha1.AgentTaskSucceeded)
	t.Logf("a task in a waiting sandbox took %s", time.Since(started).Round(time.Second))
	if st := first.Status; !slices.Contains(warm, types.UID(st.RunID)) || st.SandboxClaimName != "first" || st.JobName != "" ||
		st.StartTime.Before(&first.CreationTimestamp) {
		t.Errorf("status = %+v, want the run of one of the pods %v", st, warm)
	}
	logs, err := podLogs(ctx, ns, first.Status.PodName, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs, "INPUT first task\n") || !strings.Contains(logs, "LIST warm-up ") || !parseResults(t, logs)["answer"].allowed() {
		t.Errorf("logs of the agent:\n%s", logs)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(first), &batchv1.Job{}); client.IgnoreNotFound(err) != nil || err == nil {
		t.Errorf("a Job exists for a task in a sandbox: %v", err)
	}
	eventually(t, "the usage of the task", func(ctx context.Context) error {
		if err := c.Get(ctx, client.ObjectKeyFromObject(first), first); err != nil {
			return err
		}
		if u := first.Status.Usage; u == nil || u.Tokens == 0 {
			return fmt.Errorf("usage = %+v", u)
		}
		return nil
	})

	started = time.Now()
	waitForPhase(t, startTask(t, ns, "cold", cold.Name, "cold task"), kapv1alpha1.AgentTaskSucceeded)
	t.Logf("a task in a new pod took %s", time.Since(started).Round(time.Second))

	// More tasks than sandboxes: each has a pod of its own.
	runs := map[string]string{first.Status.RunID: first.Name}
	var burst []*kapv1alpha1.AgentTask
	for i := range 3 {
		burst = append(burst, startTask(t, ns, fmt.Sprintf("burst-%d", i), worker.Name, "burst"))
	}
	for _, task := range burst {
		done := waitForPhase(t, task, kapv1alpha1.AgentTaskSucceeded)
		if other, ok := runs[done.Status.RunID]; ok {
			t.Errorf("tasks %s and %s ran in the same pod", other, task.Name)
		}
		runs[done.Status.RunID] = task.Name
	}

	failed := waitForPhase(t, startTask(t, ns, "failing", worker.Name, "fail"), kapv1alpha1.AgentTaskFailed)
	if !strings.Contains(failed.Status.Message, "exited with code 3") {
		t.Errorf("message = %q", failed.Status.Message)
	}

	// The maximum duration counts from the task, not from the start of the pod.
	waitForWarmPool(t, stuck)
	time.Sleep(25 * time.Second)
	long := startTask(t, ns, "long", stuck.Name, "wait")
	running := waitForPhase(t, long, kapv1alpha1.AgentTaskRunning, kapv1alpha1.AgentTaskTerminated)
	terminated := waitForPhase(t, long, kapv1alpha1.AgentTaskTerminated)
	if terminated.Status.Message != "maximum run duration exceeded" {
		t.Errorf("message = %q", terminated.Status.Message)
	}
	if logs, err := podLogs(ctx, ns, running.Status.PodName, "agent"); err == nil && strings.Contains(logs, "RESULT") && !parseResults(t, logs)["answer"].allowed() {
		t.Errorf("the model call of a task in a sandbox that waited was denied:\n%s", logs)
	}

	// A change of the agent replaces the sandboxes.
	old := waitForWarmPool(t, worker)
	changeAgent(t, worker, func(a *kapv1alpha1.Agent) {
		a.Spec.Workload.Template.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "RELEASE", Value: "2"}}
	})
	changed := waitForPhase(t, startTask(t, ns, "changed", worker.Name, "changed"), kapv1alpha1.AgentTaskSucceeded)
	if slices.Contains(old, types.UID(changed.Status.RunID)) {
		t.Errorf("the task ran in a sandbox of the earlier settings: %+v", changed.Status)
	}
	pod := &corev1.Pod{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: changed.Status.PodName}, pod); err != nil {
		t.Fatal(err)
	}
	if env := pod.Spec.Containers[0].Env; !slices.ContainsFunc(env, func(e corev1.EnvVar) bool { return e.Name == "RELEASE" && e.Value == "2" }) {
		t.Errorf("env = %+v", env)
	}
}
