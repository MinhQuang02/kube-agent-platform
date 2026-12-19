package policy

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
)

func testSpec() *kapv1alpha1.AgentSpec {
	return &kapv1alpha1.AgentSpec{
		Models: []kapv1alpha1.ModelAccess{
			{Provider: "openai", Allow: []string{"gpt-5*"}},
			{Provider: "anthropic"},
		},
		Tools: []kapv1alpha1.ToolAccess{
			{Server: "jira", Allow: []string{"search_*", "create_issue"}},
			{Server: "github"},
		},
		Egress: &kapv1alpha1.EgressSpec{AllowedHosts: []string{"pypi.org", "*.githubusercontent.com"}},
	}
}

func modelReq(provider, model string) Request {
	return Request{Operation: kapv1alpha1.OperationModelCall, Provider: provider, Model: model}
}

func toolReq(server, tool string, args map[string]any) Request {
	return Request{Operation: kapv1alpha1.OperationToolCall, Server: server, Tool: tool, Arguments: args}
}

func egressReq(host string) Request {
	return Request{Operation: kapv1alpha1.OperationEgress, Host: host, Port: 443}
}

func TestCapabilities(t *testing.T) {
	caps := NewCapabilities(testSpec())
	tests := []struct {
		name string
		req  Request
		want bool
	}{
		{"allowed model pattern", modelReq("openai", "gpt-5-mini"), true},
		{"model outside pattern", modelReq("openai", "gpt-4o"), false},
		{"provider without allow list", modelReq("anthropic", "claude-x"), true},
		{"provider not granted", modelReq("gemini", "x"), false},
		{"allowed tool pattern", toolReq("jira", "search_issues", nil), true},
		{"tool outside allow list", toolReq("jira", "delete_project", nil), false},
		{"server without allow list", toolReq("github", "delete_repo", nil), true},
		{"server not granted", toolReq("slack", "post", nil), false},
		{"exact egress host", egressReq("pypi.org"), true},
		{"wildcard egress host", egressReq("raw.githubusercontent.com"), true},
		{"egress host not granted", egressReq("example.com"), false},
		{"unknown operation", Request{Operation: "Other"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := caps.Check(tt.req)
			if got != tt.want {
				t.Fatalf("Check() = %v (%s), want %v", got, reason, tt.want)
			}
			if !got && reason == "" {
				t.Fatal("denied request has no reason")
			}
		})
	}
}

func TestZeroCapabilitiesDenyEverything(t *testing.T) {
	caps := NewCapabilities(&kapv1alpha1.AgentSpec{})
	for _, req := range []Request{modelReq("openai", "gpt-5"), toolReq("jira", "x", nil), egressReq("pypi.org")} {
		if ok, _ := caps.Check(req); ok {
			t.Errorf("request %+v allowed by empty capabilities", req)
		}
	}
}

func TestGrantHelpers(t *testing.T) {
	caps := NewCapabilities(testSpec())
	checks := []struct {
		name string
		got  bool
		want bool
	}{
		{"granted provider", caps.GrantsProvider("openai"), true},
		{"provider not granted", caps.GrantsProvider("gemini"), false},
		{"granted server", caps.GrantsServer("jira"), true},
		{"server not granted", caps.GrantsServer("slack"), false},
		{"model in allow list", caps.GrantsModel("openai", "gpt-5-mini"), true},
		{"model outside allow list", caps.GrantsModel("openai", "gpt-4o"), false},
		{"tool in allow list", caps.GrantsTool("jira", "create_issue"), true},
		{"tool outside allow list", caps.GrantsTool("jira", "delete_project"), false},
		{"tool of server without allow list", caps.GrantsTool("github", "anything"), true},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, c.got, c.want)
		}
	}
}

func compile(t *testing.T, name string, mode kapv1alpha1.PolicyMode, selector map[string]string, rules ...kapv1alpha1.PolicyRule) *CompiledPolicy {
	t.Helper()
	c, err := NewCompiler()
	if err != nil {
		t.Fatal(err)
	}
	p := &kapv1alpha1.AgentPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: name},
		Spec: kapv1alpha1.AgentPolicySpec{
			AgentSelector: metav1.LabelSelector{MatchLabels: selector},
			Mode:          mode,
			Rules:         rules,
		},
	}
	cp, err := c.Compile(p)
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	return cp
}

