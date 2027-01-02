//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// callFunctions are shell functions for agent scripts. tool and model call
// the mock tool and model servers through the sidecar in a named run, and
// print a line "RESULT <label> status=<status> code=<X-Kap-Error> isError=<bool> t=<unix time>".
const callFunctions = `
set -u
report() {
  status=$(sed -n '1s/^HTTP\/[0-9.]* \([0-9]*\).*/\1/p' /tmp/headers)
  code=$(tr -d '\r' < /tmp/headers | sed -n 's/^[Xx]-[Kk]ap-[Ee]rror: //p')
  if grep -q '"isError":true' /tmp/out; then err=true; else err=false; fi
  echo "RESULT $1 status=$status code=${code:-none} isError=$err t=$(date +%s)"
}
tool() { # label run tool arguments
  curl -sS -o /tmp/out -D /tmp/headers -X POST "$KAP_MCP_MOCK_TOOLS_URL" -H "X-Kap-Run-Id: $2" \
    -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
    -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"$3\",\"arguments\":$4}}"
  report "$1"
}
model() { # label run model
  curl -sS -o /tmp/out -D /tmp/headers -X POST "$OPENAI_BASE_URL/chat/completions" -H "X-Kap-Run-Id: $2" \
    -H 'Content-Type: application/json' -d "{\"model\":\"$3\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}"
  report "$1"
}
list() { # label run
  curl -sS -o /tmp/out -X POST "$KAP_MCP_MOCK_TOOLS_URL" -H "X-Kap-Run-Id: $2" \
    -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
    -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
  echo "LIST $1 $(cat /tmp/out)"
}
`

// callResult is a RESULT line of an agent script.
type callResult struct {
	status  int
	code    string
	isError bool
	time    time.Time
}

func (r callResult) allowed() bool { return r.status == 200 && r.code == "none" && !r.isError }

func parseResults(t *testing.T, logs string) map[string]callResult {
	t.Helper()
	results := map[string]callResult{}
	sc := bufio.NewScanner(strings.NewReader(logs))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) != 6 || fields[0] != "RESULT" {
			continue
		}
		var r callResult
		for _, f := range fields[2:] {
			k, v, _ := strings.Cut(f, "=")
			switch k {
			case "status":
				r.status, _ = strconv.Atoi(v)
			case "code":
				r.code = v
			case "isError":
				r.isError = v == "true"
			case "t":
				sec, _ := strconv.ParseInt(v, 10, 64)
				r.time = time.Unix(sec, 0)
			}
		}
		results[fields[1]] = r
	}
	return results
}

// governedMocks creates the mock model provider, with model mock-1, and the
// mock tool server in a namespace, with additional environment variables of
// the mock.
func governedMocks(t *testing.T, ns string, env ...corev1.EnvVar) {
	t.Helper()
	baseURL := deployMockLLM(t, ns, env...)
	for _, obj := range []client.Object{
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
				Models:         []kapv1beta1.ModelDefinition{{Name: "mock-1"}, {Name: "mock-2"}},
			},
		},
		&kapv1beta1.ToolServer{
			ObjectMeta: metav1.ObjectMeta{Name: "mock-tools", Namespace: ns},
			Spec:       kapv1beta1.ToolServerSpec{URL: fmt.Sprintf("http://mockllm.%s.svc:8080/mcp", ns)},
		},
	} {
		if err := c.Create(context.Background(), obj); err != nil {
			t.Fatal(err)
		}
	}
}

