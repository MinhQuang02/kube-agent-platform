//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
)

const (
	platformNamespace = "kap-system"
	helmRelease       = "kap"
)

// TestUpgrade upgrades an installation of an earlier release while its agents work, rolls it
// back and upgrades it again. Agents keep their pods and answer every request, a task runs
// through all of it, and every call is recorded exactly once.
//
// KAP_E2E_UPGRADE_TO has the arguments of helm upgrade that select the chart and its images.
// The earlier release must be installed with Helm, and must serve kap.dev/v1beta1.
func TestUpgrade(t *testing.T) {
	to := strings.Fields(os.Getenv("KAP_E2E_UPGRADE_TO"))
	if len(to) == 0 {
		t.Skip("KAP_E2E_UPGRADE_TO is not set")
	}
	ctx := context.Background()
	ns := namespace(t)
	governedMocks(t, ns)
	deployAgentsToUpgrade(t, ns)
	waitForDeployment(t, ns, "chat")
	pod := onlyPod(t, ns, client.MatchingLabels{kapv1beta1.LabelAgent: "chat"})

	// The client sends requests until it is told to stop.
	requests := container(curlImage, "sh", "-c", `
until curl -sf -m 5 -o /dev/null http://chat:8080/healthz; do sleep 1; done
until [ -f /tmp/stop ]; do
  echo $(curl -s -m 20 -w ' %{http_code}' "http://chat:8080/converse?calls=1")
  sleep 1
done`)
	sender := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "client", Namespace: ns},
		Spec:       corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{requests}},
	}
	if err := c.Create(ctx, sender); err != nil {
		t.Fatal(err)
	}
	long := &kapv1beta1.AgentTask{
		ObjectMeta: metav1.ObjectMeta{Name: "long", Namespace: ns},
		Spec:       kapv1beta1.AgentTaskSpec{Agent: "worker", Input: "until [ -f /tmp/stop ]; do sleep 1; done"},
	}
	if err := c.Create(ctx, long); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the long task to run", func(ctx context.Context) error {
		if err := c.Get(ctx, client.ObjectKeyFromObject(long), long); err != nil {
			return err
		}
		if long.Status.Phase != kapv1beta1.AgentTaskRunning {
			return fmt.Errorf("phase = %q", long.Status.Phase)
		}
		return nil
	})

	answered := 0
	check := func(stage string) {
		t.Helper()
		runShortTask(t, ns, stage)
		if current := onlyPod(t, ns, client.MatchingLabels{kapv1beta1.LabelAgent: "chat"}); current.UID != pod.UID {
			t.Errorf("%s: the agent's pod was replaced", stage)
		} else if n := restarts(current); n != 0 {
			t.Errorf("%s: containers of the agent's pod restarted %d times", stage, n)
		}
		if err := c.Get(ctx, client.ObjectKeyFromObject(long), long); err != nil {
			t.Fatal(err)
		}
		if long.Status.Phase != kapv1beta1.AgentTaskRunning {
			t.Errorf("%s: phase of the long task = %q: %s", stage, long.Status.Phase, long.Status.Message)
		}
		before := answered
		eventually(t, "answers after stage "+stage, func(ctx context.Context) error {
			if answered = checkAnswers(ctx, t, ns); answered < before+3 {
				return fmt.Errorf("%d answers, %d before", answered, before)
			}
			return nil
		})
		t.Logf("%s: %d requests answered", stage, answered)
	}

	check("installed")
	revision, earlier := helmRevision(t), controllerImage(t)
	upgrade := func() {
		t.Helper()
		helm(t, append([]string{"upgrade", helmRelease}, append(to, "--reset-then-reuse-values", "--wait", "--timeout", "6m")...)...)
		if image := controllerImage(t); image == earlier {
			t.Fatalf("the controller still has the image %s", image)
		}
		waitForStoredVersions(t)
	}

	upgrade()
	check("upgraded")

	helm(t, "rollback", helmRelease, strconv.Itoa(revision), "--wait", "--timeout", "6m")
	if image := controllerImage(t); image != earlier {
		t.Fatalf("image of the controller after the rollback = %s, want %s", image, earlier)
	}
	check("rolled-back")

	upgrade()
	check("upgraded-again")

	finish(t, ns, "client")
	eventually(t, "the client to stop", func(ctx context.Context) error {
		if err := c.Get(ctx, client.ObjectKeyFromObject(sender), sender); err != nil {
			return err
		}
		if sender.Status.Phase != corev1.PodSucceeded {
			return fmt.Errorf("phase = %q", sender.Status.Phase)
		}
		return nil
	})
	finish(t, ns, onlyPod(t, ns, client.MatchingLabels{kapv1beta1.LabelAgentTask: "long"}).Name)
	waitForTask(t, ns, "long")

	answered = checkAnswers(ctx, t, ns)
	eventually(t, "every call to be recorded", func(ctx context.Context) error {
		recorded, err := recordedModelCalls(ctx, ns, "chat")
		if err != nil {
			return err
		}
		if recorded > int64(answered) {
			t.Fatalf("%d model calls recorded, more than the %d that were made", recorded, answered)
		}
		if recorded < int64(answered) {
			return fmt.Errorf("%d of %d model calls recorded", recorded, answered)
		}
		return nil
	})
	bindClusterRole(t, ns, "viewer", "view", true)
	verifyAuditChain(t, ns, "chat")
}

