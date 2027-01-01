package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"k8s.io/utils/ptr"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/identity"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

func TestAuthorizeEgress(t *testing.T) {
	b := testBundle("http://llm.invalid", "http://mcp.invalid")
	b.Agent.Spec.Egress = &kapv1alpha1.EgressSpec{AllowedHosts: []string{"pypi.org", "*.example.com"}}
	b.Policies = append(b.Policies, denyPolicy(kapv1alpha1.PolicyRule{
		Name: "no-plain-http", Action: kapv1alpha1.RuleActionDeny,
		Match: kapv1alpha1.RuleMatch{Operations: []kapv1alpha1.Operation{kapv1alpha1.OperationEgress}},
		When:  `request.egress.port == 80`,
	}))
	p, rec := newTestProxy(t, b)

	tests := []struct {
		host   string
		port   int
		allow  bool
		source policy.Source
	}{
		{"pypi.org", 443, true, ""},
		{"PyPI.org.", 443, true, ""},
		{"files.example.com", 443, true, ""},
		{"example.com", 443, false, policy.SourceCapability},
		{"api.openai.com", 443, false, policy.SourceCapability},
		{"pypi.org", 80, false, policy.SourcePolicy},
	}
	for _, tt := range tests {
		d := p.AuthorizeEgress(nil, tt.host, tt.port)
		if d.Allowed != tt.allow || d.Source != tt.source {
			t.Errorf("AuthorizeEgress(%s:%d) = %+v", tt.host, tt.port, d)
		}
	}
	steps := rec.all()
	if len(steps) != len(tests) {
		t.Fatalf("got %d steps, want %d", len(steps), len(tests))
	}
	if s := steps[1]; s.Kind != event.KindEgress || s.Host != "pypi.org" || s.Port != 443 || s.RunID != "" {
		t.Errorf("step = %+v", s)
	}
}

func TestLockdown(t *testing.T) {
	b := testBundle("http://llm.invalid", "http://mcp.invalid")
	b.Agent.Spec.Egress = &kapv1alpha1.EgressSpec{AllowedHosts: []string{"pypi.org"}}
	p, _ := newTestProxy(t, b)
	if d := p.AuthorizeEgress(nil, "pypi.org", 443); !d.Allowed {
		t.Fatalf("decision before the lockdown = %+v", d)
	}
	p.Lockdown("first")
	p.Lockdown("second")
	if p.LockdownReason() != "first" {
		t.Errorf("lockdown reason = %q", p.LockdownReason())
	}
	d := p.AuthorizeEgress(nil, "pypi.org", 443)
	if d.Allowed || d.Source != policy.SourceAgentState || !strings.Contains(d.Reason, "locked down: first") {
		t.Errorf("decision after the lockdown = %+v", d)
	}
}

func TestAuthorizeEgressRunState(t *testing.T) {
	b := testBundle("http://llm.invalid", "http://mcp.invalid")
	b.Agent.Spec.Mode = kapv1alpha1.AgentModeTask
	b.Agent.Spec.Egress = &kapv1alpha1.EgressSpec{AllowedHosts: []string{"pypi.org"}}
	b.StoppedRuns = map[string]string{"pod-uid": "operator request"}
	p, rec := newTestProxy(t, b)

	d := p.AuthorizeEgress(nil, "pypi.org", 443)
	if d.Allowed || d.Source != policy.SourceLimit || !strings.Contains(d.Reason, "operator request") {
		t.Errorf("decision = %+v", d)
	}
	if s := rec.last(t); s.RunID != "pod-uid" {
		t.Errorf("step run = %q", s.RunID)
	}

	b.Agent.Spec.Quarantine = &kapv1alpha1.QuarantineSpec{}
	p.Update(buildSnapshot(t, b))
	if d := p.AuthorizeEgress(nil, "pypi.org", 443); d.Source != policy.SourceAgentState {
		t.Errorf("quarantined decision = %+v", d)
	}

	if d := New(Options{}).AuthorizeEgress(nil, "pypi.org", 443); d.Allowed {
		t.Error("unconfigured proxy allowed egress")
	}
}