// runTask creates a task agent that runs a script with the call functions,
// runs it once and returns the task's pod and the script's results.
func runTask(t *testing.T, ns string, agent *kapv1beta1.Agent, script string) (*corev1.Pod, map[string]callResult, string) {
	t.Helper()
	agent.Namespace = ns
	agent.Spec.Mode = kapv1beta1.AgentModeTask
	agent.Spec.Workload = kapv1beta1.AgentWorkload{Template: &corev1.PodTemplateSpec{
		Spec: corev1.PodSpec{Containers: []corev1.Container{container(curlImage, "sh", "-c", callFunctions+script+"\necho DONE\n")}},
	}}
	if err := c.Create(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	task := &kapv1beta1.AgentTask{
		ObjectMeta: metav1.ObjectMeta{Name: agent.Name, Namespace: ns},
		Spec:       kapv1beta1.AgentTaskSpec{Agent: agent.Name},
	}
	if err := c.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	pod := waitForTask(t, ns, task.Name)
	logs, err := podLogs(context.Background(), ns, pod.Name, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs, "DONE") {
		t.Fatalf("the script did not finish:\n%s", logs)
	}
	return pod, parseResults(t, logs), logs
}

// recordedSteps waits until a run has at least n recorded steps and returns
// them.
func recordedSteps(t *testing.T, ns, runID string, n int) []event.Step {
	t.Helper()
	rest := clientset.Discovery().RESTClient()
	var steps []event.Step
	eventually(t, fmt.Sprintf("%d steps of run %s to be recorded", n, runID), func(ctx context.Context) error {
		raw, err := rest.Get().AbsPath("/apis/records.kap.dev/v1beta1/namespaces/"+ns+"/steps").
			Param("fieldSelector", "step.runID="+runID).DoRaw(ctx)
		if err != nil {
			return err
		}
		list := &recordsv1beta1.StepList{}
		if err := json.Unmarshal(raw, list); err != nil {
			return err
		}
		if len(list.Items) < n {
			return fmt.Errorf("%d steps recorded", len(list.Items))
		}
		steps = steps[:0]
		for i := range list.Items {
			steps = append(steps, list.Items[i].Step)
		}
		return nil
	})
	return steps
}

// findStep returns the step that matches, or fails the test.
func findStep(t *testing.T, steps []event.Step, what string, match func(*event.Step) bool) *event.Step {
	t.Helper()
	for i := range steps {
		if match(&steps[i]) {
			return &steps[i]
		}
	}
	t.Fatalf("no recorded step of %s among %+v", what, steps)
	return nil
}

// TestGuardrails checks model and tool grants and guardrails with argument
// conditions, in Enforce and DryRun mode, and their records.
func TestGuardrails(t *testing.T) {
	ns := namespace(t)
	governedMocks(t, ns)
	ctx := context.Background()
	policies := []*kapv1beta1.AgentPolicy{{
		ObjectMeta: metav1.ObjectMeta{Name: "issues", Namespace: ns},
		Spec: kapv1beta1.AgentPolicySpec{
			AgentSelector: metav1.LabelSelector{MatchLabels: map[string]string{"guardrails": "on"}},
			Rules: []kapv1beta1.PolicyRule{{
				Name: "ops-only", Action: kapv1beta1.RuleActionDeny,
				Match:   kapv1beta1.RuleMatch{Tools: []string{"mock-tools/create_issue"}},
				When:    `request.tool.arguments.project != "OPS"`,
				Message: "Issues may only be created in the OPS project.",
			}},
		},
	}, {
		ObjectMeta: metav1.ObjectMeta{Name: "shadow", Namespace: ns},
		Spec: kapv1beta1.AgentPolicySpec{
			AgentSelector: metav1.LabelSelector{MatchLabels: map[string]string{"guardrails": "on"}},
			Mode:          kapv1beta1.PolicyModeDryRun,
			Rules: []kapv1beta1.PolicyRule{{
				Name: "no-notes", Action: kapv1beta1.RuleActionDeny,
				Match: kapv1beta1.RuleMatch{Tools: []string{"mock-tools/echo"}},
				When:  `has(request.tool.arguments.note)`,
			}},
		},
	}}
	for _, p := range policies {
		if err := c.Create(ctx, p); err != nil {
			t.Fatal(err)
		}
	}

	agent := &kapv1beta1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "guarded", Labels: map[string]string{"guardrails": "on"}},
		Spec: kapv1beta1.AgentSpec{
			Models: []kapv1beta1.ModelAccess{{Provider: "mock", Allow: []string{"mock-1"}}},
			Tools:  []kapv1beta1.ToolAccess{{Server: "mock-tools", Allow: []string{"echo", "create_issue", "whoami"}}},
			// Simulated policies need the arguments of the calls.
			Observability: &kapv1beta1.ObservabilitySpec{PayloadCapture: kapv1beta1.PayloadCaptureFull, RedactPatterns: []string{`\bemp-\d+\b`}},
		},
	}
	_, results, logs := runTask(t, ns, agent, `
list tools guard
model model-granted guard mock-1
model model-not-granted guard mock-2
tool issue-ops guard create_issue '{"project":"OPS"}'
tool issue-hr guard create_issue '{"project":"HR"}'
tool delete-repo guard delete_repo '{"name":"prod"}'
tool echo-note guard echo '{"note":"hi","author":"by emp-17","password":"x"}'
tool unstorable guard 'x\u0000' '{"y":"\u0000"}'
`)

	// The tool list is filtered to the granted tools.
	if !strings.Contains(logs, `"name":"create_issue"`) || strings.Contains(logs, `"name":"delete_repo"`) {
		t.Errorf("tools/list was not filtered:\n%s", logs)
	}
	want := map[string]callResult{
		"model-granted":     {status: 200, code: "none"},
		"model-not-granted": {status: 403, code: "kap_denied"},
		"issue-ops":         {status: 200, code: "none"},
		"issue-hr":          {status: 200, code: "kap_denied", isError: true},
		"delete-repo":       {status: 200, code: "kap_denied", isError: true},
		"echo-note":         {status: 200, code: "none"},
		"unstorable":        {status: 200, code: "kap_denied", isError: true},
	}
	for label, w := range want {
		got, ok := results[label]
		if !ok || got.status != w.status || got.code != w.code || got.isError != w.isError {
			t.Errorf("%s = %+v, want %+v\n%s", label, got, w, logs)
		}
	}

	// Every decision is recorded with its source.
	steps := recordedSteps(t, ns, "guard", 7)
	model := func(name string) func(*event.Step) bool {
		return func(s *event.Step) bool { return s.Kind == event.KindModelCall && s.Model == name }
	}
	tool := func(name string, allowed bool) func(*event.Step) bool {
		return func(s *event.Step) bool {
			return s.Kind == event.KindToolCall && s.Tool == name && s.Decision.Allowed == allowed
		}
	}
	if d := findStep(t, steps, "the granted model", model("mock-1")).Decision; !d.Allowed {
		t.Errorf("granted model decision = %+v", d)
	}
	if d := findStep(t, steps, "the model not granted", model("mock-2")).Decision; d.Allowed || d.Source != policy.SourceCapability {
		t.Errorf("model not granted decision = %+v", d)
	}
	findStep(t, steps, "the issue in OPS", tool("create_issue", true))
	if d := findStep(t, steps, "the issue in HR", tool("create_issue", false)).Decision; d.Source != policy.SourcePolicy ||
		d.Rule != "ops-only" || !strings.Contains(d.Policy, "issues") || !strings.Contains(d.Reason, "OPS project") {
		t.Errorf("guardrail decision = %+v", d)
	}
	if d := findStep(t, steps, "the tool not granted", tool("delete_repo", false)).Decision; d.Source != policy.SourceCapability {
		t.Errorf("ungranted tool decision = %+v", d)
	}
	// The database does not store NUL characters. They must not keep the call, and
	// those that are sent with it, out of the records.
	findStep(t, steps, "the tool with a NUL character in its name", tool("x\ufffd", false))
	echo := findStep(t, steps, "the call matching a dry-run rule", tool("echo", true))
	dryRun := false
	for _, m := range echo.Decision.Matches {
		dryRun = dryRun || (m.Rule == "no-notes" && m.DryRun)
	}
	if !dryRun {
		t.Errorf("dry-run decision = %+v", echo.Decision)
	}
	// Credentials and what the agent's patterns match are not recorded.
	var args map[string]string
	if err := json.Unmarshal(echo.Request, &args); err != nil || args["password"] != "[REDACTED]" || args["author"] != "by [REDACTED]" {
		t.Errorf("recorded arguments = %s, %v", echo.Request, err)
	}

	// Simulations tell what the policies would have done to these requests: the granted
	// model call and the three granted tool calls.
	enforced := simulate(t, ns, policies[1])
	if want := (recordsv1beta1.SimulationCounts{Evaluated: 4, Denied: 1}); enforced.SimulationCounts != want ||
		len(enforced.Examples) != 1 || enforced.Examples[0].Target != "mock-tools/echo" || enforced.Examples[0].Rule != "no-notes" {
		t.Errorf("simulation of the dry-run policy = %+v, want %+v", enforced, want)
	}
	changed := policies[0].DeepCopy()
	changed.Spec.Rules[0].When = `request.tool.arguments.project != "HR"`
	if got, want := simulate(t, ns, changed), (recordsv1beta1.SimulationCounts{Evaluated: 4, Denied: 1, Allowed: 1}); got.SimulationCounts != want {
		t.Errorf("simulation of the changed policy = %+v, want %+v", got, want)
	}
}

