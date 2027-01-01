//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// trafficScript sends requests to the agent one after another, each over its own
// connection, and prints the status of each.
const trafficScript = `
while true; do
  status=$(curl -sS -m 20 -o /dev/null -w '%{http_code}' -X POST "http://triage:8080/a2a" -H 'Content-Type: application/json' \
    -d '{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"m","role":"ROLE_USER","parts":[{"text":"hi"}]}}}' 2>/dev/null)
  echo "STATUS $status"
  sleep 0.5
done
`

// waitForRollout waits until the rollout of an agent has a phase with a stable
// revision and a candidate.
func waitForRollout(t *testing.T, agent *kapv1alpha1.Agent, phase kapv1alpha1.RolloutPhase, stable, candidate string) {
	t.Helper()
	eventually(t, fmt.Sprintf("the rollout of %s to be %s", agent.Name, phase), func(ctx context.Context) error {
		if err := c.Get(ctx, client.ObjectKeyFromObject(agent), agent); err != nil {
			return err
		}
		st := &agent.Status
		if st.Rollout == nil || st.Rollout.Phase != phase || st.StableRevision != stable || st.CandidateRevision != candidate {
			return fmt.Errorf("stable %q, candidate %q, rollout %+v", st.StableRevision, st.CandidateRevision, st.Rollout)
		}
		return nil
	})
}

// changeAgent updates the current state of an agent.
func changeAgent(t *testing.T, agent *kapv1alpha1.Agent, change func(*kapv1alpha1.Agent)) {
	t.Helper()
	eventually(t, "the agent to be updated", func(ctx context.Context) error {
		if err := c.Get(ctx, client.ObjectKeyFromObject(agent), agent); err != nil {
			return err
		}
		change(agent)
		return c.Update(ctx, agent)
	})
}

// waitForRunsOf waits until n runs of a revision have ended, and returns the
// runs.
func waitForRunsOf(t *testing.T, ns, agent, revision string, n int) []recordsv1alpha1.Run {
	t.Helper()
	list := &recordsv1alpha1.RunList{}
	eventually(t, fmt.Sprintf("%d runs of revision %s to end", n, revision), func(ctx context.Context) error {
		raw, err := clientset.Discovery().RESTClient().Get().
			AbsPath("/apis/records.kap.dev/v1alpha1/namespaces/"+ns+"/agents/"+agent+"/runs").
			Param("fieldSelector", "revision="+revision).DoRaw(ctx)
		if err != nil {
			return err
		}
		*list = recordsv1alpha1.RunList{}
		if err := json.Unmarshal(raw, list); err != nil {
			return err
		}
		ended := 0
		for i := range list.Items {
			if list.Items[i].EndedAt != nil {
				ended++
			}
		}
		if ended < n {
			return fmt.Errorf("%d of %d runs have ended", ended, len(list.Items))
		}
		return nil
	})
	return list.Items
}