// deployAgentsToUpgrade creates the service agent chat, which calls a model for each request,
// and the task agent worker, which executes its input as a script.
func deployAgentsToUpgrade(t *testing.T, ns string) {
	t.Helper()
	chat := container(mockLLMImage())
	chat.Ports = []corev1.ContainerPort{{ContainerPort: 8080}}
	chat.ReadinessProbe = &corev1.Probe{
		ProbeHandler:  corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromInt32(8080)}},
		PeriodSeconds: 1,
	}
	for _, obj := range []client.Object{
		&kapv1beta1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "chat", Namespace: ns},
			Spec: kapv1beta1.AgentSpec{
				Mode:     kapv1beta1.AgentModeService,
				Replicas: ptr.To[int32](1),
				Workload: kapv1beta1.AgentWorkload{Template: &corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{chat}},
				}},
				Models: []kapv1beta1.ModelAccess{{Provider: "mock"}},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "chat", Namespace: ns},
			Spec: corev1.ServiceSpec{
				Selector: map[string]string{kapv1beta1.LabelAgent: "chat"},
				Ports:    []corev1.ServicePort{{Port: 8080, TargetPort: intstr.FromInt32(8080)}},
			},
		},
		&kapv1beta1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: ns},
			Spec: kapv1beta1.AgentSpec{
				Mode: kapv1beta1.AgentModeTask,
				Workload: kapv1beta1.AgentWorkload{Template: &corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{container(busyboxImage, "sh", "-c", `eval "$KAP_TASK_INPUT"`)}},
				}},
			},
		},
	} {
		if err := c.Create(context.Background(), obj); err != nil {
			t.Fatal(err)
		}
	}
}

// runShortTask checks that the platform starts a task and follows it to its end.
func runShortTask(t *testing.T, ns, name string) {
	t.Helper()
	// The webhooks of a release that was just installed may not be reachable yet.
	eventually(t, "task "+name+" to be created", func(ctx context.Context) error {
		return c.Create(ctx, &kapv1beta1.AgentTask{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec:       kapv1beta1.AgentTaskSpec{Agent: "worker", Input: "echo done"},
		})
	})
	waitForTask(t, ns, name)
}

// checkAnswers returns how many requests of the client were answered, and fails the test if
// one of them failed. Each answer has the status of the model call and that of the request.
func checkAnswers(ctx context.Context, t *testing.T, ns string) int {
	t.Helper()
	logs, err := podLogs(ctx, ns, "client", "agent")
	if err != nil {
		t.Logf("reading the answers: %v", err)
		return 0
	}
	// The last line may be incomplete.
	lines := strings.Split(logs, "\n")
	lines = lines[:len(lines)-1]
	for _, line := range lines {
		if line != "[200] 200" {
			t.Fatalf("a request failed: %q", line)
		}
	}
	return len(lines)
}