// simulate evaluates a policy against the requests of the last hour.
func simulate(t *testing.T, ns string, p *kapv1beta1.AgentPolicy) *recordsv1beta1.PolicySimulationStatus {
	t.Helper()
	body, err := json.Marshal(recordsv1beta1.PolicySimulation{Spec: recordsv1beta1.PolicySimulationSpec{
		PolicyName: p.Name, Policy: p.Spec, Period: &metav1.Duration{Duration: time.Hour}}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := clientset.Discovery().RESTClient().Post().AbsPath("/apis/records.kap.dev/v1beta1/namespaces/"+ns+"/policysimulations").
		SetHeader("Content-Type", "application/json").Body(body).DoRaw(context.Background())
	if err != nil {
		t.Fatalf("simulating policy %s: %v: %s", p.Name, err, raw)
	}
	sim := &recordsv1beta1.PolicySimulation{}
	if err := json.Unmarshal(raw, sim); err != nil || sim.Status == nil {
		t.Fatalf("simulation = %s, %v", raw, err)
	}
	return sim.Status
}

// TestRunLimits checks that repeated identical calls are detected as a loop,
// and that the tool calls of a task are limited across the runs that it names.
func TestRunLimits(t *testing.T) {
	ns := namespace(t)
	governedMocks(t, ns)
	agent := &kapv1beta1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "limited"},
		Spec: kapv1beta1.AgentSpec{
			Tools: []kapv1beta1.ToolAccess{{Server: "mock-tools"}},
			Limits: &kapv1beta1.RunLimits{
				MaxToolCalls:  ptr.To[int32](4),
				LoopDetection: &kapv1beta1.LoopDetection{MaxIdenticalToolCalls: 2},
			},
		},
	}
	_, results, logs := runTask(t, ns, agent, `
for i in 1 2 3; do tool "loop-$i" loop-run echo '{"same":true}'; done
for i in 1 2 3; do tool "limit-$i" limit-run echo "{\"i\":$i}"; done
`)
	for _, label := range []string{"loop-1", "loop-2", "limit-1", "limit-2"} {
		if r := results[label]; !r.allowed() {
			t.Errorf("%s = %+v\n%s", label, r, logs)
		}
	}
	for _, label := range []string{"loop-3", "limit-3"} {
		if r := results[label]; r.code != "kap_run_limit_exceeded" || !r.isError {
			t.Errorf("%s = %+v, want a limit denial\n%s", label, r, logs)
		}
	}
	denied := func(s *event.Step) bool { return !s.Decision.Allowed }
	if d := findStep(t, recordedSteps(t, ns, "limit-run", 3), "the call over the limit", denied).Decision; d.Source != policy.SourceLimit ||
		d.Limit != "maxToolCalls" {
		t.Errorf("limit decision = %+v", d)
	}
	if d := findStep(t, recordedSteps(t, ns, "loop-run", 3), "the repeated call", denied).Decision; d.Source != policy.SourceLimit ||
		d.Limit != "loopDetection" {
		t.Errorf("loop decision = %+v", d)
	}
}

