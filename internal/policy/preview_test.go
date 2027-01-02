package policy

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
)

func TestPreview(t *testing.T) {
	compiler, err := NewCompiler()
	if err != nil {
		t.Fatal(err)
	}
	refund := map[string]any{"amount": 120.0, "currency": "EUR"}
	tests := []struct {
		name    string
		match   kapv1beta1.RuleMatch
		when    string
		req     Request
		run     Run
		unknown []Unknown
		want    RuleOutcome
	}{
		{name: "no condition", match: kapv1beta1.RuleMatch{Tools: []string{"shop/*"}}, req: toolReq("shop", "refund", nil), want: RuleMatched},
		{name: "other target", match: kapv1beta1.RuleMatch{Tools: []string{"jira/*"}}, req: toolReq("shop", "refund", nil), want: RuleNotMatched},
		{name: "known arguments match", when: "request.tool.arguments.amount > 100", req: toolReq("shop", "refund", refund), want: RuleMatched},
		{name: "known arguments do not match", when: "request.tool.arguments.amount > 500", req: toolReq("shop", "refund", refund), want: RuleNotMatched},
		{name: "missing argument fails", when: "request.tool.arguments.reason == ''", req: toolReq("shop", "refund", refund), want: RuleFailed},

		{name: "unknown arguments", when: "request.tool.arguments.amount > 100", req: toolReq("shop", "refund", nil),
			unknown: []Unknown{{Field: FieldArguments}}, want: RuleUndetermined},
		{name: "index syntax", when: `request["tool"]["arguments"]["amount"] > 100`, req: toolReq("shop", "refund", nil),
			unknown: []Unknown{{Field: FieldArguments}}, want: RuleUndetermined},
		{name: "presence of an unknown argument", when: "has(request.tool.arguments.amount)", req: toolReq("shop", "refund", nil),
			unknown: []Unknown{{Field: FieldArguments}}, want: RuleUndetermined},
		{name: "iteration over unknown arguments", when: `request.tool.arguments.exists(k, k == "amount")`, req: toolReq("shop", "refund", nil),
			unknown: []Unknown{{Field: FieldArguments}}, want: RuleUndetermined},
		{name: "negated unknown", when: "!(request.tool.arguments.amount > 100)", req: toolReq("shop", "refund", nil),
			unknown: []Unknown{{Field: FieldArguments}}, want: RuleUndetermined},
		{name: "unknown that does not matter for a conjunction", when: `request.tool.name == "search" && request.tool.arguments.amount > 100`,
			req: toolReq("shop", "refund", nil), unknown: []Unknown{{Field: FieldArguments}}, want: RuleNotMatched},
		{name: "unknown that does not matter for a disjunction", when: `request.tool.arguments.amount > 100 || request.tool.name == "refund"`,
			req: toolReq("shop", "refund", nil), unknown: []Unknown{{Field: FieldArguments}}, want: RuleMatched},
		{name: "condition without the unknown field", when: `request.tool.name == "refund"`,
			req: toolReq("shop", "refund", nil), unknown: []Unknown{{Field: FieldArguments}}, want: RuleMatched},

		{name: "unknown argument", when: "request.tool.arguments.currency == 'USD'", req: toolReq("shop", "refund", refund),
			unknown: []Unknown{{Field: FieldArguments, Path: []any{"currency"}}}, want: RuleUndetermined},
		{name: "other argument than the unknown", when: "request.tool.arguments.amount > 100", req: toolReq("shop", "refund", refund),
			unknown: []Unknown{{Field: FieldArguments, Path: []any{"currency"}}}, want: RuleMatched},
		{name: "all arguments with an unknown", when: `"EUR" in request.tool.arguments.map(k, request.tool.arguments[k])`, req: toolReq("shop", "refund", refund),
			unknown: []Unknown{{Field: FieldArguments, Path: []any{"currency"}}}, want: RuleUndetermined},
		{name: "unknown element", when: `request.tool.arguments.to[1] == "a"`, req: toolReq("mail", "send", map[string]any{"to": []any{"b", "c"}}),
			unknown: []Unknown{{Field: FieldArguments, Path: []any{"to", 1}}}, want: RuleUndetermined},
		{name: "other element than the unknown", when: `request.tool.arguments.to[0] == "b"`, req: toolReq("mail", "send", map[string]any{"to": []any{"b", "c"}}),
			unknown: []Unknown{{Field: FieldArguments, Path: []any{"to", 1}}}, want: RuleMatched},

		{name: "unknown text", when: `request.agent.text.contains("secret")`, req: agentReq("team-a", "researcher"),
			unknown: []Unknown{{Field: FieldMessage}, {Field: FieldText}}, want: RuleUndetermined},
		{name: "unknown message", when: `request.agent.message.role == "user"`, req: agentReq("team-a", "researcher"),
			unknown: []Unknown{{Field: FieldMessage}, {Field: FieldText}}, want: RuleUndetermined},
		{name: "known method", when: `request.agent.method == "message/send"`, req: agentReq("team-a", "researcher"),
			unknown: []Unknown{{Field: FieldMessage}, {Field: FieldText}}, want: RuleMatched},

		{name: "unknown groups", when: `!("managers" in run.user.groups)`, req: toolReq("shop", "refund", nil),
			run: Run{User: User{ID: "u1"}}, unknown: []Unknown{{Field: FieldUserGroups}}, want: RuleUndetermined},
		{name: "known user", when: `run.user.id == "u1"`, req: toolReq("shop", "refund", nil),
			run: Run{User: User{ID: "u1"}}, unknown: []Unknown{{Field: FieldUserGroups}}, want: RuleMatched},

		{name: "unknown cost", when: "run.cost > 0.25", req: modelReq("openai", "gpt-5"), unknown: []Unknown{{Field: FieldRunTotals}}, want: RuleUndetermined},
		{name: "known cost", when: "run.cost > 0.25", req: modelReq("openai", "gpt-5"), run: Run{Cost: 300_000 * money.Micros(1)}, want: RuleMatched},
		{name: "depth with unknown totals", when: "run.depth > 0", req: modelReq("openai", "gpt-5"), run: Run{Depth: 1},
			unknown: []Unknown{{Field: FieldRunTotals}}, want: RuleMatched},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := compiler.ForPreview().Compile(&kapv1beta1.AgentPolicy{
				ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "p"},
				Spec: kapv1beta1.AgentPolicySpec{Rules: []kapv1beta1.PolicyRule{
					{Name: "r", Action: kapv1beta1.RuleActionDeny, Match: tt.match, When: tt.when},
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			in := input(tt.req)
			in.Run = tt.run
			got, err := p.Preview(in, tt.unknown...)
			if err != nil {
				t.Fatal(err)
			}
			if got[0] != tt.want {
				t.Errorf("Preview() = %v, want %v", got[0], tt.want)
			}
		})
	}
}