func onlyPod(t *testing.T, ns string, labels client.MatchingLabels) *corev1.Pod {
	t.Helper()
	pods := &corev1.PodList{}
	if err := c.List(context.Background(), pods, client.InNamespace(ns), labels); err != nil {
		t.Fatal(err)
	}
	if len(pods.Items) != 1 {
		t.Fatalf("%d pods with the labels %v, want 1", len(pods.Items), labels)
	}
	return &pods.Items[0]
}

func restarts(pod *corev1.Pod) int32 {
	n := int32(0)
	for _, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for i := range statuses {
			n += statuses[i].RestartCount
		}
	}
	return n
}

// finish tells the script in a pod to end.
func finish(t *testing.T, ns, pod string) {
	t.Helper()
	run(t, "kubectl", "--namespace", ns, "exec", pod, "--container", "agent", "--", "touch", "/tmp/stop")
}

func helm(t *testing.T, args ...string) string {
	t.Helper()
	return run(t, "helm", append(args, "--namespace", platformNamespace)...)
}

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	start := time.Now()
	cmd := exec.Command(name, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s%s", name, strings.Join(args, " "), err, out, stderr.String())
	}
	t.Logf("%s %s: %s", name, strings.Join(args, " "), time.Since(start).Round(time.Second))
	return string(out)
}

func helmRevision(t *testing.T) int {
	t.Helper()
	var status struct {
		Version int `json:"version"`
	}
	if out := helm(t, "status", helmRelease, "--output", "json"); json.Unmarshal([]byte(out), &status) != nil || status.Version == 0 {
		t.Fatalf("status of the Helm release: %s", out)
	}
	return status.Version
}

func controllerImage(t *testing.T) string {
	t.Helper()
	d := &appsv1.Deployment{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: platformNamespace, Name: "kap-controller"}, d); err != nil {
		t.Fatal(err)
	}
	return d.Spec.Template.Spec.Containers[0].Image
}

// waitForStoredVersions waits until all objects are stored in the version in which the
// definitions of kap.dev store them now.
func waitForStoredVersions(t *testing.T) {
	t.Helper()
	eventually(t, "the stored objects to be migrated", func(ctx context.Context) error {
		crds := &unstructured.UnstructuredList{}
		crds.SetGroupVersionKind(schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinitionList"})
		if err := c.List(ctx, crds); err != nil {
			return err
		}
		checked := 0
		for i := range crds.Items {
			crd := &crds.Items[i]
			if group, _, _ := unstructured.NestedString(crd.Object, "spec", "group"); group != kapv1beta1.GroupVersion.Group {
				continue
			}
			checked++
			storage := ""
			versions, _, _ := unstructured.NestedSlice(crd.Object, "spec", "versions")
			for _, v := range versions {
				if v, ok := v.(map[string]any); ok && v["storage"] == true {
					storage, _ = v["name"].(string)
				}
			}
			stored, _, _ := unstructured.NestedStringSlice(crd.Object, "status", "storedVersions")
			if !slices.Equal(stored, []string{storage}) {
				return fmt.Errorf("%s is stored in %v, want %s", crd.GetName(), stored, storage)
			}
		}
		if checked == 0 {
			return fmt.Errorf("no definitions of %s", kapv1beta1.GroupVersion.Group)
		}
		return nil
	})
}

func recordedModelCalls(ctx context.Context, ns, agent string) (int64, error) {
	raw, err := clientset.Discovery().RESTClient().Get().
		AbsPath("/apis/records.kap.dev/v1beta1/namespaces/" + ns + "/agentsummaries/" + agent).DoRaw(ctx)
	if err != nil {
		return 0, err
	}
	summary := &recordsv1beta1.AgentSummary{}
	if err := json.Unmarshal(raw, summary); err != nil {
		return 0, err
	}
	if summary.Last24Hours == nil {
		return 0, fmt.Errorf("no activity recorded: %s", raw)
	}
	return summary.Last24Hours.ModelCalls, nil
}
