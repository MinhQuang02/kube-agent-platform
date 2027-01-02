//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
)

const (
	curlImage   = "curlimages/curl:8.17.0"
	providerKey = "sk-e2e-provider-key"
)

func mockLLMImage() string {
	if img := os.Getenv("MOCKLLM_IMG"); img != "" {
		return img
	}
	return "ghcr.io/minhquang02/kap-mockllm:e2e"
}

// deployMockLLM runs an OpenAI-compatible server that only accepts the
// provider key, with additional environment variables, and returns its base
// URL.
func deployMockLLM(t *testing.T, ns string, env ...corev1.EnvVar) string {
	t.Helper()
	ctx := context.Background()
	labels := map[string]string{"app": "mockllm"}
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "mockllm", Namespace: ns},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name:            "mockllm",
					Image:           mockLLMImage(),
					ImagePullPolicy: corev1.PullIfNotPresent,
					Env:             append([]corev1.EnvVar{{Name: "EXPECTED_API_KEY", Value: providerKey}}, env...),
					Ports:           []corev1.ContainerPort{{ContainerPort: 8080}},
					ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{
						HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromInt32(8080)},
					}},
				}}},
			},
		},
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "mockllm", Namespace: ns},
		Spec: corev1.ServiceSpec{
			Selector: labels,
			Ports:    []corev1.ServicePort{{Port: 8080, TargetPort: intstr.FromInt32(8080)}},
		},
	}
	for _, obj := range []client.Object{deploy, svc} {
		if err := c.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "mock model server to become available", func(ctx context.Context) error {
		d := &appsv1.Deployment{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(deploy), d); err != nil {
			return err
		}
		if d.Status.AvailableReplicas != 1 {
			return fmt.Errorf("available replicas = %d", d.Status.AvailableReplicas)
		}
		return nil
	})
	return fmt.Sprintf("http://mockllm.%s.svc:8080/v1", ns)
}

func podLogs(ctx context.Context, ns, pod, container string) (string, error) {
	stream, err := clientset.CoreV1().Pods(ns).GetLogs(pod, &corev1.PodLogOptions{Container: container}).Stream(ctx)
	if err != nil {
		return "", err
	}
	defer stream.Close()
	b, err := io.ReadAll(stream)
	return string(b), err
}

// agentScript calls the model through the sidecar, attempts egress to a host
// that is not granted, and checks that the provider key is not visible.
const agentScript = `
set -u
echo "base url: $OPENAI_BASE_URL"
curl -sS -f -X POST "$OPENAI_BASE_URL/chat/completions" -H 'Content-Type: application/json' \
  -d '{"model":"mock-1","messages":[{"role":"user","content":"hello"}]}' || exit 10
echo
if curl -sS -m 10 -o /dev/null https://example.com; then echo "EGRESS-ALLOWED"; exit 11; fi
echo "EGRESS-DENIED"
if env | grep -q "` + providerKey + `"; then echo "KEY-VISIBLE"; exit 12; fi
echo "DONE"
`

