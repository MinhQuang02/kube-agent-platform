//go:build e2e

package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// askFunctions are shell functions of a client. login prints a token of the
// mock identity provider, and ask sends a request to the assistant, with the
// headers that follow its arguments, and prints a line
// "ASK <label> <status> <response>".
const askFunctions = `
set -u
login() { # subject audience groups
  curl -sS -f "$ISSUER/login?sub=$1&name=$1@example.com&aud=$2&groups=$3"
}
ask() { # label path body [header]...
  label=$1 path=$2 body=$3; shift 3
  for h in "$@"; do set -- "$@" -H "$h"; shift; done
  status=$(curl -sS -o /tmp/out -w '%{http_code}' -X POST "$ASSISTANT$path" -H 'Content-Type: application/json' -d "$body" "$@")
  echo "ASK $label $status $(tr -d '\n' < /tmp/out)"
}
`

// asked is an ASK line of a client script.
type asked struct {
	status string
	body   string
	// User, Authorization and Answer are what the assistant reported.
	User          string `json:"user"`
	Authorization string `json:"authorization"`
	Answer        string `json:"answer"`
}

func parseAsked(logs string) map[string]asked {
	out := map[string]asked{}
	for line := range strings.Lines(logs) {
		f := strings.SplitN(strings.TrimSpace(line), " ", 4)
		if len(f) < 3 || f[0] != "ASK" {
			continue
		}
		a := asked{status: f[2]}
		if len(f) == 4 {
			a.body = f[3]
			_ = json.Unmarshal([]byte(a.body), &a)
		}
		out[f[1]] = a
	}
	return out
}

