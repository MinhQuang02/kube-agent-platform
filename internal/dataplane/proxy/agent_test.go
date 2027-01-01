package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"k8s.io/utils/ptr"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

const fakeCard = `{"name":"Researcher","url":"http://localhost:9999/rpc","signatures":[{}]}`

// fakePeer is an A2A server that answers messages with a finished task.
func fakePeer(t *testing.T) *upstream {
	return newUpstream(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		w.Header().Set(HeaderRunID, "run-of-peer")
		if strings.HasSuffix(r.URL.Path, "agent-card.json") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, fakeCard)
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &m)
		if len(m.ID) == 0 {
			m.ID = json.RawMessage("null")
		}
		result := `{"kind":"task","id":"t1","contextId":"c1","status":{"state":"completed"}}`
		if m.Method == "GetExtendedAgentCard" {
			result = fakeCard
		}
		response := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, result)
		if strings.HasSuffix(m.Method, "/stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: %s\n\n", response)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, response)
	})
}

func agentBundle(peerURL string) *config.Bundle {
	b := testBundle("http://llm.invalid", "http://mcp.invalid")
	b.Agent.Spec.Agents = []kapv1alpha1.AgentAccess{{Agent: "researcher", Namespace: "team-b"}, {Agent: "writer"}}
	b.Peers = []config.PeerRef{{Namespace: "team-b", Name: "researcher", URL: peerURL + "/base"}}
	return b
}

func send(method, text string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":{"message":{"messageId":%q,"parts":[{"kind":"text","text":%q}]}}}`,
		method, randomID(), text)
}

func rpcError(t *testing.T, body string) string {
	t.Helper()
	var m struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(strings.TrimSpace(body), "data: ")), &m); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return m.Error.Message
}