// agentServer is a fake agent that calls its model through the proxy for every
// request it serves, without propagating the run ID.
func agentServer(t *testing.T, p *Proxy, seen chan<- http.Header) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Clone()
		resp := serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", chatBody, http.Header{"Content-Type": {"application/json"}})
		// The agent cannot set the run ID reported to callers.
		w.Header().Set(HeaderRunID, "spoofed")
		w.WriteHeader(resp.Code)
		_, _ = io.WriteString(w, "handled "+r.URL.Path)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestInboundRunAttribution(t *testing.T) {
	llm := fakeLLM(t)
	p, rec := newTestProxy(t, testBundle(llm.URL, "http://mcp.invalid"))
	seen := make(chan http.Header, 4)
	agent := agentServer(t, p, seen)
	target, _ := url.Parse(agent.URL)
	inbound := p.Inbound(target)

	w := serve(inbound, http.MethodGet, "/work?x=1", "", http.Header{"Baggage": {"tenant=a"}})
	if w.Code != http.StatusOK || w.Body.String() != "handled /work" {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	h := <-seen
	runID := h.Get(HeaderRunID)
	if !strings.HasPrefix(runID, "run-") {
		t.Fatalf("agent received run header %q", runID)
	}
	if got := baggageValue(h.Values("Baggage"), BaggageRunID); got != runID {
		t.Errorf("agent received baggage %v", h.Values("Baggage"))
	}
	if got := w.Header().Values(HeaderRunID); len(got) != 1 || got[0] != runID {
		t.Errorf("caller received run header %v, want %s", got, runID)
	}
	if baggageValue(h.Values("Baggage"), "tenant") != "a" {
		t.Error("existing baggage was dropped")
	}

	steps := rec.all()
	if len(steps) != 2 {
		t.Fatalf("got %d steps: %+v", len(steps), steps)
	}
	if steps[0].Kind != event.KindModelCall || steps[0].RunID != runID {
		t.Errorf("model call step = %+v", steps[0])
	}
	ended := steps[1]
	if ended.Kind != event.KindRunEnded || ended.RunID != runID || ended.RunUsage == nil || ended.RunUsage.Steps != 1 || ended.RunUsage.Tokens != 1500 {
		t.Errorf("run ended step = %+v", ended)
	}
	if p.Tracker().Len() != 0 {
		t.Error("run was not removed after the request completed")
	}
}

func TestInboundExplicitRun(t *testing.T) {
	llm := fakeLLM(t)
	p, rec := newTestProxy(t, testBundle(llm.URL, "http://mcp.invalid"))
	seen := make(chan http.Header, 4)
	agent := agentServer(t, p, seen)
	target, _ := url.Parse(agent.URL)

	for range 2 {
		serve(p.Inbound(target), http.MethodPost, "/", "", http.Header{"Baggage": {"kap.run.id=conversation-7"}})
		if h := <-seen; h.Get(HeaderRunID) != "conversation-7" || len(h.Values("Baggage")) != 1 {
			t.Errorf("agent received %v", h)
		}
	}
	for _, s := range rec.all() {
		if s.Kind == event.KindRunEnded {
			t.Errorf("explicit run ended with a request: %+v", s)
		}
	}
	if u := p.Tracker().Usage(p.Tracker().Run("conversation-7")); u.Steps != 2 {
		t.Errorf("run usage = %+v", u)
	}

	// A negative idle period expires every run regardless of clock resolution.
	p.ExpireRuns(-time.Second)
	if s := rec.last(t); s.Kind != event.KindRunEnded || s.RunID != "conversation-7" || s.RunUsage.Steps != 2 {
		t.Errorf("expired run step = %+v", s)
	}
}

// A run has the same ID for the agent, in the limits and in the records.
func TestLongRunIDsAreShortened(t *testing.T) {
	llm := fakeLLM(t)
	p, rec := newTestProxy(t, testBundle(llm.URL, "http://mcp.invalid"))
	seen := make(chan http.Header, 1)
	target, _ := url.Parse(agentServer(t, p, seen).URL)
	long := strings.Repeat("x", 5000)
	serve(p.Inbound(target), http.MethodPost, "/", "", http.Header{HeaderRunID: {long}})
	id := (<-seen).Get(HeaderRunID)
	if id != event.BoundID(long) || len(id) > 256 {
		t.Errorf("run ID = %q", id)
	}
	if s := rec.last(t); s.RunID != id {
		t.Errorf("the call is recorded in run %q, want %q", s.RunID, id)
	}
	// The agent may pass on the ID that it received, or the original one.
	for _, sent := range []string{id, long} {
		serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", `{"model":"gpt-5-mini","messages":[]}`,
			http.Header{"Content-Type": {"application/json"}, HeaderRunID: {sent}})
		if s := rec.last(t); s.RunID != id {
			t.Errorf("a call with the run ID %.10q is recorded in run %q, want %q", sent, s.RunID, id)
		}
	}
}

