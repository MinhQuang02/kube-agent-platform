package proxy

import (
	"context"
	"net/http"
	"testing"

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