func TestAgentCallForwarded(t *testing.T) {
	peer := fakePeer(t)
	b := agentBundle(peer.URL)
	b.Agent.Spec.Observability = &kapv1alpha1.ObservabilitySpec{PayloadCapture: kapv1alpha1.PayloadCaptureFull}
	tokens := &fakeTokens{}
	p, rec := newTestProxy(t, b, withTokens(tokens))

	for _, tt := range []struct{ path, body, wantPath, method string }{
		{"/a2a/researcher", send("message/send", "find papers"), "/base", "message/send"},
		{"/a2a/researcher/rpc", send("message/stream", "find papers"), "/base/rpc", "message/stream"},
		{"/a2a/researcher/v1/message:send", `{"message":{"parts":[{"text":"find papers"}]}}`, "/base/v1/message:send", "message:send"},
	} {
		h := http.Header{HeaderRunID: {"run-1"}, "Authorization": {"Bearer of-the-user"}, "Baggage": {"kap.run.id=run-1, a=1"},
			"X-Kap-Identity": {"forged"}, "X_Kap_Caller": {"forged"}, "Upgrade": {"h2c"}, "Connection": {"Upgrade"}}
		w := serve(p.Handler(), http.MethodPost, tt.path, tt.body, h)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"state":"completed"`) || w.Header().Get(HeaderRunID) != "" {
			t.Fatalf("%s: %d %v %s", tt.path, w.Code, w.Header(), w.Body)
		}
		got := peer.lastRequest(t)
		if got.Path != tt.wantPath || string(got.Body) != tt.body {
			t.Errorf("%s: upstream received %s %s", tt.path, got.Path, got.Body)
		}
		if got.Header.Get(HeaderIdentity) != "token-team-b/researcher" || got.Header.Get("Authorization") != "Bearer of-the-user" || got.Header.Get("Baggage") != "a=1" {
			t.Errorf("%s: upstream received headers %v", tt.path, got.Header)
		}
		for _, k := range []string{HeaderRunID, HeaderCaller, "X_kap_caller", "X_Kap_Caller", "Upgrade"} {
			if len(got.Header[k]) > 0 {
				t.Errorf("%s: header %s was relayed", tt.path, k)
			}
		}
		s := rec.last(t)
		if s.Kind != event.KindAgentCall || s.RunID != "run-1" || s.Peer != "team-b/researcher" || s.Target() != s.Peer || s.Method != tt.method ||
			s.TaskID != "t1" || s.ContextID != "c1" || s.TaskState != "completed" || s.PeerRun != "run-of-peer" || !s.Decision.Allowed || s.StatusCode != http.StatusOK {
			t.Errorf("%s: step = %+v", tt.path, s)
		}
		if !strings.Contains(string(s.Request), "find papers") || !strings.Contains(string(s.Response), "completed") {
			t.Errorf("%s: payloads = %s, %s", tt.path, s.Request, s.Response)
		}
		tc, ok := event.ParseTraceParent(got.Header.Get("Traceparent"))
		if want := event.StepContext(event.RunRef{Namespace: "team-a", Agent: "triage", Run: "run-1"}, "", s.ID); !ok || tc != want {
			t.Errorf("%s: trace context = %+v, want %+v", tt.path, tc, want)
		}
	}
	if tokens.requests[0] != "team-b/researcher run=run-1 depth=1 root=" {
		t.Errorf("token request = %s", tokens.requests[0])
	}

	const own = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	serve(p.Handler(), http.MethodPost, "/a2a/researcher", send("message/send", "x"), http.Header{"Traceparent": {own}})
	if got := peer.lastRequest(t).Header.Get("Traceparent"); got != own {
		t.Errorf("the trace context of the agent was replaced with %s", got)
	}
}

func TestAgentTaskRequestsAreNotSteps(t *testing.T) {
	peer := fakePeer(t)
	p, rec := newTestProxy(t, agentBundle(peer.URL), withTokens(&fakeTokens{}))
	for _, tt := range []struct{ method, path, body string }{
		{http.MethodPost, "/a2a/researcher", `{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"id":"t1"}}`},
		{http.MethodGet, "/a2a/researcher/v1/tasks/t1", ""},
	} {
		w := serve(p.Handler(), tt.method, tt.path, tt.body, http.Header{HeaderRunID: {"run-1"}})
		if w.Code != http.StatusOK || peer.lastRequest(t).Header.Get(HeaderIdentity) == "" {
			t.Errorf("%s: %d %s", tt.path, w.Code, w.Body)
		}
	}
	if steps := rec.all(); len(steps) != 0 {
		t.Errorf("steps = %+v", steps)
	}
}

func TestAgentCardPointsAtTheProxy(t *testing.T) {
	peer := fakePeer(t)
	p, _ := newTestProxy(t, agentBundle(peer.URL), withTokens(&fakeTokens{}))
	for _, tt := range []struct{ method, path, body string }{
		{http.MethodGet, "/a2a/researcher/.well-known/agent-card.json", ""},
		{http.MethodPost, "/a2a/researcher", `{"jsonrpc":"2.0","id":1,"method":"GetExtendedAgentCard"}`},
	} {
		w := serve(p.Handler(), tt.method, tt.path, tt.body, nil)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"url":"http://example.com/a2a/researcher`) || strings.Contains(w.Body.String(), "signatures") {
			t.Errorf("%s: %d %s", tt.path, w.Code, w.Body)
		}
		if w.Header().Get("Content-Length") != fmt.Sprint(w.Body.Len()) {
			t.Errorf("%s: Content-Length = %s", tt.path, w.Header().Get("Content-Length"))
		}
	}

	grpcOnly := newUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		_, _ = io.WriteString(w, `{"url":"grpc://x","preferredTransport":"GRPC"}`)
	})
	p, _ = newTestProxy(t, agentBundle(grpcOnly.URL), withTokens(&fakeTokens{}))
	w := serve(p.Handler(), http.MethodGet, "/a2a/researcher/.well-known/agent-card.json", "", nil)
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "cannot be relayed") {
		t.Errorf("card without a relayed interface: %d %s", w.Code, w.Body)
	}
}

