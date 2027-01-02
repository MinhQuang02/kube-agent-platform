package simulation

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

var start = time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)

const key = "team-a/guardrails"

func rule(name string, action kapv1beta1.RuleAction, when string, tools ...string) kapv1beta1.PolicyRule {
	return kapv1beta1.PolicyRule{Name: name, Action: action, When: when, Match: kapv1beta1.RuleMatch{Tools: tools}}
}

func simulator(t *testing.T, rules ...kapv1beta1.PolicyRule) *Simulator {
	t.Helper()
	c, err := policy.NewCompiler()
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.ForPreview().Compile(&kapv1beta1.AgentPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "guardrails"},
		Spec: kapv1beta1.AgentPolicySpec{Rules: rules}})
	if err != nil {
		t.Fatal(err)
	}
	return New(p, map[string]map[string]string{"triage": {"tier": "gold"}})
}

var sequence int

// refund is an allowed call of the tool shop/refund.
func refund(at time.Duration, change ...func(*event.Step)) *event.Step {
	sequence++
	s := &event.Step{ID: fmt.Sprintf("s%d", sequence), Time: start.Add(at), Kind: event.KindToolCall, Namespace: "team-a", Agent: "triage",
		Mode: kapv1beta1.AgentModeService, Pod: "triage-1", RunID: "run-1", Server: "shop", Tool: "refund", Decision: event.Decision{Allowed: true}}
	for _, c := range change {
		c(s)
	}
	return s
}

func modelCall(at, duration time.Duration, change ...func(*event.Step)) *event.Step {
	s := refund(at, change...)
	s.Kind, s.Server, s.Tool, s.Provider, s.Model = event.KindModelCall, "", "", "openai", "gpt-5"
	s.DurationMS = duration.Milliseconds()
	s.Usage = &event.Usage{InputTokens: 60, CachedInputTokens: 20, CacheWriteTokens: 10, OutputTokens: 10, CostMicros: 200_000}
	return s
}

func decided(source policy.Source, matches ...policy.RuleMatch) func(*event.Step) {
	return func(s *event.Step) {
		s.Decision = event.Decision{Allowed: source == "", Source: source, Matches: matches}
	}
}

func match(policyKey string, action kapv1beta1.RuleAction) policy.RuleMatch {
	return policy.RuleMatch{Policy: policyKey, Rule: "r", Action: action}
}

func args(raw string) func(*event.Step) {
	return func(s *event.Step) { s.Request = json.RawMessage(raw) }
}

func add(t *testing.T, s *Simulator, steps ...*event.Step) *recordsv1beta1.PolicySimulationStatus {
	t.Helper()
	for _, step := range steps {
		if err := s.Add(step); err != nil {
			t.Fatal(err)
		}
	}
	return s.Result()
}

