//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// a2aFunctions extend callFunctions with send, which sends a message to an
// agent at a URL and prints the answer.
const a2aFunctions = `
send() { # label run url text
  curl -sS -o /tmp/out -D /tmp/headers -X POST "$3/a2a" -H "X-Kap-Run-Id: $2" -H 'Content-Type: application/json' \
    -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"SendMessage\",\"params\":{\"message\":{\"messageId\":\"$1\",\"role\":\"ROLE_USER\",\"parts\":[{\"text\":\"$4\"}]}}}"
  report "$1"
  echo "ANSWER $1 $(cat /tmp/out)"
}
`

// deployA2AAgent runs the mock A2A agent as a service agent behind a Service.
func deployA2AAgent(t *testing.T, ns, name string, spec kapv1alpha1.AgentSpec, env ...corev1.EnvVar) {
	t.Helper()
	ctr := container(mockLLMImage())
	ctr.Env = env
	ctr.Ports = []corev1.ContainerPort{{ContainerPort: 8080}}
	ctr.ReadinessProbe = &corev1.Probe{
		ProbeHandler:  corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromInt32(8080)}},
		PeriodSeconds: 2,
	}
	spec.Mode = kapv1alpha1.AgentModeService
	spec.A2A.URL = fmt.Sprintf("http://%s.%s.svc:8080", name, ns)
	spec.Workload = kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
		Spec: corev1.PodSpec{Containers: []corev1.Container{ctr}},
	}}
	for _, obj := range []client.Object{
		&kapv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Spec: spec},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: corev1.ServiceSpec{
				Selector: map[string]string{kapv1alpha1.LabelAgent: name},
				Ports:    []corev1.ServicePort{{Port: 8080, TargetPort: intstr.FromInt32(8080)}},
			},
		},
	} {
		if err := c.Create(context.Background(), obj); err != nil {
			t.Fatal(err)
		}
	}
}

func waitForDeployment(t *testing.T, ns, name string) {
	t.Helper()
	eventually(t, "deployment "+name+" to become available", func(ctx context.Context) error {
		d := &appsv1.Deployment{}
		if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, d); err != nil {
			return err
		}
		if d.Status.AvailableReplicas < 1 {
			return fmt.Errorf("available replicas = %d", d.Status.AvailableReplicas)
		}
		return nil
	})
}

// delegatedRuns waits until n runs that descend from a root run have ended and
// returns them ordered by depth.
func delegatedRuns(t *testing.T, root event.RunRef, n int) []recordsv1alpha1.Run {
	t.Helper()
	var runs []recordsv1alpha1.Run
	eventually(t, fmt.Sprintf("%d runs started by run %s to be recorded", n, root.Run), func(ctx context.Context) error {
		raw, err := clientset.Discovery().RESTClient().Get().AbsPath("/apis/records.kap.dev/v1alpha1/runs").
			Param("fieldSelector", fmt.Sprintf("origin.root.namespace=%s,origin.root.agent=%s,origin.root.run=%s", root.Namespace, root.Agent, root.Run)).
			DoRaw(ctx)
		if err != nil {
			return err
		}
		list := &recordsv1alpha1.RunList{}
		if err := json.Unmarshal(raw, list); err != nil {
			return err
		}
		runs = list.Items
		ended := 0
		for i := range runs {
			if runs[i].EndedAt != nil {
				ended++
			}
		}
		if len(runs) != n || ended != n {
			return fmt.Errorf("%d runs recorded, %d ended", len(runs), ended)
		}
		return nil
	})
	slices.SortFunc(runs, func(a, b recordsv1alpha1.Run) int { return a.Origin.Depth - b.Origin.Depth })
	return runs
}