func TestAgentCallDenials(t *testing.T) {
	peer := fakePeer(t)
	for _, tt := range []struct {
		name, path string
		change     func(*config.Bundle)
		source     policy.Source
		reason     string
	}{
		{name: "not granted", path: "/a2a/admin", source: policy.SourceCapability, reason: `agent "admin" is not granted`},
		{name: "not admitted", path: "/a2a/writer", source: policy.SourceCapability, reason: `agent "team-a/writer" does not exist`},
		{name: "guardrail on the text", source: policy.SourcePolicy, reason: "no secrets", change: func(b *config.Bundle) {
			b.Policies = append(b.Policies, denyPolicy(kapv1alpha1.PolicyRule{
				Name: "no-secrets", Action: kapv1alpha1.RuleActionDeny, Message: "no secrets",
				Match: kapv1alpha1.RuleMatch{Agents: []string{"team-b/*"}}, When: `request.agent.text.contains("find")`,
			}))
		}},
		{name: "quarantined", source: policy.SourceAgentState, reason: "quarantined", change: func(b *config.Bundle) {
			b.Agent.Spec.Quarantine = &kapv1alpha1.QuarantineSpec{}
		}},
		{name: "stopped run", source: policy.SourceLimit, reason: "was stopped", change: func(b *config.Bundle) {
			b.StoppedRuns = map[string]string{"run-1": "operator"}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := agentBundle(peer.URL)
			if tt.change != nil {
				tt.change(b)
			}
			p, rec := newTestProxy(t, b, withTokens(&fakeTokens{}))
			if tt.path == "" {
				tt.path = "/a2a/researcher"
			}
			before := len(peer.received())
			w := serve(p.Handler(), http.MethodPost, tt.path, send("message/send", "find papers"), http.Header{HeaderRunID: {"run-1"}})
			if w.Code != http.StatusOK || !strings.Contains(rpcError(t, w.Body.String()), tt.reason) || w.Header().Get("X-Kap-Error") == "" {
				t.Errorf("JSON-RPC: %d %s", w.Code, w.Body)
			}
			if s := rec.last(t); s.Decision.Allowed || s.Decision.Source != tt.source || s.Kind != event.KindAgentCall {
				t.Errorf("step = %+v", s)
			}
			w = serve(p.Handler(), http.MethodPost, tt.path+"/message:send", `{"message":{"parts":[{"text":"find"}]}}`, http.Header{HeaderRunID: {"run-1"}})
			if w.Code != http.StatusForbidden {
				t.Errorf("HTTP+JSON: %d %s", w.Code, w.Body)
			}
			if len(peer.received()) != before {
				t.Error("a denied call reached the agent")
			}
		})
	}
}

func TestAgentRequestsThatAreNotRelayed(t *testing.T) {
	peer := fakePeer(t)
	p, rec := newTestProxy(t, agentBundle(peer.URL), withTokens(&fakeTokens{}))
	for _, tt := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, "/a2a/admin", `{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"id":"t1"}}`, http.StatusOK},
		{http.MethodGet, "/a2a/admin/.well-known/agent-card.json", "", http.StatusForbidden},
		{http.MethodGet, "/a2a/researcher/%2e%2e/admin/.well-known/agent-card.json", "", http.StatusBadRequest},
		{http.MethodGet, "/a2a/researcher/admin", "", http.StatusNotFound},
		{http.MethodPut, "/a2a/researcher", send("message/send", "x"), http.StatusNotFound},
		{http.MethodPost, "/a2a/researcher", `[` + send("message/send", "x") + `]`, http.StatusBadRequest},
		{http.MethodPost, "/a2a/researcher", `{"jsonrpc":"2.0","id":1,"method":"message/send","METHOD":"tasks/get"}`, http.StatusBadRequest},
		{http.MethodPost, "/a2a/researcher/tasks/t1:cancel", send("message/send", "x"), http.StatusBadRequest},
	} {
		w := serve(p.Handler(), tt.method, tt.path, tt.body, nil)
		if w.Code != tt.status || !strings.Contains(w.Body.String(), `"error"`) {
			t.Errorf("%s %s: %d %s", tt.method, tt.path, w.Code, w.Body)
		}
	}
	if len(rec.all()) != 0 || len(peer.received()) != 0 {
		t.Errorf("steps = %+v, relayed %d requests", rec.all(), len(peer.received()))
	}
}