func TestDataPlane(t *testing.T) {
	ns := namespace(t)
	ctx := context.Background()
	baseURL := deployMockLLM(t, ns)

	objs := []client.Object{
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "mock-llm", Namespace: ns},
			StringData: map[string]string{"api-key": providerKey},
		},
		&kapv1beta1.ModelProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "mock", Namespace: ns},
			Spec: kapv1beta1.ModelProviderSpec{
				Type:           kapv1beta1.ProviderTypeOpenAI,
				BaseURL:        baseURL,
				CredentialsRef: &kapv1beta1.SecretKeyReference{Name: "mock-llm", Key: "api-key"},
				Models: []kapv1beta1.ModelDefinition{{
					Name:    "mock-1",
					Pricing: &kapv1beta1.ModelPricing{InputPerMillionTokens: "1.00", OutputPerMillionTokens: "2.00"},
				}},
			},
		},
		&kapv1beta1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "caller", Namespace: ns},
			Spec: kapv1beta1.AgentSpec{
				Mode:   kapv1beta1.AgentModeTask,
				Models: []kapv1beta1.ModelAccess{{Provider: "mock"}},
				Workload: kapv1beta1.AgentWorkload{Template: &corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{container(curlImage, "sh", "-c", agentScript)}},
				}},
			},
		},
	}
	for _, obj := range objs {
		if err := c.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	task := &kapv1beta1.AgentTask{
		ObjectMeta: metav1.ObjectMeta{Name: "call-model", Namespace: ns},
		Spec:       kapv1beta1.AgentTaskSpec{Agent: "caller"},
	}
	if err := c.Create(ctx, task); err != nil {
		t.Fatal(err)
	}

	var pod *corev1.Pod
	eventually(t, "task to finish", func(ctx context.Context) error {
		current := &kapv1beta1.AgentTask{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(task), current); err != nil {
			return err
		}
		if !current.IsFinished() {
			return fmt.Errorf("phase = %q", current.Status.Phase)
		}
		pods := &corev1.PodList{}
		if err := c.List(ctx, pods, client.InNamespace(ns), client.MatchingLabels{kapv1beta1.LabelAgentTask: task.Name}); err != nil {
			return err
		}
		if len(pods.Items) == 0 {
			return fmt.Errorf("task pod not found")
		}
		pod = &pods.Items[0]
		if current.Status.Phase != kapv1beta1.AgentTaskSucceeded {
			logs, _ := podLogs(ctx, ns, pod.Name, "agent")
			sidecarLogs, _ := podLogs(ctx, ns, pod.Name, "kap-sidecar")
			t.Fatalf("task phase %q: %s\nagent logs:\n%s\nsidecar logs:\n%s", current.Status.Phase, current.Status.Message, logs, sidecarLogs)
		}
		return nil
	})

	if pod.Annotations["kap.dev/sidecar"] != "injected" {
		t.Errorf("pod annotations = %v", pod.Annotations)
	}
	agentLogs, err := podLogs(ctx, ns, pod.Name, "agent")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"mock-completion", "EGRESS-DENIED", "DONE"} {
		if !strings.Contains(agentLogs, want) {
			t.Errorf("agent logs lack %q:\n%s", want, agentLogs)
		}
	}
	sidecarLogs, err := podLogs(ctx, ns, pod.Name, "kap-sidecar")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"kind":"ModelCall"`, `"model":"mock-1"`, `"costMicros":22`, `"kind":"Egress"`, `"host":"example.com"`} {
		if !strings.Contains(sidecarLogs, want) {
			t.Errorf("sidecar logs lack %s:\n%s", want, sidecarLogs)
		}
	}
	if strings.Contains(sidecarLogs, providerKey) {
		t.Error("sidecar logs contain the provider key")
	}

	// The sidecar reports its steps to the server, which records the run and
	// exposes the steps as metrics.
	recorded := readRecordedRun(t, ns, "caller", string(pod.UID))
	for _, want := range []string{
		`"name":"` + string(pod.UID) + `"`, `"modelCalls":1`, `"egressConnections":1`, `"denials":1`, `"costMicros":22`,
		`"kind":"ModelCall"`, `"host":"example.com"`, "other namespace: 403",
	} {
		if !strings.Contains(recorded, want) {
			t.Errorf("recorded run lacks %s:\n%s", want, recorded)
		}
	}

	// The server reports the run's usage in the task's status.
	eventually(t, "the task's usage", func(ctx context.Context) error {
		current := &kapv1beta1.AgentTask{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(task), current); err != nil {
			return err
		}
		if u := current.Status.Usage; u == nil || u.Steps != 1 || u.Cost != "0.000022" {
			return fmt.Errorf("usage = %+v", u)
		}
		return nil
	})

	// Users read runs with kubectl through the aggregation layer, whatever
	// their authentication method.
	listRunsWithKubectlClient(t, ns, "caller", string(pod.UID))

	// The recorded steps form the agent's audit chain, which the server
	// signs and exports for verification.
	verifyAuditChain(t, ns, "caller")
	verifyAuditInConsole(t, ns, "caller")

	// The server exports the run as an OpenTelemetry trace.
	verifyTrace(t, "caller", string(pod.UID))

	// The sidecar reports its steps to the server, which exposes them as
	// metrics.
	metrics := scrapeServerMetrics(t, ns)
	for _, want := range []string{
		fmt.Sprintf(`kap_steps_total{agent="caller",decision="allowed",kind="ModelCall",namespace=%q} 1`, ns),
		fmt.Sprintf(`kap_denials_total{agent="caller",kind="Egress",namespace=%q,source="Capability"} 1`, ns),
		fmt.Sprintf(`kap_model_cost_dollars_total{agent="caller",model="mock-1",namespace=%q,provider="mock"} 2.2e-05`, ns),
		fmt.Sprintf(`kap_runs_completed_total{agent="caller",namespace=%q} 1`, ns),
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("server metrics lack %s", want)
		}
	}
}

// bindClusterRole binds a ClusterRole to a new service account in ns,
// cluster-wide if namespaced is false.
func bindClusterRole(t *testing.T, ns, sa, role string, namespaced bool) {
	t.Helper()
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: sa, Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	ref := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role}
	subjects := []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: sa, Namespace: ns}}
	if namespaced {
		if err := c.Create(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: sa, Namespace: ns}, RoleRef: ref, Subjects: subjects}); err != nil {
			t.Fatal(err)
		}
		return
	}
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "kap-e2e-" + sa + "-" + ns}, RoleRef: ref, Subjects: subjects}
	if err := c.Create(ctx, binding); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Delete(context.Background(), binding) })
}

// runScript runs a shell script with curl as the service account sa in ns,
// which is not governed by an agent, until check accepts its output.
func runScript(t *testing.T, ns, sa, what, script string, check func(out string) error) string {
	t.Helper()
	var out string
	eventually(t, what, func(ctx context.Context) error {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("%s-%d", sa, time.Now().UnixNano()), Namespace: ns},
			Spec: corev1.PodSpec{
				ServiceAccountName: sa,
				RestartPolicy:      corev1.RestartPolicyNever,
				Containers: []corev1.Container{container(curlImage, "sh", "-c",
					"TOKEN=$(cat /var/run/secrets/kubernetes.io/serviceaccount/token)\n"+script)},
			},
		}
		if err := c.Create(ctx, pod); err != nil {
			return err
		}
		defer func() { _ = c.Delete(context.Background(), pod) }()
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(interval) {
			if err := c.Get(ctx, client.ObjectKeyFromObject(pod), pod); err != nil {
				return err
			}
			if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
				break
			}
		}
		logs, err := podLogs(ctx, ns, pod.Name, "agent")
		if err != nil {
			return err
		}
		if pod.Status.Phase != corev1.PodSucceeded {
			return fmt.Errorf("script pod %s: %s", pod.Status.Phase, logs)
		}
		out = logs
		return check(logs)
	})
	return out
}

// scrapeServerMetrics reads the server's metrics with a service account that
// is granted the metrics reader role. The server runs two replicas, so the
// metrics of both are collected through their pod IPs.
func scrapeServerMetrics(t *testing.T, ns string) string {
	t.Helper()
	bindClusterRole(t, ns, "scraper", "kap-metrics-reader", false)
	servers := &corev1.PodList{}
	if err := c.List(context.Background(), servers, client.InNamespace("kap-system"),
		client.MatchingLabels{"app.kubernetes.io/component": "server"}); err != nil {
		t.Fatal(err)
	}
	var script strings.Builder
	for i := range servers.Items {
		fmt.Fprintf(&script, "curl -sS -k -f -H \"Authorization: Bearer $TOKEN\" https://%s:9090/metrics || exit 1\n", servers.Items[i].Status.PodIP)
	}
	return runScript(t, ns, "scraper", "server metrics to include the agent's steps", script.String(), func(out string) error {
		if !strings.Contains(out, fmt.Sprintf(`kap_runs_completed_total{agent="caller",namespace=%q}`, ns)) {
			return fmt.Errorf("the run of the agent is not reported yet")
		}
		return nil
	})
}

// recordsAPI is the records API as pods reach it through the Kubernetes API
// server.
const recordsAPI = "https://kubernetes.default.svc/apis/records.kap.dev/v1beta1"

// curlAPI is a curl command that authenticates to the Kubernetes API server
// with the pod's service account token.
const curlAPI = `curl -sS --cacert /var/run/secrets/kubernetes.io/serviceaccount/ca.crt -H "Authorization: Bearer $TOKEN"`

// readRecordedRun reads a run from the records API as a user that holds the
// built-in view role in the namespace.
func readRecordedRun(t *testing.T, ns, agent, runID string) string {
	t.Helper()
	bindClusterRole(t, ns, "viewer", "view", true)
	api := recordsAPI + "/namespaces/" + ns
	script := fmt.Sprintf(`set -e