// The limits of a task apply to its whole pod: neither an idle period nor runs
// that the agent names itself grant another allowance.
func TestTaskLimitsCoverThePod(t *testing.T) {
	llm := fakeLLM(t)
	b := testBundle(llm.URL, "http://mcp.invalid")
	b.Agent.Spec.Mode = kapv1alpha1.AgentModeTask
	b.Agent.Spec.Limits = &kapv1alpha1.RunLimits{MaxSteps: ptr.To[int32](2)}
	p, rec := newTestProxy(t, b)
	call := func(runID string) int {
		h := http.Header{"Content-Type": {"application/json"}}
		if runID != "" {
			h.Set(HeaderRunID, runID)
		}
		return serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", `{"model":"gpt-5-mini","messages":[]}`, h).Code
	}

	if code := call(""); code != http.StatusOK {
		t.Fatalf("first call = %d", code)
	}
	p.ExpireRuns(-time.Second)
	if s := rec.last(t); s.Kind == event.KindRunEnded {
		t.Fatalf("the run of the pod ended while the pod runs: %+v", s)
	}
	if code := call("part-1"); code != http.StatusOK {
		t.Fatalf("second call = %d", code)
	}
	for _, id := range []string{"", "part-1", "part-2"} {
		if code := call(id); code != http.StatusForbidden {
			t.Errorf("call of run %q beyond the limit = %d, want %d", id, code, http.StatusForbidden)
		}
	}

	p.EndRuns()
	ended := map[string]int64{}
	for _, s := range rec.all() {
		if s.Kind == event.KindRunEnded {
			ended[s.RunID] = s.RunUsage.Steps
		}
	}
	if ended["pod-uid"] != 2 || ended["part-1"] != 1 {
		t.Errorf("steps of ended runs = %v", ended)
	}
}

func TestRunsWithOnlyDeniedRequestsEnd(t *testing.T) {
	b := testBundle("http://llm.invalid", "http://mcp.invalid")
	b.Agent.Spec.Mode = kapv1alpha1.AgentModeTask
	p, rec := newTestProxy(t, b)

	// The task's only request is an egress connection that is not granted.
	if d := p.AuthorizeEgress(nil, "example.com", 443); d.Allowed {
		t.Fatalf("egress decision = %+v", d)
	}
	p.EndRun("pod-uid")
	ended := rec.last(t)
	if ended.Kind != event.KindRunEnded || ended.RunID != "pod-uid" || ended.RunUsage == nil || ended.RunUsage.Steps != 0 {
		t.Errorf("run end = %+v", ended)
	}

	// A run without any request is not reported.
	before := len(rec.all())
	p.EndRun("unused")
	if len(rec.all()) != before {
		t.Errorf("a run without requests was reported: %+v", rec.last(t))
	}
}

