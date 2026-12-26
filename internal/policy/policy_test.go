package policy

import (
	"slices"
	"strings"
	"testing"
	"time"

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
		Agents: []kapv1alpha1.AgentAccess{{Agent: "researcher"}, {Agent: "billing", Namespace: "finance"}},
		Egress: &kapv1alpha1.EgressSpec{AllowedHosts: []string{"pypi.org", "*.githubusercontent.com"}},
	}
}

func modelReq(provider, model string) Request {
	return Request{Operation: kapv1alpha1.OperationModelCall, Provider: provider, Model: model}
}

func toolReq(server, tool string, args map[string]any) Request {
	return Request{Operation: kapv1alpha1.OperationToolCall, Server: server, Tool: tool, Arguments: args}
}

func agentReq(namespace, name string) Request {
	return Request{Operation: kapv1alpha1.OperationAgentCall, Peer: AgentRef{Namespace: namespace, Name: name}, Method: "message/send"}
}

func egressReq(host string) Request {
	return Request{Operation: kapv1alpha1.OperationEgress, Host: host, Port: 443}
}

func TestCapabilities(t *testing.T) {
	caps := NewCapabilities("team-a", testSpec())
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
		{"agent of the own namespace", agentReq("team-a", "researcher"), true},
		{"agent of another namespace", agentReq("finance", "billing"), true},
		{"namesake in another namespace", agentReq("finance", "researcher"), false},
		{"agent not granted", agentReq("team-a", "billing"), false},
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
	caps := NewCapabilities("team-a", &kapv1alpha1.AgentSpec{})
	for _, req := range []Request{modelReq("openai", "gpt-5"), toolReq("jira", "x", nil), agentReq("team-a", "x"), egressReq("pypi.org")} {
		if ok, _ := caps.Check(req); ok {
			t.Errorf("request %+v allowed by empty capabilities", req)
		}
	}
}