%[4]s -f "%[1]s/runs?labelSelector=kap.dev/agent%%3D%[2]s"
echo
%[4]s -f "%[1]s/agents/%[2]s/runs/%[3]s"
echo
# Access to another namespace is denied.
code=$(%[4]s -o /dev/null -w '%%{http_code}' "%[5]s/namespaces/kap-system/runs")
echo "other namespace: $code"
`, api, agent, runID, curlAPI, recordsAPI)
	return runScript(t, ns, "viewer", "the run to be recorded", script, func(out string) error {
		if !strings.Contains(out, `"kind":"RunEnded"`) {
			return fmt.Errorf("the run is not recorded completely yet: %s", out)
		}
		return nil
	})
}

// listRunsWithKubectlClient lists the runs of a namespace with the test's
// client, which authenticates like kubectl with the current kubeconfig, in the
// Table format of kubectl get and as a RunList.
func listRunsWithKubectlClient(t *testing.T, ns, agent, runID string) {
	t.Helper()
	ctx := context.Background()
	path := recordsAPI[len("https://kubernetes.default.svc"):] + "/namespaces/" + ns + "/runs"
	rest := clientset.Discovery().RESTClient()
	raw, err := rest.Get().AbsPath(path).Param("limit", "500").
		SetHeader("Accept", "application/json;as=Table;v=v1;g=meta.k8s.io,application/json").DoRaw(ctx)
	if err != nil {
		t.Fatalf("listing runs as a table: %v", err)
	}
	table := &metav1.Table{}
	if err := json.Unmarshal(raw, table); err != nil || len(table.Rows) != 1 {
		t.Fatalf("table = %s, %v", raw, err)
	}
	if cells := table.Rows[0].Cells; cells[0] != runID || cells[1] != agent || cells[2] != "Ended" {
		t.Errorf("table row = %v", cells)
	}

	raw, err = rest.Get().AbsPath(path + "/" + runID).DoRaw(ctx)
	if err != nil {
		t.Fatalf("reading the run: %v", err)
	}
	run := &recordsv1beta1.Run{}
	if err := json.Unmarshal(raw, run); err != nil || run.Agent != agent || run.Summary.ModelCalls != 1 {
		t.Errorf("run = %s, %v", raw, err)
	}

	// The fleet inventory summarizes the agent with its recorded activity.
	raw, err = rest.Get().AbsPath(recordsAPI[len("https://kubernetes.default.svc"):] + "/namespaces/" + ns + "/agentsummaries/" + agent).DoRaw(ctx)
	if err != nil {
		t.Fatalf("reading the agent summary: %v", err)
	}
	summary := &recordsv1beta1.AgentSummary{}
	if err := json.Unmarshal(raw, summary); err != nil || summary.Mode != "Task" || summary.State != recordsv1beta1.StateActive ||
		summary.Last24Hours == nil || summary.Last24Hours.ModelCalls != 1 || summary.Last24Hours.RunsEnded != 1 ||
		summary.LastActivityTime == nil {
		t.Errorf("agent summary = %s, %v", raw, err)
	}

	// The same activity is listed in the hour in which it was recorded.
	raw, err = rest.Get().AbsPath(recordsAPI[len("https://kubernetes.default.svc"):]+"/namespaces/"+ns+"/activityintervals").
		Param("labelSelector", "kap.dev/agent="+agent).DoRaw(ctx)
	if err != nil {
		t.Fatalf("listing activity: %v", err)
	}
	intervals := &recordsv1beta1.ActivityIntervalList{}
	if err := json.Unmarshal(raw, intervals); err != nil {
		t.Fatalf("activity = %s, %v", raw, err)
	}
	modelCalls := int64(0)
	for i := range intervals.Items {
		modelCalls += intervals.Items[i].Activity.ModelCalls
	}
	if modelCalls != 1 {
		t.Errorf("activity = %s, want one model call", raw)
	}

	// The access graph compares the agent's grants with its recorded use: the
	// model call is covered by the model grant and the egress connection was
	// denied without a grant.
	raw, err = rest.Get().AbsPath(recordsAPI[len("https://kubernetes.default.svc"):]+"/namespaces/"+ns+"/agentaccesses").
		Param("fieldSelector", "uses.model=mock/mock-1").DoRaw(ctx)
	if err != nil {
		t.Fatalf("listing access graphs: %v", err)
	}
	graphs := &recordsv1beta1.AgentAccessList{}
	if err := json.Unmarshal(raw, graphs); err != nil || len(graphs.Items) != 1 || graphs.Items[0].Name != agent {
		t.Fatalf("access graphs = %s, %v", raw, err)
	}
	graph := graphs.Items[0]
	denied := false
	for _, f := range graph.Findings {
		denied = denied || (f.Type == recordsv1beta1.FindingDeniedAccess && f.Target == "example.com")
	}
	if len(graph.Models) == 0 || graph.Models[0].Allowed != 1 || !denied {
		t.Errorf("access graph = %s", raw)
	}

	// The denied requests of the namespace include the egress connection.
	raw, err = rest.Get().AbsPath(recordsAPI[len("https://kubernetes.default.svc"):]+"/namespaces/"+ns+"/steps").
		Param("fieldSelector", "step.decision.allowed=false").DoRaw(ctx)
	if err != nil {
		t.Fatalf("listing denied steps: %v", err)
	}
	steps := &recordsv1beta1.StepList{}
	if err := json.Unmarshal(raw, steps); err != nil || len(steps.Items) == 0 {
		t.Fatalf("denied steps = %s, %v", raw, err)
	}
	egress := false
	for i := range steps.Items {
		item := &steps.Items[i]
		if item.Step.Decision.Allowed {
			t.Errorf("allowed step among denied steps: %+v", item)
		}
		egress = egress || (item.Labels[recordsv1beta1.AgentLabel] == agent && item.Step.Kind == "Egress" && item.Step.Host == "example.com")
	}
	if !egress {
		t.Errorf("the denied egress connection is not listed: %s", raw)
	}

	// Both versions of the API are registered for discovery, as kubectl api-resources
	// shows, and serve the same runs.
	for _, version := range []string{recordsv1beta1.GroupVersion.Version, "v1alpha1"} {
		gv := recordsv1beta1.GroupVersion.Group + "/" + version
		resources, err := clientset.Discovery().ServerResourcesForGroupVersion(gv)
		if err != nil || len(resources.APIResources) == 0 || resources.APIResources[0].Name != "runs" {
			t.Errorf("discovery of %s = %+v, %v", gv, resources, err)
		}
		raw, err := rest.Get().AbsPath("/apis/" + gv + "/namespaces/" + ns + "/runs/" + runID).DoRaw(ctx)
		if err != nil {
			t.Errorf("reading the run in %s: %v", gv, err)
			continue
		}
		run := &recordsv1beta1.Run{}
		if err := json.Unmarshal(raw, run); err != nil || run.APIVersion != gv || run.Name != runID {
			t.Errorf("run in %s = %s, %v", gv, raw, err)
		}
	}
}

// receivedSpan is a span as the OTLP receiver of the mock server logs it.
type receivedSpan struct {
	Name         string            `json:"otlpSpan"`
	Service      string            `json:"service"`
	TraceID      string            `json:"traceId"`
	SpanID       string            `json:"spanId"`
	ParentSpanID string            `json:"parentSpanId"`
	Status       string            `json:"status"`
	Attributes   map[string]string `json:"attributes"`
}

// verifyTrace checks the spans of a run that the OTLP receiver named by
// KAP_E2E_OTLP_RECEIVER (namespace/deployment) received.
func verifyTrace(t *testing.T, agent, runID string) {
	t.Helper()
	receiver := os.Getenv("KAP_E2E_OTLP_RECEIVER")
	if receiver == "" {
		t.Log("KAP_E2E_OTLP_RECEIVER is not set; not checking trace export")
		return
	}
	ns, name, _ := strings.Cut(receiver, "/")
	var spans map[string]receivedSpan
	eventually(t, "the run to be exported as a trace", func(ctx context.Context) error {
		pods := &corev1.PodList{}
		if err := c.List(ctx, pods, client.InNamespace(ns), client.MatchingLabels{"app": name}); err != nil {
			return err
		}
		spans = map[string]receivedSpan{}
		for i := range pods.Items {
			logs, err := podLogs(ctx, ns, pods.Items[i].Name, "")
			if err != nil {
				return err
			}
			for _, line := range strings.Split(logs, "\n") {
				var s receivedSpan
				if json.Unmarshal([]byte(line), &s) == nil && s.Attributes["kap.run.id"] == runID {
					spans[s.Name] = s
				}
			}
		}
		if _, ok := spans["invoke_agent "+agent]; !ok || len(spans) < 3 {
			return fmt.Errorf("received spans %v", spans)
		}
		return nil
	})
	root, chat, connect := spans["invoke_agent "+agent], spans["chat mock-1"], spans["connect example.com"]
	if root.Service != agent || root.Attributes["gen_ai.operation.name"] != "invoke_agent" || root.Attributes["kap.run.tokens"] != "17" {
		t.Errorf("run span = %+v", root)
	}
	if chat.TraceID != root.TraceID || chat.ParentSpanID != root.SpanID || chat.Attributes["gen_ai.usage.input_tokens"] != "12" ||
		chat.Attributes["gen_ai.provider.name"] != "mock" || chat.Status != "STATUS_CODE_UNSET" {
		t.Errorf("chat span = %+v", chat)
	}
	if connect.TraceID != root.TraceID || connect.Status != "STATUS_CODE_ERROR" || connect.Attributes["kap.decision.source"] != "Capability" {
		t.Errorf("connect span = %+v", connect)
	}
}

// verifyAuditChain exports the audit chain of an agent as a user that holds
// the built-in admin role in the namespace, once a checkpoint covers it, and
// verifies it with the published public keys.
func verifyAuditChain(t *testing.T, ns, agent string) {
	t.Helper()
	bindClusterRole(t, ns, "auditor", "admin", true)
	url := recordsAPI + "/namespaces/" + ns + "/agents/" + agent + "/audit"
	script := fmt.Sprintf("set -e\n%s -f %q\n", curlAPI, url)
	var export recordsv1beta1.AuditChain
	runScript(t, ns, "auditor", "a checkpoint to cover the audit chain", script, func(out string) error {
		export.Records, export.Checkpoints = nil, nil
		if err := json.Unmarshal([]byte(out), &export); err != nil {
			return fmt.Errorf("decoding the export: %w: %s", err, out)
		}
		if len(export.Records) == 0 || len(export.Checkpoints) == 0 ||
			export.Checkpoints[len(export.Checkpoints)-1].Seq < export.Records[len(export.Records)-1].Seq {
			return fmt.Errorf("%d records, %d checkpoints", len(export.Records), len(export.Checkpoints))
		}
		return nil
	})

	cm := &corev1.ConfigMap{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "kap-system", Name: certs.AuditPublicKeysConfigMapName}, cm); err != nil {
		t.Fatal(err)
	}
	keys, err := certs.ParseAuditPublicKeys(cm.Data)
	if err != nil {
		t.Fatal(err)
	}
	report := audit.Verify(export.Records, export.Checkpoints, audit.VerifyOptions{
		Namespace: ns, Agent: agent, Keys: keys, RetainedSince: export.RetainedSince,
	})
	if !report.OK() || report.FirstSeq != 1 || report.AttestedSeq != report.LastSeq {
		t.Errorf("audit chain does not verify: %+v", report)
	}

	// The built-in view role does not grant exporting audit chains.
	runScript(t, ns, "viewer", "the audit export to be denied to viewers",
		fmt.Sprintf(`%s -o /dev/null -w '%%{http_code}' %q`, curlAPI, url),
		func(out string) error {
			if strings.TrimSpace(out) != "403" {
				return fmt.Errorf("status %s", out)
			}
			return nil
		})
}

// consoleURL is the web console's Service in the platform namespace.
const consoleURL = "http://kap-console.kap-system.svc"

// verifyAuditInConsole signs in to the web console with the token of the
// auditor service account that verifyAuditChain creates, lists the namespace's
// agents through it and verifies the agent's audit chain. The session cookie
// is secure, which curl does not send over plain HTTP, so it is passed as a
// header.
func verifyAuditInConsole(t *testing.T, ns, agent string) {
	t.Helper()
	script := fmt.Sprintf(`set -e