func TestOutcomes(t *testing.T) {
	const (
		denyIt  = kapv1beta1.RuleActionDeny
		holdIt  = kapv1beta1.RuleActionRequireApproval
		auditIt = kapv1beta1.RuleActionAudit
		other   = "team-a/other"
	)
	approved := func(s *event.Step) { s.Approval = &event.Approval{ID: "a", State: "Approved"} }
	dryRun := func(m policy.RuleMatch) policy.RuleMatch { m.DryRun = true; return m }
	large := "request.tool.arguments.amount > 100"
	tests := []struct {
		name  string
		rules []kapv1beta1.PolicyRule
		step  *event.Step
		want  recordsv1beta1.SimulatedOutcome
		rule  string
	}{
		{"allowed call is denied", []kapv1beta1.PolicyRule{rule("no-refunds", denyIt, "", "shop/*")}, refund(0), "Denied", "no-refunds"},
		{"allowed call is held", []kapv1beta1.PolicyRule{rule("review", holdIt, "", "shop/*")}, refund(0), "Held", "review"},
		{"the strictest rule decides", []kapv1beta1.PolicyRule{rule("review", holdIt, "", "shop/*"), rule("no-refunds", denyIt, "", "shop/*")},
			refund(0), "Denied", "no-refunds"},
		{"audit changes nothing", []kapv1beta1.PolicyRule{rule("log", auditIt, "", "shop/*")}, refund(0), "", ""},
		{"no rule matches", []kapv1beta1.PolicyRule{rule("no-jira", denyIt, "", "jira/*")}, refund(0), "", ""},
		{"condition on labels", []kapv1beta1.PolicyRule{rule("gold", denyIt, `agent.labels["tier"] == "gold"`, "shop/*")}, refund(0), "Denied", "gold"},
		{"failing condition", []kapv1beta1.PolicyRule{rule("large", denyIt, large, "shop/*")}, refund(0, args(`{"total":1}`)), "Denied", "large"},

		{"still denied by the replaced policy", []kapv1beta1.PolicyRule{rule("no-refunds", denyIt, "", "shop/*")},
			refund(0, decided(policy.SourcePolicy, match(key, denyIt))), "", ""},
		{"no longer denied", []kapv1beta1.PolicyRule{rule("no-jira", denyIt, "", "jira/*")},
			refund(0, decided(policy.SourcePolicy, match(key, denyIt))), "Allowed", ""},
		{"no longer denied but held", []kapv1beta1.PolicyRule{rule("review", holdIt, "", "shop/*")},
			refund(0, decided(policy.SourcePolicy, match(key, denyIt))), "Held", "review"},
		{"denied by another policy too", []kapv1beta1.PolicyRule{rule("no-jira", denyIt, "", "jira/*")},
			refund(0, decided(policy.SourcePolicy, match(key, denyIt), match(other, denyIt))), "", ""},
		{"matches of a dry run did not count", []kapv1beta1.PolicyRule{rule("no-refunds", denyIt, "", "shop/*")},
			refund(0, decided("", dryRun(match(key, denyIt)))), "Denied", "no-refunds"},
		{"held before and after", []kapv1beta1.PolicyRule{rule("review", holdIt, "", "shop/*")},
			refund(0, decided("", match(key, holdIt)), approved), "", ""},
		{"no longer held", []kapv1beta1.PolicyRule{rule("no-jira", denyIt, "", "jira/*")},
			refund(0, decided("", match(key, holdIt)), approved), "Allowed", ""},
		{"reviewer denied a call that is no longer held", []kapv1beta1.PolicyRule{rule("no-jira", denyIt, "", "jira/*")},
			refund(0, decided(policy.SourceApproval, match(key, holdIt))), "Allowed", ""},
		{"held by another policy", []kapv1beta1.PolicyRule{rule("review", holdIt, "", "shop/*")},
			refund(0, decided("", match(other, holdIt)), approved), "", ""},
		{"a limit denied it", []kapv1beta1.PolicyRule{rule("no-refunds", denyIt, "", "shop/*")}, refund(0, decided(policy.SourceLimit)), "", ""},

		{"arguments were not recorded", []kapv1beta1.PolicyRule{rule("large", denyIt, large, "shop/*")}, refund(0), "Undetermined", "large"},
		{"arguments were recorded", []kapv1beta1.PolicyRule{rule("large", denyIt, large, "shop/*")}, refund(0, args(`{"amount":500}`)), "Denied", "large"},
		{"undetermined, but denied anyway", []kapv1beta1.PolicyRule{rule("large", denyIt, large, "shop/*"), rule("no-refunds", denyIt, "", "shop/*")},
			refund(0), "Denied", "no-refunds"},
		{"undetermined, at least held", []kapv1beta1.PolicyRule{rule("review", holdIt, "", "shop/*"), rule("large", denyIt, large, "shop/*")},
			refund(0), "Undetermined", "large"},
		{"undetermined audit", []kapv1beta1.PolicyRule{rule("log", auditIt, large, "shop/*")}, refund(0), "", ""},
		{"groups are not recorded", []kapv1beta1.PolicyRule{rule("managers", denyIt, `!("managers" in run.user.groups)`, "shop/*")},
			refund(0, func(s *event.Step) { s.User = &event.User{Issuer: "i", Subject: "u"} }), "Undetermined", "managers"},
		{"no user has no groups", []kapv1beta1.PolicyRule{rule("managers", denyIt, `!("managers" in run.user.groups)`, "shop/*")},
			refund(0), "Denied", "managers"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := add(t, simulator(t, tt.rules...), tt.step)
			want := recordsv1beta1.SimulationCounts{Evaluated: 1}
			if tt.want != "" {
				increment(&want, tt.want)
			}
			if got.SimulationCounts != want || got.Agents[0].SimulationCounts != want {
				t.Errorf("counts = %+v, of the agent %+v, want %+v", got.SimulationCounts, got.Agents[0].SimulationCounts, want)
			}
			if tt.want == "" {
				if len(got.Examples) != 0 {
					t.Errorf("examples = %+v, want none", got.Examples)
				}
				return
			}
			if len(got.Examples) != 1 || got.Examples[0].Outcome != tt.want || got.Examples[0].Rule != tt.rule ||
				got.Examples[0].Step != tt.step.ID || got.Examples[0].Target != "shop/refund" {
				t.Errorf("examples = %+v, want %s by rule %q", got.Examples, tt.want, tt.rule)
			}
		})
	}
}

