package proxy

import (
	"context"
	"net/http"
	"strings"
	"testing"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/budget"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

type fakeBudgets struct {
	budgets []budget.Budget
	deny    *budget.Denial
	admits  int
	tokens  int64
	cost    money.Micros
	// fallback maps requested models to their replacements.
	fallback map[string]string
}

func (f *fakeBudgets) Fallback(_, model string) (replacement, budget string) {
	if r, ok := f.fallback[model]; ok {
		return r, "team"
	}
	return model, ""
}

func (f *fakeBudgets) Update(b []budget.Budget) { f.budgets = b }

func (f *fakeBudgets) Admit(context.Context) *budget.Denial {
	f.admits++
	return f.deny
}

func (f *fakeBudgets) Record(tokens int64, cost money.Micros) {
	f.tokens += tokens
	f.cost += cost
}

func TestModelCallBudgets(t *testing.T) {
	llm := fakeLLM(t)
	b := testBundle(llm.URL, "http://mcp.invalid")
	b.Budgets = []config.BudgetRef{{Name: "team", Enforce: true}, {Name: "org"}}
	budgets := &fakeBudgets{}
	p, rec := newTestProxy(t, b, func(o *Options) { o.Budgets = budgets })

	if len(budgets.budgets) != 2 || !budgets.budgets[0].Enforce || budgets.budgets[1].Enforce {
		t.Fatalf("budgets passed on = %+v", budgets.budgets)
	}
	if w := serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", chatBody, agentHeaders("run-b")); w.Code != http.StatusOK {
		t.Fatalf("status = %d %s", w.Code, w.Body)
	}
	if budgets.tokens != 1500 || int64(budgets.cost) != rec.last(t).Usage.CostMicros {
		t.Errorf("recorded usage = %d tokens, %d micros", budgets.tokens, budgets.cost)
	}

	// Listing models is not billable and is not checked against budgets.
	admits := budgets.admits
	serve(p.Handler(), http.MethodGet, "/llm/openai/models", "", agentHeaders(""))
	if budgets.admits != admits {
		t.Error("a request that is not billable was checked against budgets")
	}

	budgets.deny = &budget.Denial{Budget: "team", Reason: `budget "team" is exhausted for the current period`}
	w := serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", chatBody, agentHeaders("run-b"))
	if w.Code != http.StatusTooManyRequests || w.Header().Get("X-Kap-Error") != "kap_budget_exhausted" {
		t.Fatalf("exhausted budget: %d %s", w.Code, w.Body)
	}
	if d := rec.last(t).Decision; d.Allowed || d.Source != policy.SourceBudget || d.Budget != "team" {
		t.Errorf("decision = %+v", d)
	}
}

func TestModelCallBudgetsWithoutServer(t *testing.T) {
	llm := fakeLLM(t)
	b := testBundle(llm.URL, "http://mcp.invalid")
	b.Budgets = []config.BudgetRef{{Name: "observed"}}
	p, _ := newTestProxy(t, b)
	if w := serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", chatBody, agentHeaders("")); w.Code != http.StatusOK {
		t.Errorf("a budget that only tracks usage blocked a call: %d", w.Code)
	}

	b.Budgets = append(b.Budgets, config.BudgetRef{Name: "team", Enforce: true})
	p, rec := newTestProxy(t, b)
	w := serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", chatBody, agentHeaders(""))
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("an enforced budget was not enforced without a ledger: %d", w.Code)
	}
	if d := rec.lastCall(t).Decision; d.Budget != "team" {
		t.Errorf("decision = %+v", d)
	}
}

func TestModelFallback(t *testing.T) {
	llm := fakeLLM(t)
	b := testBundle(llm.URL, "http://mcp.invalid")
	b.Budgets = []config.BudgetRef{{Name: "team", Enforce: true, Fallback: &kapv1alpha1.ModelFallback{AtPercent: 80}}}
	budgets := &fakeBudgets{fallback: map[string]string{"gpt-5": "gpt-5-mini", "gpt-5.1": "gpt-4o", "gpt-4o": "gpt-5-mini"}}
	p, rec := newTestProxy(t, b, func(o *Options) { o.Budgets = budgets })
	if f := budgets.budgets[0].Fallback; f == nil || f.AtPercent != 80 {
		t.Errorf("fallback passed on = %+v", f)
	}
	call := func(path, body string) (int, string) {
		w := serve(p.Handler(), http.MethodPost, "/llm/openai/"+path, body, agentHeaders("run-f"))
		return w.Code, w.Body.String()
	}

	// The upstream receives the replacement only, however the agent spells the field.
	for _, body := range []string{
		`{"model":"gpt-5","messages":[],"temperature":0.5}`,
		`{"Model":"gpt-5","messages":[],"temperature":0.5}`,
		`{"MO_DEL":"gpt-5","messages":[],"temperature":0.5}`,
	} {
		if code, resp := call("chat/completions", body); code != http.StatusOK || !strings.Contains(resp, `"model":"gpt-5-mini"`) {
			t.Fatalf("%s: %d %s", body, code, resp)
		}
		if got, want := string(llm.lastRequest(t).Body), `{"messages":[],"model":"gpt-5-mini","temperature":0.5}`; got != want {
			t.Errorf("%s was forwarded as %s", body, got)
		}
	}
	step := rec.last(t)
	if step.Model != "gpt-5-mini" || step.Fallback == nil || step.Fallback.RequestedModel != "gpt-5" || step.Fallback.Budget != "team" || !step.Decision.Allowed {
		t.Errorf("step = %+v, fallback %+v", step, step.Fallback)
	}
	// The cost is that of the model that was called: 1000 input and 500 output tokens.
	if step.Usage.CostMicros != 2000 {
		t.Errorf("cost = %d", step.Usage.CostMicros)
	}

	// The agent needs a grant for both models.
	if code, resp := call("chat/completions", `{"model":"gpt-5.1","messages":[]}`); code != http.StatusForbidden ||
		!strings.Contains(resp, `budget \"team\" replaces the model \"gpt-5.1\" with \"gpt-4o\"`) {
		t.Errorf("replacement without a grant: %d %s", code, resp)
	}
	if step := rec.last(t); step.Model != "gpt-4o" || step.Fallback == nil || step.Decision.Allowed || step.Decision.Source != policy.SourceCapability {
		t.Errorf("step = %+v", step)
	}
	if code, _ := call("chat/completions", `{"model":"gpt-4o","messages":[]}`); code != http.StatusForbidden {
		t.Errorf("requested model without a grant: %d", code)
	}
	if step := rec.last(t); step.Fallback != nil {
		t.Errorf("a model that is not granted was replaced: %+v", step.Fallback)
	}

	// Embeddings of different models cannot be compared.
	call("embeddings", `{"model":"gpt-5","input":"hi"}`)
	if got := string(llm.lastRequest(t).Body); !strings.Contains(got, `"gpt-5"`) || rec.last(t).Fallback != nil {
		t.Errorf("the model of an embedding was replaced: %s", got)
	}
}