// TestAgentToAgentCalls checks calls between agents of two namespaces: grants
// and admission, guardrails, the caller's identity, the runs that a chain of
// calls connects, and the limit of its depth.
func TestAgentToAgentCalls(t *testing.T) {
	front, back := namespace(t), namespace(t)
	governedMocks(t, front)
	governedMocks(t, back)

	models := []kapv1alpha1.ModelAccess{{Provider: "mock"}}
	depth := int32(3)
	deployA2AAgent(t, back, "researcher", kapv1alpha1.AgentSpec{
		Models: models,
		A2A: &kapv1alpha1.A2ASpec{
			Callers:    []kapv1alpha1.A2ACaller{{Namespace: front, Agent: "planner"}},
			AgentsOnly: true,
		},
		Agents: []kapv1alpha1.AgentAccess{{Namespace: front, Agent: "planner"}},
	}, corev1.EnvVar{Name: "A2A_LOOP_TO", Value: "KAP_A2A_PLANNER_URL"})
	deployA2AAgent(t, front, "planner", kapv1alpha1.AgentSpec{
		A2A: &kapv1alpha1.A2ASpec{
			Callers: []kapv1alpha1.A2ACaller{{Agent: "front-desk"}, {Namespace: back, Agent: "researcher"}},
		},
		Agents: []kapv1alpha1.AgentAccess{{Namespace: back, Agent: "researcher"}},
		Limits: &kapv1alpha1.RunLimits{MaxDelegationDepth: &depth},
	}, corev1.EnvVar{Name: "A2A_DELEGATE_TO", Value: "KAP_A2A_RESEARCHER_URL"}, corev1.EnvVar{Name: "A2A_LOOP_TO", Value: "KAP_A2A_RESEARCHER_URL"})
	waitForDeployment(t, back, "researcher")
	waitForDeployment(t, front, "planner")

	if err := c.Create(context.Background(), &kapv1alpha1.AgentPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "messages", Namespace: front},
		Spec: kapv1alpha1.AgentPolicySpec{Rules: []kapv1alpha1.PolicyRule{{
			Name: "no-secrets", Action: kapv1alpha1.RuleActionDeny, Message: "messages must not contain secrets",
			Match: kapv1alpha1.RuleMatch{Agents: []string{front + "/planner"}},
			When:  `request.agent.text.contains("password")`,
		}}},
	}); err != nil {
		t.Fatal(err)
	}

	// The researcher admits the planner only, and the front desk has no grant.
	researcherURL := fmt.Sprintf("http://researcher.%s.svc:8080", back)
	_, results, logs := runTask(t, front, &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "front-desk"},
		Spec: kapv1alpha1.AgentSpec{
			Agents: []kapv1alpha1.AgentAccess{{Agent: "planner"}},
			Egress: &kapv1alpha1.EgressSpec{AllowedHosts: []string{fmt.Sprintf("researcher.%s.svc", back)}},
		},
	}, a2aFunctions+fmt.Sprintf(`
echo "CARD $(curl -sS "$KAP_A2A_PLANNER_URL/.well-known/agent-card.json")"
send chain run-chain "$KAP_A2A_PLANNER_URL" "find papers"
send loop run-loop "$KAP_A2A_PLANNER_URL" "loop"
send guardrail run-guardrail "$KAP_A2A_PLANNER_URL" "the password is 1234"
send ungranted run-ungranted "${KAP_A2A_PLANNER_URL%%planner}researcher" "find papers"
send bypass run-bypass %q "find papers"
`, researcherURL))

	if !strings.Contains(logs, `"url":"http://127.0.0.1:15000/a2a/planner`) {
		t.Errorf("the agent card does not point at the sidecar:\n%s", logs)
	}
	if r := results["chain"]; !r.allowed() || !strings.Contains(logs, "mock-completion") ||
		!strings.Contains(logs, "caller="+front+"/front-desk") || !strings.Contains(logs, "caller="+front+"/planner") {
		t.Errorf("chain = %+v:\n%s", r, logs)
	}
	for label, want := range map[string]string{"guardrail": "messages must not contain secrets", "ungranted": "is not granted"} {
		if r := results[label]; r.allowed() || !strings.Contains(logs, want) {
			t.Errorf("%s = %+v, want a denial with %q:\n%s", label, r, want, logs)
		}
	}
	if r := results["bypass"]; r.status != 403 {
		t.Errorf("a call without an identity token = %+v, want status 403:\n%s", r, logs)
	}

	// The runs of the chain are linked across namespaces.
	root := event.RunRef{Namespace: front, Agent: "front-desk", Run: "run-chain"}
	runs := delegatedRuns(t, root, 2)
	planner, researcher := &runs[0], &runs[1]
	if planner.Agent != "planner" || planner.Origin.Parent != root || planner.Origin.Depth != 1 {
		t.Errorf("first run = %s/%s, origin %+v", planner.Namespace, planner.Agent, planner.Origin)
	}
	if want := (event.RunRef{Namespace: front, Agent: "planner", Run: planner.Name}); researcher.Agent != "researcher" ||
		researcher.Namespace != back || researcher.Origin.Parent != want || researcher.Origin.Depth != 2 || researcher.Summary.ModelCalls != 1 {
		t.Errorf("second run = %s/%s, origin %+v, summary %+v", researcher.Namespace, researcher.Agent, researcher.Origin, researcher.Summary)
	}
	call := findStep(t, recordedSteps(t, front, planner.Name, 1), "the planner's call", func(s *event.Step) bool { return s.Kind == event.KindAgentCall })
	if !call.Decision.Allowed || call.Peer != back+"/researcher" || call.PeerRun != researcher.Name || call.Method != "SendMessage" {
		t.Errorf("call = %+v", call)
	}

	// Agents that call each other are stopped by the planner's limit.
	runs = delegatedRuns(t, event.RunRef{Namespace: front, Agent: "front-desk", Run: "run-loop"}, 3)
	last := &runs[2]
	if last.Agent != "planner" || last.Origin.Depth != 3 {
		t.Fatalf("last run of the loop = %s, origin %+v", last.Agent, last.Origin)
	}
	denied := findStep(t, recordedSteps(t, front, last.Name, 1), "the denied call", func(s *event.Step) bool { return !s.Decision.Allowed })
	if denied.Kind != event.KindAgentCall || denied.Decision.Source != policy.SourceLimit || denied.Decision.Limit != "maxDelegationDepth" {
		t.Errorf("denied call = %+v", denied)
	}
}