func TestInboundTraceContext(t *testing.T) {
	llm := fakeLLM(t)
	p, rec := newTestProxy(t, testBundle(llm.URL, "http://mcp.invalid"))
	seen := make(chan http.Header, 4)
	agent := agentServer(t, p, seen)
	target, _ := url.Parse(agent.URL)
	const tp = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

	before := time.Now()
	serve(p.Inbound(target), http.MethodGet, "/", "", http.Header{"Traceparent": {tp}})
	if h := <-seen; h.Get("Traceparent") != tp {
		t.Errorf("the agent did not receive the trace context: %v", h)
	}
	steps := rec.all()
	if len(steps) != 2 {
		t.Fatalf("got %d steps", len(steps))
	}
	for _, s := range steps {
		if s.TraceParent != tp {
			t.Errorf("%s step trace context = %q", s.Kind, s.TraceParent)
		}
	}
	if started := steps[1].RunUsage.StartedAt; started.Before(before) || started.After(steps[0].Time) {
		t.Errorf("run start = %v, first step at %v", started, steps[0].Time)
	}

	// An invalid trace context is ignored.
	serve(p.Inbound(target), http.MethodGet, "/", "", http.Header{"Traceparent": {"00-invalid"}})
	<-seen
	if s := rec.last(t); s.TraceParent != "" {
		t.Errorf("invalid trace context recorded: %q", s.TraceParent)
	}
}

func TestInboundTaskAgentRelaysOnly(t *testing.T) {
	b := testBundle("http://llm.invalid", "http://mcp.invalid")
	b.Agent.Spec.Mode = kapv1alpha1.AgentModeTask
	p, _ := newTestProxy(t, b)
	var got http.Header
	agent := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Clone() }))
	defer agent.Close()
	target, _ := url.Parse(agent.URL)

	if w := serve(p.Inbound(target), http.MethodGet, "/", "", nil); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if got.Get(HeaderRunID) != "" {
		t.Error("task agent received a minted run ID")
	}
}

func TestInboundAgentUnreachable(t *testing.T) {
	p, _ := newTestProxy(t, testBundle("http://llm.invalid", "http://mcp.invalid"))
	agent := httptest.NewServer(http.NotFoundHandler())
	agent.Close()
	target, _ := url.Parse(agent.URL)
	w := serve(p.Inbound(target), http.MethodGet, "/", "", nil)
	if w.Code != http.StatusBadGateway || w.Header().Get("Connection") != "close" {
		t.Errorf("status = %d, headers = %v", w.Code, w.Header())
	}
}

// Proxies remove the headers that the Connection header lists, and servers that
// pass headers in environment variables take underscores for dashes. A client
// must not use either to change what the agent learns about its request.
func TestClientsCannotAlterPlatformHeaders(t *testing.T) {
	var p *Proxy
	var seen http.Header
	agent := inboundAgent(t, &p, func(_ http.ResponseWriter, r *http.Request) { seen = r.Header.Clone() })
	b := userBundle("http://mcp.invalid")
	b.Agent.Spec.A2A = &kapv1alpha1.A2ASpec{Callers: []kapv1alpha1.A2ACaller{{Namespace: "team-b"}}}
	planner := &identity.AgentClaims{Namespace: "team-b", Agent: "planner", Run: "parent", Delegation: &identity.Delegation{Depth: 1}}
	p, _ = newTestProxy(t, b, withUsers(&fakeUsers{}), withCallers(fakeCallers{"planner-token": planner}))

	h := bearer("user:alice")
	h.Set(HeaderIdentity, "planner-token")
	h["Connection"] = []string{"X-Kap-User, x-kap-caller", "X-Kap-Run-Id, Baggage"}
	h["X_Kap_Run_Id"] = []string{"run-of-bob"}
	h["X-Kap_run-Id"] = []string{"run-of-bob"}
	h.Set("Baggage", "tenant=acme")
	w := serve(agent, http.MethodPost, "/ask", "question", h)
	run := w.Header().Get(HeaderRunID)
	if w.Code != http.StatusOK || run == "" {
		t.Fatalf("%d %s, run %q", w.Code, w.Body, run)
	}
	if seen.Get(HeaderUser) != "alice" || seen.Get(HeaderCaller) != "team-b/planner" || seen.Get(HeaderRunID) != run {
		t.Errorf("the agent received %v", seen)
	}
	if got := baggageValue(seen.Values("Baggage"), BaggageRunID); got != run {
		t.Errorf("baggage names the run %q, want %q", got, run)
	}
	for name, values := range seen {
		if name != HeaderRunID && sameHeader(name, HeaderRunID) {
			t.Errorf("the agent received %s: %v", name, values)
		}
	}
}