func TestAgentCallFailures(t *testing.T) {
	peer := fakePeer(t)
	call := func(p *Proxy) *httptest.ResponseRecorder {
		return serve(p.Handler(), http.MethodPost, "/a2a/researcher", send("message/send", "x"), nil)
	}
	p, rec := newTestProxy(t, agentBundle(peer.URL), withTokens(&fakeTokens{err: errors.New("server down")}))
	if w := call(p); !strings.Contains(rpcError(t, w.Body.String()), "identity token") || len(peer.received()) != 0 {
		t.Errorf("without a token: %s", w.Body)
	}
	if s := rec.lastCall(t); s.StatusCode != http.StatusServiceUnavailable || !strings.Contains(s.Error, "server down") {
		t.Errorf("step = %+v", s)
	}
	p, _ = newTestProxy(t, agentBundle(peer.URL))
	if w := call(p); !strings.Contains(rpcError(t, w.Body.String()), "identity token") || len(peer.received()) != 0 {
		t.Errorf("without a token source: %s", w.Body)
	}
	p, rec = newTestProxy(t, agentBundle("http://127.0.0.1:1"), withTokens(&fakeTokens{}))
	if w := call(p); !strings.Contains(rpcError(t, w.Body.String()), "could not be reached") {
		t.Errorf("unreachable agent: %s", w.Body)
	}
	if s := rec.lastCall(t); s.StatusCode != http.StatusBadGateway || s.Error == "" {
		t.Errorf("step = %+v", s)
	}
	failing := newUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32001,"message":"secret"}}`)
	})
	p, rec = newTestProxy(t, agentBundle(failing.URL), withTokens(&fakeTokens{}))
	call(p)
	if s := rec.lastCall(t); s.Error != "the agent answered with JSON-RPC error -32001" {
		t.Errorf("step error = %q", s.Error)
	}
}

func TestAgentCallLimits(t *testing.T) {
	peer := fakePeer(t)
	b := agentBundle(peer.URL)
	b.Agent.Spec.Limits = &kapv1alpha1.RunLimits{MaxDelegationDepth: ptr.To[int32](2), LoopDetection: &kapv1alpha1.LoopDetection{MaxIdenticalToolCalls: 2}}
	tokens := &fakeTokens{}
	p, rec := newTestProxy(t, b, withTokens(tokens))
	call := func(run, text string) string {
		w := serve(p.Handler(), http.MethodPost, "/a2a/researcher", send("message/send", text), http.Header{HeaderRunID: {run}})
		return rpcError(t, w.Body.String())
	}
	for range 2 {
		if e := call("run-1", "same"); e != "" {
			t.Fatal(e)
		}
	}
	if e := call("run-1", "same"); !strings.Contains(e, "loop detected") || rec.last(t).Decision.Limit != "loopDetection" {
		t.Errorf("third identical message: %q", e)
	}

	begin(&p.inbound, "deep", originFrom("r1", 1), nil, true)
	if e := call("deep", "a"); e != "" {
		t.Errorf("call at depth 2: %q", e)
	}
	if got := tokens.requests[len(tokens.requests)-1]; got != "team-b/researcher run=deep depth=2 root=team-a/caller/r1" {
		t.Errorf("token request = %s", got)
	}
	if o := rec.last(t).Origin; o == nil || o.Depth != 1 || o.Parent.Run != "r1" {
		t.Errorf("origin of the step = %+v", o)
	}
	begin(&p.inbound, "deeper", originFrom("r1", 2), nil, true)
	if e := call("deeper", "a"); !strings.Contains(e, "chain of delegation") || rec.last(t).Decision.Limit != "maxDelegationDepth" {
		t.Errorf("call at depth 3: %q", e)
	}
	// A call that names a run of its own cannot shed the depth of the runs in
	// progress, while the run of a user keeps its own.
	if e := call("invented", "a"); !strings.Contains(e, "chain of delegation") || rec.last(t).Origin != nil {
		t.Errorf("call of an unknown run: %q", e)
	}
	begin(&p.inbound, "user", nil, nil, true)
	if e := call("user", "a"); e != "" {
		t.Errorf("call of a user's run: %q", e)
	}
	// Neither can a call after the response.
	for _, run := range []string{"deep", "deeper", "user"} {
		p.inbound.done(run, false, time.Now())
	}
	if e := call("deeper", "b"); !strings.Contains(e, "chain of delegation") {
		t.Errorf("call after the end of the run: %q", e)
	}
}
