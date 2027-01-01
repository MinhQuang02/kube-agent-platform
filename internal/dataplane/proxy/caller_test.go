package proxy

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/identity"
)

// fakeCallers accepts the tokens of its map.
type fakeCallers map[string]*identity.AgentClaims

func (f fakeCallers) Verify(_ context.Context, token, audience string) (*identity.Claims, error) {
	if token == "unverifiable" {
		return nil, fmt.Errorf("%w: no keys", ErrVerification)
	}
	c, ok := f[token]
	if !ok || audience != "kap:agent:team-a:triage" {
		return nil, identity.ErrSignature
	}
	return &identity.Claims{Kap: *c}, nil
}

func withCallers(c CallerVerifier) func(*Options) {
	return func(o *Options) { o.Callers = c }
}

// servingAgent is an agent with an A2A server that calls act while it handles a
// request, and answers with a task in the state that act returns.
func servingAgent(t *testing.T, p **Proxy, act func(h http.Header) string) http.Handler {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":{"kind":"task","id":"t1","status":{"state":%q}}}`, act(r.Header))
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*p).Inbound(u).ServeHTTP(w, r) })
}

func servingBundle(spec *kapv1alpha1.A2ASpec) *config.Bundle {
	b := testBundle("http://llm.invalid", "http://mcp.invalid")
	b.Agent.Spec.A2A = spec
	b.Agent.Spec.Egress = &kapv1alpha1.EgressSpec{AllowedHosts: []string{"pypi.org"}}
	return b
}

var jsonHeader = http.Header{"Content-Type": {"application/json"}}

func withToken(token string) http.Header {
	h := jsonHeader.Clone()
	h.Set(HeaderIdentity, token)
	return h
}

func TestInboundAgentCalls(t *testing.T) {
	callers := fakeCallers{
		"planner": {Namespace: "team-a", Agent: "planner", Run: "p1", Delegation: &identity.Delegation{Depth: 2,
			Root: &identity.RunRef{Namespace: "team-c", Agent: "front", Run: "f1"}}},
		"stranger": {Namespace: "team-z", Agent: "x", Run: "z1", Delegation: &identity.Delegation{Depth: 1}},
		"tool":     {Namespace: "team-a", Agent: "planner", Run: "p1"},
	}
	var p *Proxy
	var seen http.Header
	agent := servingAgent(t, &p, func(h http.Header) string {
		seen = h
		p.AuthorizeEgress(nil, "pypi.org", 443)
		return "completed"
	})
	p, rec := newTestProxy(t, servingBundle(&kapv1alpha1.A2ASpec{URL: "http://triage"}), withCallers(callers))

	h := withToken("planner")
	h.Set(HeaderRunID, "chosen-by-the-caller")
	h.Set("Baggage", "kap.run.id=chosen-by-the-caller,a=1")
	h.Set("X_kap_caller", "team-a/admin")
	w := serve(agent, http.MethodPost, "/", send("message/send", "hi"), h)
	id := w.Header().Get(HeaderRunID)
	if w.Code != http.StatusOK || !strings.HasPrefix(id, "run-") {
		t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
	}
	if seen.Get(HeaderCaller) != "team-a/planner" || seen.Get(HeaderIdentity) != "" || seen.Get(HeaderRunID) != id || len(seen["X_kap_caller"]) > 0 {
		t.Errorf("the agent received %v", seen)
	}
	if got := strings.Join(seen.Values("Baggage"), ","); got != "a=1,kap.run.id="+id {
		t.Errorf("baggage = %s", got)
	}
	want := event.Origin{Parent: event.RunRef{Namespace: "team-a", Agent: "planner", Run: "p1"},
		Root: event.RunRef{Namespace: "team-c", Agent: "front", Run: "f1"}, Depth: 2}
	steps := rec.all()
	if len(steps) != 2 || steps[0].Kind != event.KindEgress || steps[1].Kind != event.KindRunEnded {
		t.Fatalf("steps = %+v", steps)
	}
	for _, s := range steps {
		if s.RunID != id || s.Origin == nil || *s.Origin != want {
			t.Errorf("%s step of run %s has origin %+v", s.Kind, s.RunID, s.Origin)
		}
	}

	// Requests of users are served as before, and cannot claim to be an agent.
	h = jsonHeader.Clone()
	h.Set(HeaderCaller, "team-a/planner")
	if w := serve(agent, http.MethodPost, "/", send("message/send", "hi"), h); w.Code != http.StatusOK || seen.Get(HeaderCaller) != "" {
		t.Errorf("request of a user: %d, caller %q", w.Code, seen.Get(HeaderCaller))
	}
	if o := rec.last(t).Origin; o != nil {
		t.Errorf("origin of a user's run = %+v", o)
	}
	for token, status := range map[string]int{
		"stranger": http.StatusForbidden, "tool": http.StatusForbidden, "forged": http.StatusForbidden, "unverifiable": http.StatusServiceUnavailable,
	} {
		seen = nil
		if w := serve(agent, http.MethodPost, "/", send("message/send", "hi"), withToken(token)); w.Code != status || seen != nil {
			t.Errorf("%s: %d %s", token, w.Code, w.Body)
		}
	}
	p, _ = newTestProxy(t, servingBundle(nil), withCallers(callers))
	if w := serve(agent, http.MethodPost, "/", send("message/send", "hi"), withToken("planner")); w.Code != http.StatusForbidden {
		t.Errorf("agent without spec.a2a: %d", w.Code)
	}
}

