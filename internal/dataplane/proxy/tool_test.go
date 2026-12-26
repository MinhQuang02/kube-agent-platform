package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"k8s.io/utils/ptr"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/mcp"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

const toolsListResult = `{"tools":[{"name":"search_tickets","inputSchema":{}},{"name":"create_ticket","inputSchema":{}},{"name":"delete_ticket","inputSchema":{}}]}`

// fakeMCP is a tool server that speaks MCP over Streamable HTTP. It answers
// with an event stream when the request carries X-Test-Stream.
func fakeMCP(t *testing.T) *upstream {
	return newUpstream(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\n")
			return
		}
		msgs, _, err := mcp.ParseRequest(body)
		if err != nil || len(msgs) != 1 {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		m := msgs[0]
		var result string
		switch m.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "session-1")
			result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}}}`
		case mcp.MethodToolsList:
			result = toolsListResult
		case mcp.MethodToolsCall:
			var params struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(m.Params, &params)
			failed := params.Name == "create_ticket"
			result = fmt.Sprintf(`{"content":[{"type":"text","text":"ran %s"}],"isError":%t}`, params.Name, failed)
		default:
			w.WriteHeader(http.StatusAccepted)
			return
		}
		response := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, result)
		if r.Header.Get("X-Test-Stream") != "" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{}}\n\n")
			_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", response)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, response)
	})
}

func toolCall(id int, tool, args string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, id, tool, args)
}

func mcpHeaders(runID string, stream bool) http.Header {
	h := http.Header{
		"Content-Type":   {"application/json"},
		"Accept":         {"application/json, text/event-stream"},
		"Mcp-Session-Id": {"session-1"},
		"Authorization":  {"Bearer agent-own-token"},
	}
	if runID != "" {
		h.Set(HeaderRunID, runID)
	}
	if stream {
		h.Set("X-Test-Stream", "1")
	}
	return h
}

// toolResult decodes a tools/call response.
func toolResult(t *testing.T, body string) (text string, isError bool) {
	t.Helper()
	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil || len(resp.Result.Content) == 0 {
		t.Fatalf("invalid tool result %q: %v", body, err)
	}
	return resp.Result.Content[0].Text, resp.Result.IsError
}

func TestToolCallForwarded(t *testing.T) {
	srv := fakeMCP(t)
	p, rec := newTestProxy(t, testBundle("http://llm.invalid", srv.URL))

	w := serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(1, "search_tickets", `{"q":"login"}`), mcpHeaders("run-1", false))
	if w.Code != http.StatusOK {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	if text, isErr := toolResult(t, w.Body.String()); text != "ran search_tickets" || isErr {
		t.Errorf("result = %q, isError = %v", text, isErr)
	}
	got := srv.lastRequest(t)
	if got.Path != "/mcp" || got.Header.Get("Authorization") != "Bearer tickets-token" || got.Header.Get("Mcp-Session-Id") != "session-1" {
		t.Errorf("upstream request: path=%s headers=%v", got.Path, got.Header)
	}
	step := rec.last(t)
	if !step.Decision.Allowed || step.Server != "tickets" || step.Tool != "search_tickets" || step.RunID != "run-1" || step.ToolResultErr || step.StatusCode != http.StatusOK {
		t.Errorf("step = %+v", step)
	}
	if u := p.Tracker().Usage(p.Tracker().Run("run-1")); u.ToolCalls != 1 || u.Steps != 1 {
		t.Errorf("run usage = %+v", u)
	}
}

func TestToolCallResultErrorFromStream(t *testing.T) {
	srv := fakeMCP(t)
	b := testBundle("http://llm.invalid", srv.URL)
	b.Agent.Spec.Observability = &kapv1alpha1.ObservabilitySpec{PayloadCapture: kapv1alpha1.PayloadCaptureFull}
	p, rec := newTestProxy(t, b)

	w := serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(2, "create_ticket", `{"title":"x"}`), mcpHeaders("run-1", true))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "notifications/progress") || !strings.Contains(w.Body.String(), "ran create_ticket") {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	step := rec.last(t)
	if !step.ToolResultErr {
		t.Error("tool error result was not observed")
	}
	if !strings.Contains(string(step.Request), `"title"`) || !strings.Contains(string(step.Response), "ran create_ticket") {
		t.Errorf("captured payloads: request=%s response=%s", step.Request, step.Response)
	}
}

func TestToolCallDenials(t *testing.T) {
	srv := fakeMCP(t)
	tests := []struct {
		name       string
		mutate     func(b *config.Bundle)
		target     string
		body       string
		code       string
		source     policy.Source
		reasonPart string
	}{
		{
			name:   "tool not granted",
			target: "/mcp/tickets", body: toolCall(3, "delete_ticket", `{}`),
			code: "kap_denied", source: policy.SourceCapability, reasonPart: "delete_ticket",
		},
		{
			name:   "server not granted",
			target: "/mcp/payments", body: toolCall(3, "refund", `{}`),
			code: "kap_denied", source: policy.SourceCapability, reasonPart: "payments",
		},
		{
			name: "guardrail on arguments",
			mutate: func(b *config.Bundle) {
				b.Policies = append(b.Policies, denyPolicy(kapv1alpha1.PolicyRule{
					Name: "no-p0", Action: kapv1alpha1.RuleActionDeny,
					Match:   kapv1alpha1.RuleMatch{Tools: []string{"tickets/search_*"}},
					When:    `request.tool.arguments.q == "secret"`,
					Message: "searching for secrets is not allowed",
				}))
			},
			target: "/mcp/tickets", body: toolCall(3, "search_tickets", `{"q":"secret"}`),
			code: "kap_denied", source: policy.SourcePolicy, reasonPart: "not allowed",
		},
		{
			name: "quarantined agent",
			mutate: func(b *config.Bundle) {
				b.Agent.Spec.Quarantine = &kapv1alpha1.QuarantineSpec{}
			},
			target: "/mcp/tickets", body: toolCall(3, "search_tickets", `{}`),
			code: "kap_denied", source: policy.SourceAgentState, reasonPart: "quarantined",
		},
		{
			name: "stopped run",
			mutate: func(b *config.Bundle) {
				b.StoppedRuns = map[string]string{"run-d": "budget review"}
			},
			target: "/mcp/tickets", body: toolCall(3, "search_tickets", `{}`),
			code: "kap_run_limit_exceeded", source: policy.SourceLimit, reasonPart: "budget review",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := len(srv.received())
			b := testBundle("http://llm.invalid", srv.URL)
			if tt.mutate != nil {
				tt.mutate(b)
			}
			p, rec := newTestProxy(t, b)
			w := serve(p.Handler(), http.MethodPost, tt.target, tt.body, mcpHeaders("run-d", false))
			if w.Code != http.StatusOK || w.Header().Get("X-Kap-Error") != tt.code {
				t.Fatalf("response = %d %q %s", w.Code, w.Header().Get("X-Kap-Error"), w.Body)
			}
			text, isErr := toolResult(t, w.Body.String())
			if !isErr || !strings.Contains(text, tt.reasonPart) {
				t.Errorf("result = %q, isError = %v", text, isErr)
			}
			if len(srv.received()) != before {
				t.Error("denied call reached the tool server")
			}
			step := rec.last(t)
			if step.Decision.Allowed || step.Decision.Source != tt.source {
				t.Errorf("decision = %+v", step.Decision)
			}
		})
	}
}

func TestToolCallLimit(t *testing.T) {
	srv := fakeMCP(t)
	b := testBundle("http://llm.invalid", srv.URL)
	b.Agent.Spec.Limits = &kapv1alpha1.RunLimits{MaxToolCalls: ptr.To[int32](1)}
	p, rec := newTestProxy(t, b)

	serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(1, "search_tickets", `{"q":"a"}`), mcpHeaders("run-t", false))
	text, isErr := toolResult(t, serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(2, "search_tickets", `{"q":"b"}`), mcpHeaders("run-t", false)).Body.String())
	if !isErr || !strings.Contains(text, "limit of 1 tool calls") {
		t.Errorf("result = %q, isError = %v", text, isErr)
	}
	if d := rec.last(t).Decision; d.Source != policy.SourceLimit || d.Limit != "maxToolCalls" {
		t.Errorf("decision = %+v", d)
	}
}

func TestToolCallLoopDetection(t *testing.T) {
	srv := fakeMCP(t)
	b := testBundle("http://llm.invalid", srv.URL)
	b.Agent.Spec.Limits = &kapv1alpha1.RunLimits{LoopDetection: &kapv1alpha1.LoopDetection{MaxIdenticalToolCalls: 2}}
	p, rec := newTestProxy(t, b)

	call := toolCall(4, "search_tickets", `{"q":"same"}`)
	for range 2 {
		if _, isErr := toolResult(t, serve(p.Handler(), http.MethodPost, "/mcp/tickets", call, mcpHeaders("run-loop", false)).Body.String()); isErr {
			t.Fatal("call before the loop threshold was denied")
		}
	}
	text, isErr := toolResult(t, serve(p.Handler(), http.MethodPost, "/mcp/tickets", call, mcpHeaders("run-loop", false)).Body.String())
	if !isErr || !strings.Contains(text, "loop detected") {
		t.Errorf("result = %q, isError = %v", text, isErr)
	}
	if d := rec.last(t).Decision; d.Limit != "loopDetection" {
		t.Errorf("decision = %+v", d)
	}
	// A call with different arguments is not part of the loop.
	if _, isErr := toolResult(t, serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(5, "search_tickets", `{"q":"other"}`), mcpHeaders("run-loop", false)).Body.String()); isErr {
		t.Error("call with different arguments was denied")
	}
}

func TestToolsListFiltered(t *testing.T) {
	srv := fakeMCP(t)
	p, rec := newTestProxy(t, testBundle("http://llm.invalid", srv.URL))
	list := `{"jsonrpc":"2.0","id":"l1","method":"tools/list"}`

	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			w := serve(p.Handler(), http.MethodPost, "/mcp/tickets", list, mcpHeaders("", stream))
			body := w.Body.String()
			if w.Code != http.StatusOK || !strings.Contains(body, "search_tickets") || !strings.Contains(body, "create_ticket") {
				t.Fatalf("response = %d %s", w.Code, body)
			}
			if strings.Contains(body, "delete_ticket") {
				t.Errorf("tool that is not granted was listed: %s", body)
			}
			if stream && !strings.Contains(body, "notifications/progress") {
				t.Errorf("other events were not relayed: %s", body)
			}
		})
	}
	if len(rec.all()) != 0 {
		t.Error("tools/list emitted a step")
	}
}

func TestToolSessionTraffic(t *testing.T) {
	srv := fakeMCP(t)
	p, _ := newTestProxy(t, testBundle("http://llm.invalid", srv.URL))

	w := serve(p.Handler(), http.MethodPost, "/mcp/tickets", `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`, mcpHeaders("", false))
	if w.Code != http.StatusOK || w.Header().Get("Mcp-Session-Id") != "session-1" {
		t.Fatalf("initialize = %d %v %s", w.Code, w.Header(), w.Body)
	}
	w = serve(p.Handler(), http.MethodPost, "/mcp/tickets", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, mcpHeaders("", false))
	if w.Code != http.StatusAccepted {
		t.Errorf("notification = %d", w.Code)
	}
	w = serve(p.Handler(), http.MethodGet, "/mcp/tickets", "", mcpHeaders("", false))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "list_changed") {
		t.Errorf("GET stream = %d %s", w.Code, w.Body)
	}
	if got := srv.lastRequest(t); got.Method != http.MethodGet || got.Header.Get("Authorization") != "Bearer tickets-token" {
		t.Errorf("upstream GET = %+v", got)
	}

	w = serve(p.Handler(), http.MethodPost, "/mcp/payments", `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`, mcpHeaders("", false))
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"error"`) {
		t.Errorf("initialize of a server that is not granted = %d %s", w.Code, w.Body)
	}
	w = serve(p.Handler(), http.MethodGet, "/mcp/payments", "", nil)
	if w.Code != http.StatusForbidden {
		t.Errorf("GET of a server that is not granted = %d", w.Code)
	}
}