func input(req Request) Input {
	return Input{
		Agent:   Agent{Name: "triage", Namespace: "team-a", Mode: kapv1alpha1.AgentModeTask, Labels: map[string]string{"tier": "prod"}},
		Run:     Run{ID: "run-1", Steps: 3, Cost: money.MustParse("0.40")},
		Request: req,
	}
}

func TestAuthorizeGuardrails(t *testing.T) {
	caps := NewCapabilities(testSpec())
	jiraProject := compile(t, "jira", kapv1alpha1.PolicyModeEnforce, nil, kapv1alpha1.PolicyRule{
		Name:    "ops-project-only",
		Action:  kapv1alpha1.RuleActionDeny,
		Match:   kapv1alpha1.RuleMatch{Tools: []string{"jira/create_issue"}},
		When:    `request.tool.arguments.project != "OPS"`,
		Message: "issues may only be created in the OPS project",
	})
	noDelete := compile(t, "no-delete", kapv1alpha1.PolicyModeEnforce, nil, kapv1alpha1.PolicyRule{
		Name:   "deny-delete",
		Action: kapv1alpha1.RuleActionDeny,
		Match:  kapv1alpha1.RuleMatch{Operations: []kapv1alpha1.Operation{kapv1alpha1.OperationToolCall}, Tools: []string{"*/delete_*"}},
	})
	expensive := compile(t, "cost", kapv1alpha1.PolicyModeEnforce, nil, kapv1alpha1.PolicyRule{
		Name:   "large-models-early-only",
		Action: kapv1alpha1.RuleActionDeny,
		Match:  kapv1alpha1.RuleMatch{Models: []string{"anthropic/*opus*"}},
		When:   `run.cost > 0.25`,
	})
	policies := []*CompiledPolicy{jiraProject, noDelete, expensive}

	tests := []struct {
		name       string
		req        Request
		wantAllow  bool
		wantSource Source
		wantRule   string
		wantReason string
	}{
		{"condition false allows", toolReq("jira", "create_issue", map[string]any{"project": "OPS"}), true, "", "", ""},
		{"condition true denies with message", toolReq("jira", "create_issue", map[string]any{"project": "HR"}), false, SourcePolicy, "ops-project-only", "OPS project"},
		{"missing argument fails closed", toolReq("jira", "create_issue", map[string]any{}), false, SourcePolicy, "ops-project-only", "could not be evaluated"},
		{"glob tool match denies", toolReq("github", "delete_repo", nil), false, SourcePolicy, "deny-delete", "deny-delete"},
		{"unrelated tool allowed", toolReq("github", "get_issue", nil), true, "", "", ""},
		{"run cost condition denies", modelReq("anthropic", "claude-opus-5"), false, SourcePolicy, "large-models-early-only", ""},
		{"run cost condition ignores other models", modelReq("anthropic", "claude-haiku-5"), true, "", "", ""},
		{"capability denial wins", toolReq("jira", "delete_project", nil), false, SourceCapability, "", "not granted"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Authorize(caps, policies, input(tt.req))
			if d.Allowed != tt.wantAllow {
				t.Fatalf("Allowed = %v, want %v (decision %+v)", d.Allowed, tt.wantAllow, d)
			}
			if d.Source != tt.wantSource {
				t.Errorf("Source = %q, want %q", d.Source, tt.wantSource)
			}
			if d.Rule != tt.wantRule {
				t.Errorf("Rule = %q, want %q", d.Rule, tt.wantRule)
			}
			if !strings.Contains(d.Reason, tt.wantReason) {
				t.Errorf("Reason = %q, want it to contain %q", d.Reason, tt.wantReason)
			}
		})
	}
}