// TestRollout checks that a new revision of a service agent takes over in a step
// that its runs decide, that each pod has the grants of its own revision, and
// that a revision whose runs fail a gate is rejected.
func TestRollout(t *testing.T) {
	ns := namespace(t)
	ctx := context.Background()
	governedMocks(t, ns)

	ctr := container(mockLLMImage())
	ctr.Ports = []corev1.ContainerPort{{ContainerPort: 8080}}
	ctr.ReadinessProbe = &corev1.Probe{
		ProbeHandler:  corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromInt32(8080)}},
		PeriodSeconds: 2,
	}
	// Requests still arrive for a moment after a pod begins to terminate.
	ctr.Lifecycle = &corev1.Lifecycle{PreStop: &corev1.LifecycleHandler{Sleep: &corev1.SleepAction{Seconds: 5}}}
	agent := &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: ns},
		Spec: kapv1alpha1.AgentSpec{
			Mode:     kapv1alpha1.AgentModeService,
			Replicas: ptr.To[int32](2),
			Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{ctr}},
			}},
			Models: []kapv1alpha1.ModelAccess{{Provider: "mock", Allow: []string{"mock-1"}}},
			Rollout: &kapv1alpha1.RolloutSpec{
				Steps: []kapv1alpha1.RolloutStep{{Weight: 50, MinRuns: ptr.To[int32](5)}},
				Gates: []kapv1alpha1.RolloutGate{{
					Name: "denials", Measure: kapv1alpha1.MeasureDenialRate, Threshold: "20", MaxRegression: "5",
				}},
			},
		},
	}
	service := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: ns},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{kapv1alpha1.LabelAgent: "triage"},
			Ports:    []corev1.ServicePort{{Port: 8080, TargetPort: intstr.FromInt32(8080)}},
		},
	}
	for _, obj := range []client.Object{agent, service} {
		if err := c.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	waitForRollout(t, agent, kapv1alpha1.RolloutComplete, "triage-1", "")
	waitForDeployment(t, ns, "triage")
	traffic := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "traffic", Namespace: ns},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{container(curlImage, "sh", "-c", trafficScript)}},
	}
	if err := c.Create(ctx, traffic); err != nil {
		t.Fatal(err)
	}
	waitForRunsOf(t, ns, "triage", "triage-1", 5)

	// The runs of a good revision promote it.
	started := time.Now()
	changeAgent(t, agent, func(a *kapv1alpha1.Agent) {
		a.Spec.Workload.Template.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "RELEASE", Value: "2"}}
		a.Spec.Tools = []kapv1alpha1.ToolAccess{{Server: "mock-tools"}}
	})
	waitForRollout(t, agent, kapv1alpha1.RolloutProgressing, "triage-1", "triage-2")
	waitForRunsOf(t, ns, "triage", "triage-2", 5)
	waitForRollout(t, agent, kapv1alpha1.RolloutComplete, "triage-2", "")
	t.Logf("revision triage-2 was stable after %s", time.Since(started).Round(time.Second))
	good := &kapv1alpha1.AgentRevision{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "triage-2"}, good); err != nil {
		t.Fatal(err)
	}
	if a := good.Status.Analysis; a == nil || a.StepRuns < 5 || a.StableRuns < 5 || len(a.Gates) != 1 ||
		a.Gates[0].Result != kapv1alpha1.GatePassed || a.Gates[0].Value != "0" {
		t.Errorf("analysis of triage-2 = %+v", a)
	}

	// The next revision may not call the model that its container uses. Only its
	// own pods lose the model.
	changeAgent(t, agent, func(a *kapv1alpha1.Agent) {
		a.Spec.Workload.Template.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "RELEASE", Value: "3"}}
		a.Spec.Models[0].Allow = []string{"mock-2"}
	})
	waitForRollout(t, agent, kapv1alpha1.RolloutRejected, "triage-2", "")
	if ro := agent.Status.Rollout; ro.Revision != "triage-3" || !strings.HasPrefix(ro.Message, "gate denials failed") {
		t.Errorf("rollout = %+v", ro)
	}
	eventually(t, "the pods of the rejected revision to be removed", func(ctx context.Context) error {
		err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "kap-candidate-triage"}, &appsv1.Deployment{})
		if err == nil {
			return errors.New("the candidate's Deployment exists")
		}
		if !apierrors.IsNotFound(err) {
			return err
		}
		pods := &corev1.PodList{}
		if err := c.List(ctx, pods, client.InNamespace(ns), client.MatchingLabels{kapv1alpha1.LabelRevision: "triage-3"}); err != nil {
			return err
		}
		if len(pods.Items) != 0 {
			return fmt.Errorf("%d pods are left", len(pods.Items))
		}
		return nil
	})
	// Pods of a rejected revision that still shut down are governed by the stable
	// one.
	rejected := &kapv1alpha1.AgentRevision{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "triage-3"}, rejected); err != nil || rejected.Status.RejectedAt == nil {
		t.Fatalf("status = %+v, %v", rejected.Status, err)
	}
	for _, run := range waitForRunsOf(t, ns, "triage", "triage-3", 1) {
		if run.StartedAt.Before(rejected.Status.RejectedAt.Time) && run.Summary.Denials == 0 {
			t.Errorf("run %s of the candidate has no denials", run.Name)
		}
	}
	for _, run := range waitForRunsOf(t, ns, "triage", "triage-2", 10) {
		if run.Summary.Denials != 0 {
			t.Errorf("run %s of the stable revision has %d denials", run.Name, run.Summary.Denials)
		}
	}

	logs, err := podLogs(ctx, ns, "traffic", "agent")
	if err != nil {
		t.Fatal(err)
	}
	total, ok := strings.Count(logs, "STATUS "), strings.Count(logs, "STATUS 200")
	t.Logf("%d of %d requests succeeded during the rollouts", ok, total)
	if failed := total - ok; failed*20 > total {
		t.Errorf("%d of %d requests failed during the rollouts:\n%s", failed, total, logs)
	}
}