// tokenClaims returns the claims of the token that the whoami tool of the mock
// server received, without verifying it.
func tokenClaims(t *testing.T, answer string) map[string]any {
	t.Helper()
	var resp struct {
		Result struct {
			Content []struct{ Text string }
		}
	}
	var ids struct{ Authorization string }
	if err := json.Unmarshal([]byte(answer), &resp); err != nil || len(resp.Result.Content) != 1 {
		t.Fatalf("answer of the tool = %s", answer)
	}
	if err := json.Unmarshal([]byte(resp.Result.Content[0].Text), &ids); err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(ids.Authorization, ".")
	if len(parts) != 3 {
		t.Fatalf("the tool server received no token of the user: %s", answer)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	return claims
}

// TestActForUsers checks that an agent serves authenticated users: a run
// belongs to its user, tools and other agents are called with exchanged tokens
// of that user and never with the token that the user sent, guardrails apply to
// the user's groups, and records name the user.
func TestActForUsers(t *testing.T) {
	ns := namespace(t)
	issuer := fmt.Sprintf("http://mockllm.%s.svc:8080/oidc", ns)
	governedMocks(t, ns, corev1.EnvVar{Name: "OIDC_ISSUER", Value: issuer})
	toolsURL := fmt.Sprintf("http://mockllm.%s.svc:8080/mcp", ns)
	users := func(audience string, required bool) *kapv1alpha1.UsersSpec {
		return &kapv1alpha1.UsersSpec{IdentityProvider: "login", Audiences: []string{audience}, Required: required}
	}
	for _, obj := range []client.Object{
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "login-client", Namespace: ns},
			StringData: map[string]string{"secret": "e2e-client-secret"},
		},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "client", Namespace: ns}},
		&kapv1alpha1.IdentityProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "login", Namespace: ns},
			Spec: kapv1alpha1.IdentityProviderSpec{
				Issuer: issuer,
				Claims: &kapv1alpha1.UserClaims{Username: "preferred_username", Groups: "groups"},
				TokenExchange: &kapv1alpha1.TokenExchangeSpec{
					ClientID: "agents", ClientSecretRef: kapv1alpha1.SecretKeyReference{Name: "login-client", Key: "secret"},
				},
			},
		},
		&kapv1alpha1.ToolServer{
			ObjectMeta: metav1.ObjectMeta{Name: "crm", Namespace: ns},
			Spec:       kapv1alpha1.ToolServerSpec{URL: toolsURL, UserToken: &kapv1alpha1.UserTokenSpec{Audience: "crm", Scopes: []string{"crm.read"}}},
		},
		&kapv1alpha1.ToolServer{
			ObjectMeta: metav1.ObjectMeta{Name: "payroll", Namespace: ns},
			Spec:       kapv1alpha1.ToolServerSpec{URL: toolsURL, UserToken: &kapv1alpha1.UserTokenSpec{Audience: "refused"}},
		},
		&kapv1alpha1.AgentPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "repositories", Namespace: ns},
			Spec: kapv1alpha1.AgentPolicySpec{Rules: []kapv1alpha1.PolicyRule{{
				Name: "admins-only", Action: kapv1alpha1.RuleActionDeny, Message: "only admins may delete repositories",
				Match: kapv1alpha1.RuleMatch{Tools: []string{"crm/delete_repo"}},
				When:  `!("admins" in run.user.groups)`,
			}}},
		},
	} {
		if err := c.Create(context.Background(), obj); err != nil {
			t.Fatal(err)
		}
	}
	deployA2AAgent(t, ns, "analyst", kapv1alpha1.AgentSpec{
		Models: []kapv1alpha1.ModelAccess{{Provider: "mock"}},
		Users:  users("analysts", true),
		A2A:    &kapv1alpha1.A2ASpec{Callers: []kapv1alpha1.A2ACaller{{Agent: "assistant"}}},
	})
	deployA2AAgent(t, ns, "assistant", kapv1alpha1.AgentSpec{
		Users:  users("assistants", false),
		Tools:  []kapv1alpha1.ToolAccess{{Server: "crm"}, {Server: "payroll"}},
		Agents: []kapv1alpha1.AgentAccess{{Agent: "analyst"}},
		A2A:    &kapv1alpha1.A2ASpec{},
	}, corev1.EnvVar{Name: "A2A_DELEGATE_TO", Value: "KAP_A2A_ANALYST_URL"})
	waitForDeployment(t, ns, "analyst")
	waitForDeployment(t, ns, "assistant")

	whoami := `{"server":"crm","tool":"whoami"}`
	logs := runScript(t, ns, "client", "the client to ask the assistant", askFunctions+fmt.Sprintf(`
ISSUER=%s ASSISTANT=http://assistant:8080
# The analyst may become reachable after the assistant. Exit code 7 means that the
# connection failed.
curl -s -m 2 telnet://analyst:8080 < /dev/null
[ $? != 7 ] || exit 1
ALICE=$(login alice assistants admins,staff) || exit 1
BOB=$(login bob assistants staff) || exit 1
OTHER=$(login alice another-service admins) || exit 1
ask alice /assist '%[2]s' "Authorization: Bearer $ALICE" 'X-Kap-Run-Id: run-alice' 'X-Kap-User: root'
# The script is repeated until both agents are reachable: stop before the calls
# that are counted.
[ "$status" = 200 ] || exit 1
ask intruder /assist '%[2]s' "Authorization: Bearer $BOB" 'X-Kap-Run-Id: run-alice'
ask unnamed /assist '%[2]s' 'X-Kap-Run-Id: run-alice'
ask anonymous /assist '%[2]s' 'X-Kap-Run-Id: run-anonymous' 'X-Kap-User: alice'
ask audience /assist '%[2]s' "Authorization: Bearer $OTHER"
ask forged /assist '%[2]s' "Authorization: Bearer ${ALICE%%.*}.AAAA"
ask detached /assist '{"server":"crm","tool":"whoami","detached":true}' "Authorization: Bearer $ALICE" 'X-Kap-Run-Id: run-detached'
ask refused /assist '{"server":"payroll","tool":"whoami"}' "Authorization: Bearer $ALICE" 'X-Kap-Run-Id: run-refused'
ask admin /assist '{"server":"crm","tool":"delete_repo"}' "Authorization: Bearer $ALICE" 'X-Kap-Run-Id: run-admin'
ask staff /assist '{"server":"crm","tool":"delete_repo"}' "Authorization: Bearer $BOB" 'X-Kap-Run-Id: run-staff'
ask delegated /a2a '{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"m1","role":"ROLE_USER","parts":[{"text":"summarize"}]}}}' \
  "Authorization: Bearer $ALICE" 'X-Kap-Run-Id: run-delegated'
`, issuer, whoami), func(out string) error {
		if a := parseAsked(out); a["alice"].status != "200" || a["delegated"].status == "" {
			return fmt.Errorf("output:\n%s", out)
		}
		return nil
	})
	got := parseAsked(logs)

	// The agent learns the user but receives no token, and the tool server
	// receives a token of the user that is limited to it.
	a := got["alice"]
	if a.User != "alice" || a.Authorization != "" {
		t.Errorf("the agent received user %q and authorization %q", a.User, a.Authorization)
	}
	claims := tokenClaims(t, a.Answer)
	if aud, _ := claims["aud"].([]any); claims["sub"] != "alice" || claims["scope"] != "crm.read" || slices.Contains(aud, any("assistants")) || !slices.Contains(aud, any("crm")) {
		t.Errorf("claims of the token at the tool server = %v", claims)
	}
	for label, status := range map[string]string{"intruder": "403", "unnamed": "403", "audience": "401", "forged": "401"} {
		if got[label].status != status {
			t.Errorf("%s = %s %s, want status %s", label, got[label].status, got[label].body, status)
		}
	}
	// Calls without a user to act for are denied, also if the client claims one.
	if a := got["anonymous"]; a.status != "200" || a.User != "" {
		t.Errorf("anonymous = %+v", a)
	}
	for label, want := range map[string]string{
		"anonymous": `"isError":true`, "detached": `"isError":true`, "refused": `"isError":true`, "staff": "only admins may delete repositories",
	} {
		if !strings.Contains(got[label].Answer, want) || strings.Contains(got[label].Answer, "deleted the repository") {
			t.Errorf("%s = %s, want a denial with %q", label, got[label].body, want)
		}
	}
	if !strings.Contains(got["admin"].Answer, "deleted the repository") {
		t.Errorf("admin = %s", got["admin"].body)
	}
	// The called agent acts for the same user.
	if a := got["delegated"]; !strings.Contains(a.body, "user=alice") || !strings.Contains(a.body, "mock-completion") {
		t.Errorf("delegated = %s", a.body)
	}

	alice := event.User{Issuer: issuer, Subject: "alice", Name: "alice@example.com"}
	step := findStep(t, recordedSteps(t, ns, "run-anonymous", 1), "the call without a user", func(s *event.Step) bool { return s.Kind == event.KindToolCall })
	if step.Decision.Allowed || step.Decision.Source != policy.SourceUser || step.User != nil {
		t.Errorf("call without a user = %+v", step)
	}
	step = findStep(t, recordedSteps(t, ns, "run-alice", 1), "alice's call", func(s *event.Step) bool { return s.Kind == event.KindToolCall })
	if !step.Decision.Allowed || step.User == nil || *step.User != alice {
		t.Errorf("call for alice = %+v", step)
	}
	runs := delegatedRuns(t, event.RunRef{Namespace: ns, Agent: "assistant", Run: "run-delegated"}, 1)
	if r := runs[0]; r.Agent != "analyst" || r.User == nil || *r.User != alice {
		t.Errorf("run of the called agent = %s, user %+v", r.Agent, r.User)
	}
	for user, want := range map[string][]string{
		"alice":           {"run-admin", "run-alice", "run-delegated", "run-detached", "run-refused"},
		"bob@example.com": {"run-staff"},
	} {
		if names := runsOfUser(t, ns, "assistant", user); !slices.Equal(names, want) {
			t.Errorf("runs of the assistant for %s = %v, want %v", user, names, want)
		}
	}
}

// runsOfUser returns the sorted names of the recorded runs of an agent for a
// user.
func runsOfUser(t *testing.T, ns, agent, user string) []string {
	t.Helper()
	var names []string
	raw, err := clientset.Discovery().RESTClient().Get().AbsPath("/apis/records.kap.dev/v1alpha1/namespaces/"+ns+"/runs").
		Param("fieldSelector", "user="+user).Param("labelSelector", "kap.dev/agent="+agent).DoRaw(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	list := &recordsv1alpha1.RunList{}
	if err := json.Unmarshal(raw, list); err != nil {
		t.Fatal(err)
	}
	for i := range list.Items {
		names = append(names, list.Items[i].Name)
	}
	slices.Sort(names)
	return names
}