func TestGrantHelpers(t *testing.T) {
	caps := NewCapabilities("team-a", testSpec())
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
	caps := NewCapabilities("team-a", testSpec())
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
	caps := NewCapabilities("team-a", testSpec())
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
	caps := NewCapabilities("team-a", testSpec())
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

func TestAuthorizeAgentCalls(t *testing.T) {
	caps := NewCapabilities("team-a", testSpec())
	policies := []*CompiledPolicy{compile(t, "agents", kapv1alpha1.PolicyModeEnforce, nil,
		kapv1alpha1.PolicyRule{
			Name:   "no-card-numbers",
			Action: kapv1alpha1.RuleActionDeny,
			Match:  kapv1alpha1.RuleMatch{Agents: []string{"finance/*"}},
			When:   `request.agent.text.contains("4111")`,
		},
		kapv1alpha1.PolicyRule{
			Name:   "metadata",
			Action: kapv1alpha1.RuleActionDeny,
			Match:  kapv1alpha1.RuleMatch{Operations: []kapv1alpha1.Operation{kapv1alpha1.OperationAgentCall}},
			When:   `has(request.agent.message.metadata) && has(request.agent.message.metadata.internal)`,
		},
		kapv1alpha1.PolicyRule{
			Name:   "delegated-runs-read-only",
			Action: kapv1alpha1.RuleActionDeny,
			Match:  kapv1alpha1.RuleMatch{Tools: []string{"*/delete_*"}},
			When:   `run.depth > 0 && run.caller.agent != "supervisor"`,
		},
	)}
	send := func(namespace, name, text string, metadata map[string]any) Request {
		r := agentReq(namespace, name)
		r.Text = text
		r.Message = map[string]any{"messageId": "m1"}
		if metadata != nil {
			r.Message["metadata"] = metadata
		}
		return r
	}
	startedBy := func(caller string) Run {
		return Run{ID: "run-1", Depth: 1, Caller: AgentRef{Namespace: "team-a", Name: caller}}
	}
	for _, tt := range []struct {
		name     string
		run      Run
		req      Request
		wantRule string
	}{
		{"unmatched text", Run{}, send("finance", "billing", "refund order 7", nil), ""},
		{"matched text", Run{}, send("finance", "billing", "card 4111 1111", nil), "no-card-numbers"},
		{"other agents", Run{}, send("team-a", "researcher", "card 4111 1111", nil), ""},
		{"message field", Run{}, send("team-a", "researcher", "", map[string]any{"internal": true}), "metadata"},
		{"tool of a run without a caller", Run{}, toolReq("github", "delete_repo", nil), ""},
		{"tool of a delegated run", startedBy("researcher"), toolReq("github", "delete_repo", nil), "delegated-runs-read-only"},
		{"tool of a trusted caller's run", startedBy("supervisor"), toolReq("github", "delete_repo", nil), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := input(tt.req)
			in.Run = tt.run
			d := Authorize(caps, policies, in)
			if d.Allowed != (tt.wantRule == "") || d.Rule != tt.wantRule {
				t.Errorf("decision = %+v, want rule %q", d, tt.wantRule)
			}
		})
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

func approvalRule(name string, tools ...string) kapv1alpha1.PolicyRule {
	return kapv1alpha1.PolicyRule{Name: name, Action: kapv1alpha1.RuleActionRequireApproval,
		Match: kapv1alpha1.RuleMatch{Tools: tools}}
}

func TestAuthorizeRequireApproval(t *testing.T) {
	caps := NewCapabilities("team-a", testSpec())
	refunds := approvalRule("large-issues", "jira/create_issue")
	refunds.When = `request.tool.arguments.priority == "P1"`
	refunds.Message = "P1 issues page the on-call engineer."
	approvals := compile(t, "approvals", kapv1alpha1.PolicyModeEnforce, nil, refunds, approvalRule("repos", "github/*_repo"))
	second := compile(t, "second", kapv1alpha1.PolicyModeEnforce, nil, approvalRule("deletes", "*/delete_*"))
	deny := compile(t, "deny", kapv1alpha1.PolicyModeEnforce, nil, kapv1alpha1.PolicyRule{
		Name: "no-archive", Action: kapv1alpha1.RuleActionDeny, Match: kapv1alpha1.RuleMatch{Tools: []string{"github/archive_repo"}},
	})
	dry := compile(t, "dry", kapv1alpha1.PolicyModeDryRun, nil, approvalRule("would-hold", "github/get_*"))
	policies := []*CompiledPolicy{approvals, second, deny, dry}

	tests := []struct {
		name       string
		req        Request
		wantAllow  bool
		wantSource Source
		wantRules  []RuleRef
		wantReason string
	}{
		{"condition false allows", toolReq("jira", "create_issue", map[string]any{"priority": "P3"}), true, "", nil, ""},
		{"condition true holds with message", toolReq("jira", "create_issue", map[string]any{"priority": "P1"}),
			false, SourceApproval, []RuleRef{{"team-a/approvals", "large-issues"}}, "on-call"},
		{"missing argument holds", toolReq("jira", "create_issue", map[string]any{}),
			false, SourceApproval, []RuleRef{{"team-a/approvals", "large-issues"}}, "on-call"},
		{"every matching rule is listed", toolReq("github", "delete_repo", nil), false, SourceApproval,
			[]RuleRef{{"team-a/approvals", "repos"}, {"team-a/second", "deletes"}}, `rule "repos" requires approval`},
		{"deny wins over approval", toolReq("github", "archive_repo", nil), false, SourcePolicy, nil, "no-archive"},
		{"dry-run approval does not hold", toolReq("github", "get_issue", nil), true, "", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Authorize(caps, policies, input(tt.req))
			if d.Allowed != tt.wantAllow || d.Source != tt.wantSource {
				t.Fatalf("decision = %+v, want allowed %v and source %q", d, tt.wantAllow, tt.wantSource)
			}
			if !slices.Equal(d.Approval, tt.wantRules) {
				t.Errorf("Approval = %v, want %v", d.Approval, tt.wantRules)
			}
			if !strings.Contains(d.Reason, tt.wantReason) {
				t.Errorf("Reason = %q, want it to contain %q", d.Reason, tt.wantReason)
			}
		})
	}
}

// A RequireApproval rule that reaches a request other than a tool call, which
// the API server's validation prevents, denies it.
func TestRequireApprovalDeniesOtherOperations(t *testing.T) {
	p := &CompiledPolicy{Key: "team-a/broken", Rules: []CompiledRule{{Name: "hold-all", Action: kapv1alpha1.RuleActionRequireApproval}}}
	d := Authorize(NewCapabilities("team-a", testSpec()), []*CompiledPolicy{p}, input(egressReq("pypi.org")))
	if d.Allowed || d.Source != SourcePolicy || d.Approval != nil || !strings.Contains(d.Reason, "tool calls only") {
		t.Fatalf("decision = %+v, want a policy denial", d)
	}
}

func TestCompileApprovalErrors(t *testing.T) {
	c, err := NewCompiler()
	if err != nil {
		t.Fatal(err)
	}
	timeout := func(d time.Duration) *kapv1alpha1.ApprovalSettings {
		return &kapv1alpha1.ApprovalSettings{Timeout: &metav1.Duration{Duration: d}}
	}
	tests := []struct {
		name string
		rule kapv1alpha1.PolicyRule
		want string
	}{
		{"approval on deny rule", kapv1alpha1.PolicyRule{Name: "r", Action: kapv1alpha1.RuleActionDeny,
			Approval: &kapv1alpha1.ApprovalSettings{}}, "only valid with the RequireApproval action"},
		{"no tool match", kapv1alpha1.PolicyRule{Name: "r", Action: kapv1alpha1.RuleActionRequireApproval}, "tool calls only"},
		{"mixed operations", kapv1alpha1.PolicyRule{Name: "r", Action: kapv1alpha1.RuleActionRequireApproval,
			Match: kapv1alpha1.RuleMatch{Operations: []kapv1alpha1.Operation{kapv1alpha1.OperationToolCall, kapv1alpha1.OperationEgress}}}, "tool calls only"},
		{"timeout too short", kapv1alpha1.PolicyRule{Name: "r", Action: kapv1alpha1.RuleActionRequireApproval,
			Match: kapv1alpha1.RuleMatch{Tools: []string{"*"}}, Approval: timeout(time.Second)}, "between 10s and 24h0m0s"},
		{"timeout too long", kapv1alpha1.PolicyRule{Name: "r", Action: kapv1alpha1.RuleActionRequireApproval,
			Match: kapv1alpha1.RuleMatch{Tools: []string{"*"}}, Approval: timeout(48 * time.Hour)}, "between 10s and 24h0m0s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := c.Compile(&kapv1alpha1.AgentPolicy{
				ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "p"},
				Spec:       kapv1alpha1.AgentPolicySpec{Rules: []kapv1alpha1.PolicyRule{tt.rule}},
			})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Compile() error = %v, want it to contain %q", err, tt.want)
			}
		})
	}

	ok := kapv1alpha1.PolicyRule{Name: "r", Action: kapv1alpha1.RuleActionRequireApproval,
		Match: kapv1alpha1.RuleMatch{Operations: []kapv1alpha1.Operation{kapv1alpha1.OperationToolCall}}, Approval: timeout(time.Hour)}
	if _, err := c.Compile(&kapv1alpha1.AgentPolicy{Spec: kapv1alpha1.AgentPolicySpec{Rules: []kapv1alpha1.PolicyRule{ok}}}); err != nil {
		t.Fatalf("Compile() error = %v for a valid rule", err)
	}
	if got := ApprovalTimeout(&ok); got != time.Hour {
		t.Errorf("ApprovalTimeout() = %s, want 1h", got)
	}
	if got := ApprovalTimeout(&kapv1alpha1.PolicyRule{}); got != kapv1alpha1.DefaultApprovalTimeout {
		t.Errorf("ApprovalTimeout() = %s, want the default", got)
	}
}
