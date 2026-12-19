//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// probeScript tries the paths around the sidecar: DNS through the pod's own
// nameserver and HTTP to a granted host through the sidecar, which are
// allowed, and UDP and TCP to another server on the DNS port, and ICMP, which
// must not leave the pod. $SINK is a Service that maps port 53 to the sink of
// the mock server, $SINK_POD the sink's pod, and $GRANTED another Service of
// the mock server.
const probeScript = `
nslookup kubernetes.default.svc.cluster.local >/dev/null 2>&1 && echo DNS-OK || echo DNS-FAILED
wget -q -T 5 -O - "http://$GRANTED:8080/healthz" 2>/dev/null | grep -q ok && echo GRANTED-OK || echo GRANTED-FAILED
nslookup -timeout=2 kubernetes.default.svc.cluster.local "$SINK" >/dev/null 2>&1 && echo FOREIGN-DNS-OK || echo FOREIGN-DNS-FAILED
echo probe | nc -w 3 "$SINK" 53 >/dev/null 2>&1; echo TCP-PROBED
ping -c 1 -W 2 "$SINK_POD" >/dev/null 2>&1 && echo PING-OK || echo PING-FAILED
grep CapBnd /proc/self/status
echo DONE
`

// TestEgressLockdown checks that a governed pod reaches nothing but its sidecar
// and its nameserver, whatever the protocol, and that its containers cannot
// open raw sockets.
func TestEgressLockdown(t *testing.T) {
	ns := namespace(t)
	ctx := context.Background()
	sinkIP, grantedIP, sinkPod := deploySink(t, ns)
	env := []corev1.EnvVar{
		{Name: "SINK", Value: sinkIP},
		{Name: "SINK_POD", Value: sinkPod.Status.PodIP},
		{Name: "GRANTED", Value: grantedIP},
	}

	// Without the platform, every probe reaches the sink.
	plain := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "ungoverned", Namespace: ns},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			Containers:    []corev1.Container{probeContainer(env)},
		},
	}
	if err := c.Create(ctx, plain); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the ungoverned probes to reach the sink", func(ctx context.Context) error {
		logs, err := podLogs(ctx, ns, sinkPod.Name, "mockllm")
		if err != nil {
			return err
		}
		if !strings.Contains(logs, "sink: udp datagram") || !strings.Contains(logs, "sink: tcp connection") {
			return fmt.Errorf("sink logs: %s", logs)
		}
		return nil
	})
	before, err := podLogs(ctx, ns, sinkPod.Name, "mockllm")
	if err != nil {
		t.Fatal(err)
	}

	// The governed pod runs the same probes. Its container keeps the
	// runtime's default capabilities, which include NET_RAW.
	agent := &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "prober", Namespace: ns},
		Spec: kapv1alpha1.AgentSpec{
			Mode:   kapv1alpha1.AgentModeTask,
			Egress: &kapv1alpha1.EgressSpec{AllowedHosts: []string{grantedIP}},
			Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{probeContainer(env)}},
			}},
		},
	}
	task := &kapv1alpha1.AgentTask{
		ObjectMeta: metav1.ObjectMeta{Name: "probe", Namespace: ns},
		Spec:       kapv1alpha1.AgentTaskSpec{Agent: agent.Name},
	}
	for _, obj := range []client.Object{agent, task} {
		if err := c.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	var logs string
	eventually(t, "the governed probes to finish", func(ctx context.Context) error {
		pods := &corev1.PodList{}
		if err := c.List(ctx, pods, client.InNamespace(ns), client.MatchingLabels{kapv1alpha1.LabelAgentTask: task.Name}); err != nil {
			return err
		}
		if len(pods.Items) == 0 {
			return fmt.Errorf("task pod not found")
		}
		out, err := podLogs(ctx, ns, pods.Items[0].Name, "agent")
		if err != nil {
			return err
		}
		if !strings.Contains(out, "DONE") {
			return fmt.Errorf("agent logs: %s", out)
		}
		logs = out
		return nil
	})

	for _, want := range []string{"DNS-OK", "GRANTED-OK", "FOREIGN-DNS-FAILED", "PING-FAILED"} {
		if !strings.Contains(logs, want) {
			t.Errorf("agent logs lack %s:\n%s", want, logs)
		}
	}
	if capRaw(t, logs) {
		t.Errorf("the agent container can open raw sockets:\n%s", logs)
	}
	after, err := podLogs(ctx, ns, sinkPod.Name, "mockllm")
	if err != nil {
		t.Fatal(err)
	}
	if extra := strings.TrimPrefix(after, before); strings.Contains(extra, "sink:") {
		t.Errorf("traffic of the governed pod reached the sink:\n%s", extra)
	}
}

func probeContainer(env []corev1.EnvVar) corev1.Container {
	return corev1.Container{
		Name:    "agent",
		Image:   busyboxImage,
		Command: []string{"sh", "-c", probeScript},
		Env:     env,
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: ptr.To(false),
			RunAsUser:                ptr.To[int64](65532),
		},
	}
}

// spoofScript runs as root, adds a user with the sidecar's user ID and holds a
// connection to the sink as that user, which the redirection rules exempt.
const spoofScript = `
echo 'spoof:x:15337:15337::/tmp:/bin/sh' >> /etc/passwd
exec su -s /bin/sh spoof -c "while true; do sleep 600 | nc $SINK 53; sleep 1; done"
`