// TestTaskRollout checks that a candidate executes a share of the tasks, and
// that an operator promotes it.
func TestTaskRollout(t *testing.T) {
	ns := namespace(t)
	ctx := context.Background()
	governedMocks(t, ns)
	agent := &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: ns},
		Spec: kapv1alpha1.AgentSpec{
			Mode: kapv1alpha1.AgentModeTask,
			Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{container(curlImage, "sh", "-c", `curl -sS -f -X POST "$OPENAI_BASE_URL/chat/completions" \
  -H 'Content-Type: application/json' -d '{"model":"mock-1","messages":[{"role":"user","content":"hello"}]}'`)}},
			}},
			Models: []kapv1alpha1.ModelAccess{{Provider: "mock"}},
			Rollout: &kapv1alpha1.RolloutSpec{
				Steps:     []kapv1alpha1.RolloutStep{{Weight: 50, MinRuns: ptr.To[int32](1)}},
				Promotion: kapv1alpha1.RolloutPromotionManual,
			},
		},
	}
	if err := c.Create(ctx, agent); err != nil {
		t.Fatal(err)
	}
	waitForRollout(t, agent, kapv1alpha1.RolloutComplete, "worker-1", "")
	changeAgent(t, agent, func(a *kapv1alpha1.Agent) {
		a.Spec.Workload.Template.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "RELEASE", Value: "2"}}
	})
	waitForRollout(t, agent, kapv1alpha1.RolloutProgressing, "worker-1", "worker-2")

	// Tasks are assigned at random, so a few are needed to see both revisions.
	assigned := map[string]string{}
	for i := 0; i < 30 && len(assigned) < 2; i++ {
		task := &kapv1alpha1.AgentTask{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("job-%d", i), Namespace: ns},
			Spec:       kapv1alpha1.AgentTaskSpec{Agent: "worker"},
		}
		if err := c.Create(ctx, task); err != nil {
			t.Fatal(err)
		}
		eventually(t, "task "+task.Name+" to be assigned to a revision", func(ctx context.Context) error {
			if err := c.Get(ctx, client.ObjectKeyFromObject(task), task); err != nil {
				return err
			}
			if task.Status.Revision == "" {
				return fmt.Errorf("status = %+v", task.Status)
			}
			return nil
		})
		assigned[task.Status.Revision] = task.Name
	}
	for _, revision := range []string{"worker-1", "worker-2"} {
		name := assigned[revision]
		if name == "" {
			t.Fatalf("no task was assigned to revision %s: %v", revision, assigned)
		}
		if pod := waitForTask(t, ns, name); pod.Labels[kapv1alpha1.LabelRevision] != revision {
			t.Errorf("the pod of task %s runs revision %s, want %s", name, pod.Labels[kapv1alpha1.LabelRevision], revision)
		}
		waitForRunsOf(t, ns, "worker", revision, 1)
	}

	waitForRollout(t, agent, kapv1alpha1.RolloutAwaitingPromotion, "worker-1", "worker-2")
	changeAgent(t, agent, func(a *kapv1alpha1.Agent) {
		metav1.SetMetaDataAnnotation(&a.ObjectMeta, kapv1alpha1.AnnotationPromoteRevision, "worker-2")
	})
	waitForRollout(t, agent, kapv1alpha1.RolloutComplete, "worker-2", "")
}
