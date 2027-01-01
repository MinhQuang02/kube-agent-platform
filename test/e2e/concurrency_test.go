//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// converse are shell functions that send requests to the agent "chat" and print
// "ANSWER <label> <status> <run> <error code> <body>".
const converse = `
converse() { # label query
  out=$(curl -sS -D "/tmp/h-$1" "http://chat:8080/converse?$2")
  header() { tr -d '\r' < "/tmp/h-$1" | sed -n "s/^$2: //Ip"; }
  status=$(sed -n '1s/^HTTP\/[0-9.]* \([0-9]*\).*/\1/p' "/tmp/h-$1")
  run=$(header "$1" X-Kap-Run-Id); code=$(header "$1" X-Kap-Error)
  echo "ANSWER $1 $status ${run:-none} ${code:-none} $out"
}
`

type answer struct{ status, run, code, body string }

func parseAnswers(logs string) map[string]answer {
	answers := map[string]answer{}
	for _, m := range regexp.MustCompile(`(?m)^ANSWER (\S+) (\S+) (\S+) (\S+) (.*)$`).FindAllStringSubmatch(logs, -1) {
		answers[m[1]] = answer{m[2], m[3], m[4], m[5]}
	}
	return answers
}

// TestRunsPerPod checks that a pod that serves one run at a time attributes every
// call to it although the agent does not pass the run on, that limits hold against
// an agent that names runs itself, and that requests wait for a pod, are rejected
// and are served by further pods once the agent is scaled.
func TestRunsPerPod(t *testing.T) {
	ns := namespace(t)
	governedMocks(t, ns)
	ctx := context.Background()
	ctr := container(mockLLMImage())
	ctr.Ports = []corev1.ContainerPort{{ContainerPort: 8080}}
	ctr.ReadinessProbe = &corev1.Probe{
		ProbeHandler:  corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromInt32(8080)}},
		PeriodSeconds: 1,
	}
	agent := &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "chat", Namespace: ns},
		Spec: kapv1alpha1.AgentSpec{
			Mode:     kapv1alpha1.AgentModeService,
			Replicas: ptr.To[int32](1),
			Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{ctr}},
			}},
			Models:      []kapv1alpha1.ModelAccess{{Provider: "mock"}},
			Limits:      &kapv1alpha1.RunLimits{MaxSteps: ptr.To[int32](3)},
			Concurrency: &kapv1alpha1.ConcurrencySpec{MaxRunsPerPod: 1, MaxWait: &metav1.Duration{Duration: time.Minute}},
		},
	}
	for _, obj := range []client.Object{
		agent,
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "chat", Namespace: ns},
			Spec: corev1.ServiceSpec{
				Selector: map[string]string{kapv1alpha1.LabelAgent: "chat"},
				Ports:    []corev1.ServicePort{{Port: 8080, TargetPort: intstr.FromInt32(8080)}},
			},
		},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "client", Namespace: ns}},
	} {
		if err := c.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	waitForDeployment(t, ns, "chat")

	// Requests that overlap are served one after the other, each as one run.
	out := runScript(t, ns, "client", "answers to overlapping requests", converse+`
for i in 1 2 3; do converse "$i" "calls=2&pause=500ms" & done
wait
converse renamed "calls=5&rename"
`, func(out string) error {
		if a := parseAnswers(out); len(a) != 4 || a["renamed"].status != "200" {
			return fmt.Errorf("output: %s", out)
		}
		return nil
	})
	answers := parseAnswers(out)
	var runs []string
	for _, label := range []string{"1", "2", "3"} {
		a := answers[label]
		if a.status != "200" || a.body != "[200,200]" {
			t.Errorf("request %s = %+v", label, a)
			continue
		}
		runs = append(runs, a.run)
		steps := recordedSteps(t, ns, a.run, 3)
		if n := len(slices.DeleteFunc(slices.Clone(steps), func(s event.Step) bool { return s.Kind != event.KindModelCall })); n != 2 {
			t.Errorf("run %s has %d model calls, want 2", a.run, n)
		}
	}
	slices.Sort(runs)
	if len(slices.Compact(runs)) != 3 {
		t.Errorf("runs of the requests = %v, want three", runs)
	}

	// An agent that names a run for every call gets no allowance beyond the limit.
	if a := answers["renamed"]; a.body != "[200,200,200,403,403]" {
		t.Errorf("status of calls in runs that the agent named = %s, want the limit of 3 steps enforced", a.body)
	}

	// Without a wait, a busy pod rejects requests at once.
	eventually(t, "agent update", func(ctx context.Context) error {
		if err := c.Get(ctx, client.ObjectKeyFromObject(agent), agent); err != nil {
			return err
		}
		agent.Spec.Concurrency.MaxWait = &metav1.Duration{}
		return c.Update(ctx, agent)
	})
	overlapping := converse + `
converse long "calls=3&pause=3s" &
sleep 2
converse second "calls=1"
wait
for ip in PODS; do curl -sS "http://$ip:15020/metrics"; done
`
	out = runScript(t, ns, "client", "a request to be rejected", strings.Replace(overlapping, "PODS", agentPodIPs(t, ns, "chat"), 1),
		func(out string) error {
			a := parseAnswers(out)
			if a["long"].status != "200" || a["second"].status != "503" || a["second"].code != "kap_busy" {
				return fmt.Errorf("output: %s", out)
			}
			return nil
		})
	if !regexp.MustCompile(`(?m)^kap_sidecar_requests_rejected_total\{reason="queue_full"\} [1-9]`).MatchString(out) ||
		!strings.Contains(out, "\nkap_sidecar_max_runs 1\n") {
		t.Errorf("metrics of the sidecar: %s", out)
	}

	// Scaling the agent adds the capacity that the rejected request needed. The
	// client opens a new connection for each attempt, which reaches either pod.
	if err := c.SubResource("scale").Update(ctx, agent, client.WithSubResourceBody(&autoscalingv1.Scale{
		ObjectMeta: metav1.ObjectMeta{Name: agent.Name, Namespace: ns},
		Spec:       autoscalingv1.ScaleSpec{Replicas: 2},
	})); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a second pod", func(ctx context.Context) error {
		d := &appsv1.Deployment{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(agent), d); err != nil {
			return err
		}
		if d.Status.AvailableReplicas != 2 {
			return fmt.Errorf("available replicas = %d", d.Status.AvailableReplicas)
		}
		return nil
	})
	runScript(t, ns, "client", "a request to be served by another pod", converse+`
converse long "calls=3&pause=3s" &
sleep 2
for i in $(seq 1 20); do
  converse second "calls=1" > /tmp/second
  if grep -q ' 200 ' /tmp/second; then break; fi
done
cat /tmp/second
wait
`, func(out string) error {
		a := parseAnswers(out)
		if a["long"].status != "200" || a["second"].status != "200" {
			return fmt.Errorf("output: %s", out)
		}
		if strings.Index(out, "ANSWER second") > strings.Index(out, "ANSWER long") {
			return fmt.Errorf("the second request waited for the first: %s", out)
		}
		return nil
	})
}

// agentPodIPs returns the addresses of an agent's running pods, separated by spaces.
func agentPodIPs(t *testing.T, ns, name string) string {
	t.Helper()
	pods := &corev1.PodList{}
	if err := c.List(context.Background(), pods, client.InNamespace(ns), client.MatchingLabels{kapv1alpha1.LabelAgent: name}); err != nil {
		t.Fatal(err)
	}
	var ips []string
	for i := range pods.Items {
		if p := &pods.Items[i]; p.DeletionTimestamp.IsZero() && p.Status.PodIP != "" {
			ips = append(ips, p.Status.PodIP)
		}
	}
	return strings.Join(ips, " ")
}