C=%[1]s
H="X-KAP-Console: 1"
curl -sS -o /dev/null -w '%%{http_code}\n' -d '{}' "$C/api/session"
curl -sS -f -D /tmp/headers -o /dev/null -H "$H" -H 'Content-Type: application/json' \
  -d "{\"token\":\"$TOKEN\"}" "$C/api/session"
COOKIE=$(grep -i '^set-cookie: kap_console_session=' /tmp/headers | sed 's/^[^:]*: //; s/;.*//')
curl -sS -f -H "$H" -H "Cookie: $COOKIE" "$C/api/k8s/apis/records.kap.dev/v1beta1/namespaces/%[2]s/agentsummaries" | grep -c '"name":"%[3]s"'
curl -sS -f -H "$H" -H "Cookie: $COOKIE" "$C/api/audit/verify?namespace=%[2]s&agent=%[3]s"
`, consoleURL, ns, agent)
	runScript(t, ns, "auditor", "the console to verify the audit chain", script, func(out string) error {
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) < 3 {
			return fmt.Errorf("unexpected output: %s", out)
		}
		// A request without the console's header is rejected.
		if lines[0] != "403" {
			return fmt.Errorf("request without the console header: status %s", lines[0])
		}
		if lines[1] == "0" {
			return fmt.Errorf("agent %s not listed", agent)
		}
		var report audit.Report
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &report); err != nil {
			return fmt.Errorf("decoding the report: %w: %s", err, out)
		}
		if !report.OK() || report.Records == 0 || report.AttestedSeq != report.LastSeq {
			return fmt.Errorf("report: %+v", report)
		}
		return nil
	})
}

func TestAdmissionRejectsBypass(t *testing.T) {
	ns := namespace(t)
	ctx := context.Background()
	agent := &kapv1beta1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "guarded", Namespace: ns},
		Spec: kapv1beta1.AgentSpec{
			Mode: kapv1beta1.AgentModeTask,
			Workload: kapv1beta1.AgentWorkload{Template: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{container(busyboxImage, "true")}},
			}},
		},
	}
	if err := c.Create(ctx, agent); err != nil {
		t.Fatal(err)
	}

	bypass := container(busyboxImage, "sleep", "60")
	bypass.SecurityContext.Capabilities.Add = []corev1.Capability{"NET_ADMIN"}
	bypass.SecurityContext.AllowPrivilegeEscalation = ptr.To(false)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "bypass", Namespace: ns, Labels: map[string]string{kapv1beta1.LabelAgent: "guarded"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{bypass}},
	}
	err := c.Create(ctx, pod)
	if err == nil || !strings.Contains(err.Error(), "NET_ADMIN") {
		t.Errorf("pod with NET_ADMIN admitted or rejected for another reason: %v", err)
	}

	orphan := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "orphan", Namespace: ns, Labels: map[string]string{kapv1beta1.LabelAgent: "absent"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{container(busyboxImage, "true")}},
	}
	if err := c.Create(ctx, orphan); err == nil {
		t.Error("pod labeled for a missing agent was admitted")
	}
}