// TestStopRun checks that stopping a run denies its further requests within
// seconds while the agent's other runs continue.
func TestStopRun(t *testing.T) {
	ns := namespace(t)
	governedMocks(t, ns)
	ctx := context.Background()
	agent := &kapv1beta1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "stoppable", Namespace: ns},
		Spec: kapv1beta1.AgentSpec{
			Mode:  kapv1beta1.AgentModeTask,
			Tools: []kapv1beta1.ToolAccess{{Server: "mock-tools"}},
			Workload: kapv1beta1.AgentWorkload{Template: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{container(curlImage, "sh", "-c", callFunctions+`
i=0
while [ $i -lt 40 ]; do
  i=$((i+1))
  tool "a-$i" run-a echo "{\"i\":$i}"
  tool "b-$i" run-b echo "{\"i\":$i}"
  sleep 0.5
done
echo DONE
`)}},
			}},
		},
	}
	task := &kapv1beta1.AgentTask{
		ObjectMeta: metav1.ObjectMeta{Name: "stoppable", Namespace: ns},
		Spec:       kapv1beta1.AgentTaskSpec{Agent: "stoppable"},
	}
	for _, obj := range []client.Object{agent, task} {
		if err := c.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}

	// Stop run-a once both runs are under way.
	eventually(t, "both runs to start", func(ctx context.Context) error {
		pods := &corev1.PodList{}
		if err := c.List(ctx, pods, client.InNamespace(ns), client.MatchingLabels{kapv1beta1.LabelAgentTask: "stoppable"}); err != nil {
			return err
		}
		if len(pods.Items) == 0 {
			return fmt.Errorf("task pod not found")
		}
		logs, err := podLogs(ctx, ns, pods.Items[0].Name, "agent")
		if err != nil {
			return err
		}
		if r := parseResults(t, logs); !r["a-3"].allowed() || !r["b-3"].allowed() {
			return fmt.Errorf("runs not started:\n%s", logs)
		}
		return nil
	})
	stopped := time.Now()
	patch := []byte(`{"metadata":{"annotations":{"stop.kap.dev/run-a":"incident drill"}}}`)
	if err := c.Patch(ctx, &kapv1beta1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "stoppable", Namespace: ns}},
		client.RawPatch(types.MergePatchType, patch)); err != nil {
		t.Fatal(err)
	}

	pod := waitForTask(t, ns, "stoppable")
	logs, err := podLogs(ctx, ns, pod.Name, "agent")
	if err != nil {
		t.Fatal(err)
	}
	results := parseResults(t, logs)
	firstDenied := 0
	for i := 1; i <= 40; i++ {
		a, b := results[fmt.Sprintf("a-%d", i)], results[fmt.Sprintf("b-%d", i)]
		if !b.allowed() {
			t.Errorf("b-%d of the run that was not stopped = %+v", i, b)
		}
		switch {
		case firstDenied == 0 && !a.allowed():
			firstDenied = i
			if a.code != "kap_run_limit_exceeded" || !a.isError {
				t.Errorf("a-%d = %+v, want a stopped run denial", i, a)
			}
			t.Logf("run-a was denied %s after the stop", a.time.Sub(stopped).Round(time.Second))
			// One second of tolerance for the whole-second timestamps.
			if delay := a.time.Sub(stopped); delay > 6*time.Second {
				t.Errorf("the stop took effect after %s", delay)
			}
		case firstDenied != 0 && a.allowed():
			t.Errorf("a-%d was allowed after the run was stopped", i)
		}
	}
	if firstDenied == 0 {
		t.Fatalf("run-a was never denied:\n%s", logs)
	}
}