func TestRedactedValues(t *testing.T) {
	password := rule("password", kapv1beta1.RuleActionDeny, `request.tool.arguments.login.password == "x"`)
	amount := rule("amount", kapv1beta1.RuleActionDeny, "request.tool.arguments.amount > 100")
	step := func() *event.Step {
		return refund(0, args(`{"amount":120,"login":{"user":"bob","password":"[REDACTED]"}}`))
	}
	if got := add(t, simulator(t, password), step()); got.Undetermined != 1 || got.Rules[0].Undetermined != 1 {
		t.Errorf("rule on a redacted value: %+v", got)
	}
	if got := add(t, simulator(t, amount), step()); got.Denied != 1 || got.Undetermined != 0 {
		t.Errorf("rule on another value: %+v", got)
	}

	text := rule("text", kapv1beta1.RuleActionDeny, `request.agent.text.contains("invoice")`)
	call := refund(0, args(`{"role":"user","parts":[{"kind":"text","text":"the invoice, key [REDACTED]"}]}`))
	call.Kind, call.Server, call.Tool, call.Peer, call.Method = event.KindAgentCall, "", "", "team-b/writer", "message/send"
	if got := add(t, simulator(t, text), call); got.Undetermined != 1 {
		t.Errorf("rule on a redacted text: %+v", got)
	}

	many := make([]string, 0, 2*maxRedacted)
	for i := range 2 * maxRedacted {
		many = append(many, fmt.Sprintf(`"k%d":"[REDACTED]"`, i))
	}
	if got := add(t, simulator(t, amount), refund(0, args(`{"amount":120,`+strings.Join(many, ",")+`}`))); got.Undetermined != 1 {
		t.Errorf("rule on a payload with many redacted values: %+v", got)
	}
}

func TestSkippedRequests(t *testing.T) {
	stranger := refund(0)
	stranger.Agent = "billing"
	exec := refund(0)
	exec.Kind = event.KindProcessExec
	got := add(t, simulator(t, rule("none", kapv1beta1.RuleActionDeny, "")),
		refund(0, decided(policy.SourceCapability)), refund(0, decided(policy.SourceAgentState)), stranger, exec)
	if got.SimulationCounts != (recordsv1beta1.SimulationCounts{}) || got.Rules[0].Matched != 0 {
		t.Errorf("result = %+v, want nothing evaluated", got)
	}
}

func TestOtherOperations(t *testing.T) {
	s := simulator(t,
		kapv1beta1.PolicyRule{Name: "secrets", Action: kapv1beta1.RuleActionDeny, When: `request.agent.text.contains("secret")`,
			Match: kapv1beta1.RuleMatch{Agents: []string{"team-b/*"}}},
		kapv1beta1.PolicyRule{Name: "web", Action: kapv1beta1.RuleActionDeny, When: "request.egress.port != 443",
			Match: kapv1beta1.RuleMatch{Hosts: []string{"*.example.com"}}},
		kapv1beta1.PolicyRule{Name: "large-models", Action: kapv1beta1.RuleActionDeny, Match: kapv1beta1.RuleMatch{Models: []string{"openai/gpt-5"}}},
	)
	peer := func(step *event.Step) {
		step.Kind, step.Server, step.Tool, step.Peer, step.Method = event.KindAgentCall, "", "", "team-b/research", "message/send"
	}
	egress := func(port int) func(*event.Step) {
		return func(step *event.Step) {
			step.Kind, step.Server, step.Tool, step.Host, step.Port = event.KindEgress, "", "", "api.example.com", port
		}
	}
	got := add(t, s,
		refund(0, peer, args(`{"parts":[{"text":"hello"},{"text":"the secret is"}]}`)),
		refund(1, peer, args(`{"parts":[{"text":"hello"}]}`)),
		refund(2, peer),
		refund(3, egress(443)), refund(4, egress(80)),
		modelCall(5, 0),
	)
	if want := (recordsv1beta1.SimulationCounts{Evaluated: 6, Denied: 3, Undetermined: 1}); got.SimulationCounts != want {
		t.Errorf("counts = %+v, want %+v", got.SimulationCounts, want)
	}
	for i, want := range []recordsv1beta1.SimulatedRule{
		{Name: "secrets", Action: "Deny", Matched: 1, Undetermined: 1}, {Name: "web", Action: "Deny", Matched: 1}, {Name: "large-models", Action: "Deny", Matched: 1},
	} {
		if got.Rules[i] != want {
			t.Errorf("rule %d = %+v, want %+v", i, got.Rules[i], want)
		}
	}
}