func TestInboundAgentsOnly(t *testing.T) {
	callers := fakeCallers{"planner": {Namespace: "team-a", Agent: "planner", Delegation: &identity.Delegation{Depth: 1}}}
	served := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served++ }))
	defer srv.Close()
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var port int
	if _, err := fmt.Sscan(target.Port(), &port); err != nil {
		t.Fatal(err)
	}
	p, rec := newTestProxy(t, servingBundle(&kapv1alpha1.A2ASpec{URL: "http://triage", AgentsOnly: true}), withCallers(callers),
		func(o *Options) { o.Probes = []Probe{{Port: port, Path: "/healthz?full=1"}} })
	h := p.Inbound(target)

	for _, tt := range []struct {
		method, path string
		header       http.Header
		status       int
	}{
		{http.MethodPost, "/", nil, http.StatusForbidden},
		{http.MethodGet, "/.well-known/agent-card.json", nil, http.StatusForbidden},
		{http.MethodGet, "/healthz", nil, http.StatusForbidden},
		{http.MethodPost, "/healthz?full=1", nil, http.StatusForbidden},
		{http.MethodGet, "/healthz?full=1", nil, http.StatusOK},
		{http.MethodPost, "/", withToken("planner"), http.StatusOK},
		{http.MethodGet, "/.well-known/agent-card.json", withToken("planner"), http.StatusOK},
	} {
		before := served
		w := serve(h, tt.method, tt.path, "{}", tt.header)
		if w.Code != tt.status || (served > before) != (tt.status == http.StatusOK) {
			t.Errorf("%s %s with %v: %d", tt.method, tt.path, tt.header, w.Code)
		}
	}
	if len(rec.all()) != 0 {
		t.Errorf("steps = %+v", rec.all())
	}
	unconfigured := New(Options{Probes: []Probe{{Port: port, Path: "/healthz"}}}).Inbound(target)
	if w := serve(unconfigured, http.MethodPost, "/", "{}", nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("before the configuration: %d", w.Code)
	}
	if w := serve(unconfigured, http.MethodGet, "/healthz", "", nil); w.Code != http.StatusOK {
		t.Errorf("probe before the configuration: %d", w.Code)
	}
}