// TestAttachExistingWorkload checks that the pods of an existing Deployment
// that an Agent selects are governed without changes to the Deployment.
func TestAttachExistingWorkload(t *testing.T) {
	ns := namespace(t)
	governedMocks(t, ns)
	ctx := context.Background()
	nsObj := &corev1.Namespace{}
	if err := c.Get(ctx, client.ObjectKey{Name: ns}, nsObj); err != nil {
		t.Fatal(err)
	}
	if nsObj.Labels == nil {
		nsObj.Labels = map[string]string{}
	}
	nsObj.Labels["kap.dev/injection"] = "enabled"
	if err := c.Update(ctx, nsObj); err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{"app": "classifier"}
	agent := &kapv1beta1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "classifier", Namespace: ns},
		Spec: kapv1beta1.AgentSpec{
			Mode:     kapv1beta1.AgentModeService,
			Models:   []kapv1beta1.ModelAccess{{Provider: "mock"}},
			Workload: kapv1beta1.AgentWorkload{Selector: &metav1.LabelSelector{MatchLabels: labels}},
		},
	}
	if err := c.Create(ctx, agent); err != nil {
		t.Fatal(err)
	}
	// The Deployment knows nothing of the platform: it calls the model through
	// the base URL that the platform injects.
	app := container(curlImage, "sh", "-c", `
until curl -sS -f -X POST "$OPENAI_BASE_URL/chat/completions" -H 'Content-Type: application/json' \
  -d '{"model":"mock-1","messages":[{"role":"user","content":"classify"}]}'; do sleep 2; done
printf '\nCLASSIFIED\n'
sleep 3600
`)
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "classifier", Namespace: ns},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec:       corev1.PodSpec{TerminationGracePeriodSeconds: ptr.To[int64](1), Containers: []corev1.Container{app}},
			},
		},
	}
	if err := c.Create(ctx, deploy); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the attached pod to call the model", func(ctx context.Context) error {
		pods := &corev1.PodList{}
		if err := c.List(ctx, pods, client.InNamespace(ns), client.MatchingLabels(labels)); err != nil {
			return err
		}
		if len(pods.Items) == 0 {
			return fmt.Errorf("no pod")
		}
		pod := &pods.Items[0]
		if pod.Annotations["kap.dev/sidecar"] != "injected" {
			t.Fatalf("the pod of the attached Deployment was not injected: %v", pod.Annotations)
		}
		logs, err := podLogs(ctx, ns, pod.Name, "agent")
		if err != nil {
			return err
		}
		if !strings.Contains(logs, "mock-completion") || !strings.Contains(logs, "CLASSIFIED") {
			return fmt.Errorf("no completion yet:\n%s", logs)
		}
		return nil
	})
}