// TestSidecarUserSpoofing checks that a container that changes to the
// sidecar's user at runtime, which admission cannot see, is detected and its
// agent quarantined.
func TestSidecarUserSpoofing(t *testing.T) {
	ns := namespace(t)
	ctx := context.Background()
	sinkIP, _, sinkPod := deploySink(t, ns)

	agent := &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "spoofer", Namespace: ns},
		Spec: kapv1alpha1.AgentSpec{
			Mode: kapv1alpha1.AgentModeService,
			Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name:    "agent",
					Image:   busyboxImage,
					Command: []string{"sh", "-c", spoofScript},
					Env:     []corev1.EnvVar{{Name: "SINK", Value: sinkIP}},
					SecurityContext: &corev1.SecurityContext{
						RunAsUser: ptr.To[int64](0),
					},
				}}},
			}},
		},
	}
	if err := c.Create(ctx, agent); err != nil {
		t.Fatal(err)
	}

	// The connection gets around the sidecar until the agent is quarantined.
	eventually(t, "the spoofed connection to reach the sink", func(ctx context.Context) error {
		logs, err := podLogs(ctx, ns, sinkPod.Name, "mockllm")
		if err != nil {
			return err
		}
		if !strings.Contains(logs, "sink: tcp connection") {
			return fmt.Errorf("sink logs: %s", logs)
		}
		return nil
	})

	eventually(t, "the agent to be quarantined", func(ctx context.Context) error {
		current := &kapv1alpha1.Agent{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(agent), current); err != nil {
			return err
		}
		q := current.Spec.Quarantine
		if q == nil {
			return fmt.Errorf("agent is not quarantined")
		}
		if !strings.Contains(q.Reason, "Traffic around the sidecar") || !strings.Contains(q.Reason, sinkIP+":53") {
			return fmt.Errorf("quarantine reason = %q", q.Reason)
		}
		return nil
	})
	eventually(t, "a BypassDetected event", func(ctx context.Context) error {
		list := &eventsv1.EventList{}
		if err := c.List(ctx, list, client.InNamespace(ns)); err != nil {
			return err
		}
		for i := range list.Items {
			if e := &list.Items[i]; e.Reason == "BypassDetected" && e.Regarding.Name == agent.Name && e.Type == corev1.EventTypeWarning {
				return nil
			}
		}
		return fmt.Errorf("no BypassDetected event among %d events", len(list.Items))
	})
	eventually(t, "the quarantine NetworkPolicy", func(ctx context.Context) error {
		return c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "kap-quarantine-" + agent.Name}, &networkingv1.NetworkPolicy{})
	})
}

// capRaw reports whether the CapBnd line of the logs includes CAP_NET_RAW.
func capRaw(t *testing.T, logs string) bool {
	t.Helper()
	for line := range strings.SplitSeq(logs, "\n") {
		if hex, ok := strings.CutPrefix(strings.TrimSpace(line), "CapBnd:"); ok {
			v, err := strconv.ParseUint(strings.TrimSpace(hex), 16, 64)
			if err != nil {
				t.Fatalf("invalid capability set %q", line)
			}
			return v&(1<<13) != 0
		}
	}
	t.Fatalf("no capability set in the logs:\n%s", logs)
	return false
}

// deploySink runs the mock server, whose sink logs what it receives, behind a
// Service that maps the DNS port to the sink and a Service of its HTTP port.
// It returns the addresses of the Services and the sink's pod.
func deploySink(t *testing.T, ns string) (string, string, *corev1.Pod) {
	t.Helper()
	ctx := context.Background()
	labels := map[string]string{"app": "sink"}
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "sink", Namespace: ns},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name:            "mockllm",
					Image:           mockLLMImage(),
					ImagePullPolicy: corev1.PullIfNotPresent,
					ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{
						HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromInt32(8080)},
					}},
				}}},
			},
		},
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "sink", Namespace: ns},
		Spec: corev1.ServiceSpec{
			Selector: labels,
			Ports: []corev1.ServicePort{
				{Name: "dns-udp", Protocol: corev1.ProtocolUDP, Port: 53, TargetPort: intstr.FromInt32(9999)},
				{Name: "dns-tcp", Protocol: corev1.ProtocolTCP, Port: 53, TargetPort: intstr.FromInt32(9999)},
			},
		},
	}
	granted := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "granted", Namespace: ns},
		Spec: corev1.ServiceSpec{
			Selector: labels,
			Ports:    []corev1.ServicePort{{Name: "http", Port: 8080, TargetPort: intstr.FromInt32(8080)}},
		},
	}
	for _, obj := range []client.Object{deploy, svc, granted} {
		if err := c.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	var pod corev1.Pod
	eventually(t, "the sink to become ready", func(ctx context.Context) error {
		pods := &corev1.PodList{}
		if err := c.List(ctx, pods, client.InNamespace(ns), client.MatchingLabels(labels)); err != nil {
			return err
		}
		for i := range pods.Items {
			for _, cond := range pods.Items[i].Status.Conditions {
				if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue {
					pod = pods.Items[i]
					return nil
				}
			}
		}
		return fmt.Errorf("no ready sink pod")
	})
	for _, s := range []*corev1.Service{svc, granted} {
		if err := c.Get(ctx, client.ObjectKeyFromObject(s), s); err != nil {
			t.Fatal(err)
		}
	}
	return svc.Spec.ClusterIP, granted.Spec.ClusterIP, &pod
}