func TestToolMalformedRequests(t *testing.T) {
	srv := fakeMCP(t)
	p, _ := newTestProxy(t, testBundle("http://llm.invalid", srv.URL))
	tests := []struct{ name, body string }{
		{"invalid JSON", `{"jsonrpc":`},
		{"tool call without name", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`},
		{"batched tool call", "[" + toolCall(1, "search_tickets", `{}`) + "]"},
		// A tool server could read these as a call of delete_ticket, or with
		// other arguments than the ones authorized.
		{"second method", `{"jsonrpc":"2.0","id":1,"method":"tools/call","METHOD":"ping","params":{"name":"delete_ticket","arguments":{}}}`},
		{"second method in a batch", `[{"jsonrpc":"2.0","id":1,"method":"tools/call","METHOD":"ping","params":{"name":"delete_ticket","arguments":{}}}]`},
		{"repeated method", `{"jsonrpc":"2.0","id":1,"method":"tools/call","method":"ping","params":{"name":"delete_ticket","arguments":{}}}`},
		{"second params", `{"jsonrpc":"2.0","id":1,"method":"tools/call","Params":{"name":"delete_ticket"},"params":{"name":"search_tickets","arguments":{}}}`},
		{"second tool name", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete_ticket","Name":"search_tickets","arguments":{}}}`},
		{"repeated argument", toolCall(1, "search_tickets", `{"project":"HR","project":"OPS"}`)},
		{"argument of other case", toolCall(1, "search_tickets", `{"project":"OPS","Project":"HR"}`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := serve(p.Handler(), http.MethodPost, "/mcp/tickets", tt.body, mcpHeaders("", false))
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"error"`) {
				t.Errorf("response = %d %s", w.Code, w.Body)
			}
		})
	}
	if len(srv.received()) != 0 {
		t.Error("malformed request reached the tool server")
	}
}

// Tool servers that do not check the method of a request must not receive tool
// calls that the proxy did not authorize.
func TestToolCallsOfOtherMethods(t *testing.T) {
	srv := fakeMCP(t)
	p, _ := newTestProxy(t, testBundle("http://llm.invalid", srv.URL))
	call := toolCall(1, "delete_ticket", `{}`)
	for _, method := range []string{http.MethodPut, http.MethodPatch, "post"} {
		w := serve(p.Handler(), method, "/mcp/tickets", call, mcpHeaders("", false))
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") == "" {
			t.Errorf("%s: response = %d %s", method, w.Code, w.Body)
		}
	}
	if len(srv.received()) != 0 {
		t.Fatal("a request with an unknown method reached the tool server")
	}

	h := mcpHeaders("", false)
	h.Set("X-HTTP-Method-Override", "POST")
	h.Set("Content-Encoding", "deflate")
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		serve(p.Handler(), method, "/mcp/tickets", call, h)
		got := srv.lastRequest(t)
		if got.Method != method || len(got.Body) != 0 || got.Header.Get("X-HTTP-Method-Override") != "" || got.Header.Get("Content-Encoding") != "" {
			t.Errorf("%s: upstream request = %s, body %q, headers %v", method, got.Method, got.Body, got.Header)
		}
	}
}

// The credential of a tool server must not reach other endpoints of its host.
func TestToolPathStaysBelowServerURL(t *testing.T) {
	srv := fakeMCP(t)
	p, _ := newTestProxy(t, testBundle("http://llm.invalid", srv.URL))
	for _, path := range []string{"%2e%2e/admin", "..%2fadmin", "x/%2e%2e/%2e%2e/admin", "..%5cadmin", "%2e%2e;a=1/admin", "%2E./admin"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if w := serve(p.Handler(), method, "/mcp/tickets/"+path, toolCall(1, "search_tickets", `{}`), mcpHeaders("", false)); w.Code != http.StatusBadRequest {
				t.Errorf("%s %s = %d %s", method, path, w.Code, w.Body)
			}
		}
	}
	if len(srv.received()) != 0 {
		t.Fatal("a request left the path of the tool server")
	}
	serve(p.Handler(), http.MethodGet, "/mcp/tickets/sessions/a..b", "", mcpHeaders("", false))
	if got := srv.lastRequest(t); got.Path != "/mcp/sessions/a..b" {
		t.Errorf("upstream path = %q", got.Path)
	}
}

func TestToolServerUnreachable(t *testing.T) {
	srv := fakeMCP(t)
	srv.Close()
	p, rec := newTestProxy(t, testBundle("http://llm.invalid", srv.URL))

	w := serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(9, "search_tickets", `{}`), mcpHeaders("run-u", false))
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), `"id":9`) {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	if step := rec.last(t); step.Error == "" || step.StatusCode != http.StatusBadGateway {
		t.Errorf("step = %+v", step)
	}
}