func TestRunTotals(t *testing.T) {
	// The request that a limit denied is evaluated, but its outcome does not change.
	count := func(when string, steps ...*event.Step) (denied, undetermined int64) {
		t.Helper()
		got := add(t, simulator(t, rule("r", kapv1beta1.RuleActionDeny, when)), steps...)
		return got.Denied, got.Undetermined
	}
	session := func() []*event.Step {
		return []*event.Step{
			modelCall(0, 2*time.Second),
			refund(time.Second), // while the model call is in progress
			refund(3 * time.Second),
			refund(4*time.Second, decided(policy.SourceLimit)),
			modelCall(5*time.Second, time.Second),
			refund(7 * time.Second),
		}
	}
	for when, want := range map[string]int64{
		"run.steps == 0":                                1,
		"run.steps == 1 && run.tokens == 0":             1,
		"run.steps == 2 && run.toolCalls == 1":          1,
		"run.steps == 3 && run.toolCalls == 2":          1, // the denied call does not count
		"run.tokens == 100 && run.cost == 0.2":          2,
		"run.tokens == 200 && run.cost == 0.4":          1,
		"run.elapsedSeconds >= 4.0":                     2,
		`run.id == "run-1" && run.elapsedSeconds < 0.5`: 1,
	} {
		if denied, undetermined := count(when, session()...); denied != want || undetermined != 0 {
			t.Errorf("%s: %d requests match and %d are undetermined, want %d and 0", when, denied, undetermined, want)
		}
	}

	t.Run("runs of a service are independent", func(t *testing.T) {
		second := refund(time.Second)
		second.RunID = "run-2"
		if denied, _ := count("run.steps == 0", refund(0), second); denied != 2 {
			t.Errorf("first steps = %d, want 2", denied)
		}
	})
	t.Run("runs in the pod of a task are not", func(t *testing.T) {
		first, second := refund(0), refund(time.Second)
		first.Mode, second.Mode, second.RunID = kapv1beta1.AgentModeTask, kapv1beta1.AgentModeTask, "run-2"
		if denied, _ := count("run.steps == 0", first, second); denied != 1 {
			t.Errorf("first steps = %d, want 1", denied)
		}
	})
	t.Run("without a run", func(t *testing.T) {
		unattributed := refund(time.Second)
		unattributed.RunID = ""
		if denied, _ := count("run.steps == 0 && run.id == ''", refund(0), unattributed); denied != 1 {
			t.Errorf("requests without a run = %d, want 1", denied)
		}
	})
	t.Run("the beginning of the run is not replayed", func(t *testing.T) {
		s := simulator(t, rule("r", kapv1beta1.RuleActionDeny, "run.steps > 10"), rule("depth", kapv1beta1.RuleActionAudit, "run.depth == 0"))
		s.StartedEarlier([]event.RunRef{{Namespace: "team-a", Agent: "triage", Run: "run-1"}})
		second := refund(time.Second)
		second.RunID = "run-2"
		got := add(t, s, refund(0), second)
		if got.Undetermined != 1 || got.Denied != 0 || got.Rules[1].Matched != 2 {
			t.Errorf("result = %+v, want one undetermined request", got)
		}
	})
	t.Run("caller and user", func(t *testing.T) {
		called := refund(0, func(s *event.Step) {
			s.Origin = &event.Origin{Parent: event.RunRef{Namespace: "team-b", Agent: "planner"}, Depth: 2}
			s.User = &event.User{Issuer: "https://idp", Subject: "u1", Name: "Ada"}
		})
		if denied, _ := count(`run.depth == 2 && run.caller.agent == "planner" && run.user.id == "u1" && run.user.name == "Ada"`, called); denied != 1 {
			t.Errorf("requests = %d, want 1", denied)
		}
	})
}

func TestExamplesAreTheLatest(t *testing.T) {
	s := simulator(t, rule("no-refunds", kapv1beta1.RuleActionDeny, "", "shop/*"), rule("large", kapv1beta1.RuleActionDeny, "request.tool.arguments.n > 1", "jira/*"))
	var steps []*event.Step
	for i := range 2 * maxExamples {
		steps = append(steps, refund(time.Duration(i)*time.Second))
	}
	jira := refund(0)
	jira.Server = "jira"
	got := add(t, s, append([]*event.Step{jira}, steps...)...)
	if len(got.Examples) != maxExamples+1 {
		t.Fatalf("examples = %d, want %d of the denied and the undetermined request", len(got.Examples), maxExamples)
	}
	if first := got.Examples[0]; first.Step != steps[len(steps)-1].ID {
		t.Errorf("first example = %+v, want the latest request", first)
	}
	if last := got.Examples[maxExamples]; last.Outcome != recordsv1beta1.SimulatedUndetermined {
		t.Errorf("last example = %+v, want the undetermined request", last)
	}
}