func TestInboundRunsFollowTasks(t *testing.T) {
	planner := func(run string) *identity.AgentClaims {
		return &identity.AgentClaims{Namespace: "team-a", Agent: "planner", Run: run, Delegation: &identity.Delegation{Depth: 1}}
	}
	callers := fakeCallers{"p1": planner("p1"), "p2": planner("p2")}
	var p *Proxy
	state := "working"
	agent := servingAgent(t, &p, func(http.Header) string { return state })
	p, rec := newTestProxy(t, servingBundle(&kapv1alpha1.A2ASpec{URL: "http://triage"}), withCallers(callers))
	request := func(token, body string) string {
		t.Helper()
		w := serve(agent, http.MethodPost, "/", body, withToken(token))
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return w.Header().Get(HeaderRunID)
	}
	const poll = `{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"id":"t1"}}`
	const reply = `{"jsonrpc":"2.0","id":1,"method":"message/send","params":{"message":{"taskId":"t1","parts":[{"text":"yes"}]}}}`

	first := request("p1", send("message/send", "start"))
	if len(rec.all()) != 0 {
		t.Fatalf("the run ended before its task: %+v", rec.all())
	}
	// The agent works on the task after it answered.
	p.AuthorizeEgress(nil, "pypi.org", 443)
	if s := rec.last(t); s.RunID != first || s.Origin == nil {
		t.Errorf("background work belongs to run %q, want %q", s.RunID, first)
	}
	state = "input-required"
	if got := request("p1", poll); got != first {
		t.Errorf("run of a poll = %s, want %s", got, first)
	}
	p.AuthorizeEgress(nil, "pypi.org", 443)
	if s := rec.last(t); s.RunID == first {
		t.Error("work was attributed to a run that waits for its client")
	}
	if got := request("p1", reply); got != first {
		t.Errorf("run of a reply = %s, want %s", got, first)
	}
	// A reply that another run of the caller sends starts a run linked to it.
	state = "working"
	second := request("p2", reply)
	if second == first {
		t.Error("the reply of another run continued the run")
	}
	ended := func() (ids []string) {
		for _, s := range rec.all() {
			if s.Kind == event.KindRunEnded && s.Origin != nil {
				ids = append(ids, s.RunID+"<-"+s.Origin.Parent.Run)
			}
		}
		return ids
	}
	if got := ended(); len(got) != 1 || got[0] != first+"<-p1" {
		t.Errorf("ended runs = %v, want the first one", got)
	}
	state = "completed"
	request("p2", poll)
	if got := ended(); len(got) != 2 || got[1] != second+"<-p2" {
		t.Errorf("ended runs = %v, want both", got)
	}

	// Without a final state, the run ends when it has been idle.
	state = "submitted"
	third := request("p1", send("message/send", "again"))
	time.Sleep(20 * time.Millisecond)
	p.ExpireRuns(time.Millisecond)
	if got := ended(); len(got) != 3 || got[2] != third+"<-p1" {
		t.Errorf("ended runs = %v, want the idle one", got)
	}
	if n := len(p.inbound.runs) + len(p.inbound.tasks); n != 0 {
		t.Errorf("%d runs and tasks are still tracked", n)
	}
}

func TestPoliciesSeeTheCaller(t *testing.T) {
	b := servingBundle(&kapv1alpha1.A2ASpec{URL: "http://triage"})
	b.Policies = []kapv1alpha1.AgentPolicy{denyPolicy(kapv1alpha1.PolicyRule{
		Name: "users-only", Action: kapv1alpha1.RuleActionDeny, When: `run.depth > 0 && run.caller.agent == "caller"`,
	})}
	p, _ := newTestProxy(t, b)
	if d := p.AuthorizeEgress(nil, "pypi.org", 443); !d.Allowed {
		t.Errorf("without a caller: %+v", d)
	}
	begin(&p.inbound, "delegated", originFrom("r1", 1), nil, true)
	begin(&p.inbound, "user", nil, nil, true)
	if d := p.AuthorizeEgress(http.Header{HeaderRunID: {"user"}}, "pypi.org", 443); !d.Allowed {
		t.Errorf("run of a user: %+v", d)
	}
	if d := p.AuthorizeEgress(http.Header{HeaderRunID: {"delegated"}}, "pypi.org", 443); d.Allowed {
		t.Error("the run of an agent call was allowed")
	}
	// The request could belong to either run.
	if d := p.AuthorizeEgress(nil, "pypi.org", 443); d.Allowed {
		t.Error("a request that may belong to the agent call was allowed")
	}
}