func TestAuthorizeDryRunAndAudit(t *testing.T) {
	caps := NewCapabilities(testSpec())
	dry := compile(t, "dry", kapv1alpha1.PolicyModeDryRun, nil, kapv1alpha1.PolicyRule{
		Name:   "would-deny",
		Action: kapv1alpha1.RuleActionDeny,
		Match:  kapv1alpha1.RuleMatch{Hosts: []string{"pypi.org"}},
	})
	audit := compile(t, "audit", kapv1alpha1.PolicyModeEnforce, nil, kapv1alpha1.PolicyRule{
		Name:   "log-egress",
		Action: kapv1alpha1.RuleActionAudit,
		Match:  kapv1alpha1.RuleMatch{Operations: []kapv1alpha1.Operation{kapv1alpha1.OperationEgress}},
	})
	d := Authorize(caps, []*CompiledPolicy{dry, audit}, input(egressReq("pypi.org")))
	if !d.Allowed {
		t.Fatalf("dry-run and audit rules must not deny: %+v", d)
	}
	if len(d.Matches) != 2 {
		t.Fatalf("got %d matches, want 2: %+v", len(d.Matches), d.Matches)
	}
	if !d.Matches[0].DryRun || d.Matches[0].Rule != "would-deny" {
		t.Errorf("first match = %+v, want dry-run would-deny", d.Matches[0])
	}
	if d.Matches[1].Action != kapv1alpha1.RuleActionAudit {
		t.Errorf("second match = %+v, want audit", d.Matches[1])
	}
}

func TestTargetMatchingAcrossOperations(t *testing.T) {
	caps := NewCapabilities(testSpec())
	hostsOnly := compile(t, "hosts", kapv1alpha1.PolicyModeEnforce, nil, kapv1alpha1.PolicyRule{
		Name:   "deny-pypi",
		Action: kapv1alpha1.RuleActionDeny,
		Match:  kapv1alpha1.RuleMatch{Hosts: []string{"pypi.org"}},
	})
	// A rule that targets hosts must not apply to model or tool calls.
	if d := Authorize(caps, []*CompiledPolicy{hostsOnly}, input(modelReq("openai", "gpt-5"))); !d.Allowed {
		t.Errorf("host rule applied to a model call: %+v", d)
	}
	if d := Authorize(caps, []*CompiledPolicy{hostsOnly}, input(egressReq("pypi.org"))); d.Allowed {
		t.Error("host rule did not apply to matching egress")
	}
	catchAll := compile(t, "all", kapv1alpha1.PolicyModeEnforce, nil, kapv1alpha1.PolicyRule{
		Name:   "prod-only",
		Action: kapv1alpha1.RuleActionDeny,
		When:   `agent.labels["tier"] != "prod"`,
	})
	if d := Authorize(caps, []*CompiledPolicy{catchAll}, input(modelReq("openai", "gpt-5"))); !d.Allowed {
		t.Errorf("label condition denied a prod agent: %+v", d)
	}
}

func TestCompileErrors(t *testing.T) {
	c, err := NewCompiler()
	if err != nil {
		t.Fatal(err)
	}
	p := &kapv1alpha1.AgentPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "bad"},
		Spec: kapv1alpha1.AgentPolicySpec{Rules: []kapv1alpha1.PolicyRule{
			{Name: "syntax", Action: kapv1alpha1.RuleActionDeny, When: `request.tool.name ==`},
			{Name: "not-bool", Action: kapv1alpha1.RuleActionDeny, When: `"string"`},
			{Name: "unknown-var", Action: kapv1alpha1.RuleActionDeny, When: `user.name == "x"`},
			{Name: "ok", Action: kapv1alpha1.RuleActionDeny, When: `run.steps > 10`},
		}},
	}
	_, err = c.Compile(p)
	if err == nil {
		t.Fatal("expected compile errors")
	}
	for _, rule := range []string{"syntax", "not-bool", "unknown-var"} {
		if !strings.Contains(err.Error(), "("+rule+")") {
			t.Errorf("error %q does not mention rule %q", err, rule)
		}
	}
	if strings.Contains(err.Error(), "(ok)") {
		t.Errorf("error %q mentions valid rule", err)
	}
}

func TestPolicySelector(t *testing.T) {
	p := compile(t, "sel", kapv1alpha1.PolicyModeEnforce, map[string]string{"tier": "prod"}, kapv1alpha1.PolicyRule{
		Name: "r", Action: kapv1alpha1.RuleActionAudit,
	})
	if !p.Selects(map[string]string{"tier": "prod", "team": "a"}) {
		t.Error("policy should select prod agent")
	}
	if p.Selects(map[string]string{"tier": "dev"}) {
		t.Error("policy should not select dev agent")
	}
}
