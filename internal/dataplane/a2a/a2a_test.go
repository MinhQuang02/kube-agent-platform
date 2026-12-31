package a2a

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

const message = `{"messageId":"m1","contextId":"c1","taskId":"t1","role":"user","parts":[{"kind":"text","text":"find papers"},{"kind":"data","data":{"max":5}},{"text":"about CRDTs"}]}`

func TestParse(t *testing.T) {
	rpc := func(method, params string) string {
		return `{"jsonrpc":"2.0","id":7,"method":"` + method + `","params":` + params + `}`
	}
	for _, tt := range []struct {
		name, method, path, body string
		want                     Request
	}{
		{"0.3 send", "POST", "", rpc("message/send", `{"message":`+message+`}`), Request{Kind: KindSend, RPC: true, Method: "message/send", TaskID: "t1", ContextID: "c1", Text: "find papers\nabout CRDTs"}},
		{"1.0 streaming send", "POST", "rpc/", rpc("SendStreamingMessage", `{"message":{"messageId":"m1","parts":[{"text":"hi"}]}}`), Request{Kind: KindSend, RPC: true, Method: "SendStreamingMessage", Stream: true, Text: "hi"}},
		{"unknown method", "POST", "", rpc("vendor/run", `{"input":"x"}`), Request{Kind: KindSend, RPC: true, Method: "vendor/run"}},
		{"known method of other case", "POST", "", rpc("Tasks/Get", `{"id":"t1"}`), Request{Kind: KindSend, RPC: true, Method: "Tasks/Get"}},
		{"0.3 task", "POST", "", rpc("tasks/get", `{"id":"t1"}`), Request{Kind: KindTask, RPC: true, Method: "tasks/get", TaskID: "t1"}},
		{"0.3 push configuration", "POST", "", rpc("tasks/pushNotificationConfig/set", `{"taskId":"t1","pushNotificationConfig":{"url":"https://x"}}`), Request{Kind: KindTask, RPC: true, Method: "tasks/pushNotificationConfig/set", TaskID: "t1"}},
		{"1.0 subscription", "POST", "", rpc("SubscribeToTask", `{"id":"t1"}`), Request{Kind: KindTask, RPC: true, Method: "SubscribeToTask", Stream: true, TaskID: "t1"}},
		{"extended card", "POST", "", rpc("GetExtendedAgentCard", `{}`), Request{Kind: KindCard, RPC: true, Method: "GetExtendedAgentCard"}},
		{"HTTP send", "POST", "message:send", `{"message":` + message + `}`, Request{Kind: KindSend, Method: "message:send", TaskID: "t1", ContextID: "c1", Text: "find papers\nabout CRDTs"}},
		{"HTTP streaming send with a version", "POST", "v1/message:stream", `{"message":{"parts":[]}}`, Request{Kind: KindSend, Method: "message:stream", Stream: true}},
		{"HTTP task", "GET", "v1/tasks/t1", "", Request{Kind: KindTask, Method: "tasks", TaskID: "t1"}},
		{"HTTP tasks", "GET", "tasks", "", Request{Kind: KindTask, Method: "tasks"}},
		{"HTTP cancellation", "POST", "tenant/tasks/t1:cancel", `{}`, Request{Kind: KindTask, Method: "tasks:cancel", TaskID: "t1"}},
		{"HTTP subscription", "GET", "v1/tasks/t1:subscribe", "", Request{Kind: KindTask, Method: "tasks", TaskID: "t1", Stream: true}},
		{"HTTP push configurations", "POST", "tasks/t1/pushNotificationConfigs", `{}`, Request{Kind: KindTask, Method: "tasks/pushNotificationConfigs", TaskID: "t1"}},
		{"HTTP push configuration removal", "DELETE", "tasks/t1/pushNotificationConfigs/p1", "", Request{Kind: KindTask, Method: "tasks/pushNotificationConfigs/p1", TaskID: "t1"}},
		{"card", "GET", ".well-known/agent-card.json", "", Request{Kind: KindCard, Method: "card"}},
		{"legacy card", "GET", ".well-known/agent.json", "", Request{Kind: KindCard, Method: "card"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse(tt.method, tt.path, []byte(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			if tt.want.RPC && string(got.ID) != "7" {
				t.Errorf("ID = %s", got.ID)
			}
			if (got.Message != nil) != strings.Contains(tt.body, `"message":`) {
				t.Errorf("message = %v", got.Message)
			}
			got.ID, got.Message, got.params = nil, nil, nil
			if !reflect.DeepEqual(*got, tt.want) {
				t.Errorf("Parse() = %+v, want %+v", *got, tt.want)
			}
		})
	}
}

func TestParseRejects(t *testing.T) {
	for name, tt := range map[string]struct{ method, path, body string }{
		"another path":              {"GET", "admin", ""},
		"a card below another path": {"GET", ".well-known/agent.json/x", ""},
		"removal of a task":         {"DELETE", "tasks/t1", ""},
		"another method":            {"PUT", "", `{"jsonrpc":"2.0","method":"message/send"}`},
	} {
		if _, err := Parse(tt.method, tt.path, []byte(tt.body)); !errors.Is(err, ErrNotA2A) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
	for name, body := range map[string]string{
		"batch":                  `[{"jsonrpc":"2.0","id":1,"method":"message/send"}]`,
		"no method":              `{"message":{}}`,
		"second method":          `{"jsonrpc":"2.0","method":"message/send","Method":"tasks/get"}`,
		"second message":         `{"jsonrpc":"2.0","method":"message/send","params":{"message":{},"Message":{}}}`,
		"message of other shape": `{"jsonrpc":"2.0","method":"message/send","params":{"message":"x"}}`,
		"second parts":           `{"jsonrpc":"2.0","method":"message/send","params":{"message":{"parts":[],"Parts":[{"text":"x"}]}}}`,
		"second text":            `{"jsonrpc":"2.0","method":"message/send","params":{"message":{"parts":[{"text":"a","TEXT":"b"}]}}}`,
	} {
		if r, err := Parse("POST", "", []byte(body)); err == nil {
			t.Errorf("%s: Parse() = %+v", name, r)
		}
	}
	for _, path := range []string{"message:send", "tasks/t1:cancel", "tasks/t1/pushNotificationConfigs"} {
		for _, body := range []string{
			`{"jsonrpc":"2.0","id":1,"method":"message/send","params":{"message":{}}}`, `{"Method":"message/send"}`, `[]`,
		} {
			if r, err := Parse("POST", path, []byte(body)); err == nil {
				t.Errorf("%s with %s: Parse() = %+v", path, body, r)
			}
		}
	}
}

func TestContent(t *testing.T) {
	content := func(body string) map[string]any {
		r, err := Parse("POST", "", []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		return r.Content()
	}
	first := content(`{"method":"message/send","params":{"message":{"messageId":"1","parts":[{"text":"hi"}]}}}`)
	if again := content(`{"method":"SendMessage","params":{"message":{"messageId":"2","parts":[{"text":"hi"}]}}}`); !reflect.DeepEqual(first, again) {
		t.Errorf("a repeated message differs: %v, %v", first, again)
	}
	if other := content(`{"method":"message/send","params":{"message":{"parts":[{"text":"ho"}]}}}`); reflect.DeepEqual(first, other) {
		t.Error("another message is the same")
	}
	if a, b := content(`{"method":"vendor/run","params":{"n":1}}`), content(`{"method":"vendor/run","params":{"n":2}}`); reflect.DeepEqual(a, b) {
		t.Error("requests of an unknown method with other parameters are the same")
	}
}

func rewriter(t *testing.T, base string) *CardRewriter {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	return &CardRewriter{Base: u, Proxy: "http://127.0.0.1:15000/a2a/researcher"}
}

func TestRewriteCard(t *testing.T) {
	const proxy = "http://127.0.0.1:15000/a2a/researcher"
	for _, tt := range []struct{ name, base, card, want string }{
		{
			"0.3", "http://researcher.team-b.svc:8080",
			`{"name":"R","url":"http://localhost:9999/","version":"1","skills":[{"id":"s"}],"signatures":[{}]}`,
			`{"name":"R","url":"` + proxy + `/","version":"1","skills":[{"id":"s"}]}`,
		},
		{
			"0.3 with interfaces", "http://researcher:8080",
			`{"url":"https://agents.example.com/rpc","preferredTransport":"JSONRPC","additionalInterfaces":[{"url":"https://agents.example.com/rest","transport":"HTTP+JSON"},{"url":"grpc://x:50051","transport":"GRPC"}]}`,
			`{"url":"` + proxy + `/rpc","preferredTransport":"JSONRPC","additionalInterfaces":[{"url":"` + proxy + `/rest","transport":"HTTP+JSON"}]}`,
		},
		{
			"0.3 that prefers gRPC", "http://researcher:8080",
			`{"url":"grpc://x:50051","preferredTransport":"GRPC","additionalInterfaces":[{"url":"http://x/rpc","transport":"JSONRPC"}]}`,
			`{"url":"` + proxy + `/rpc","preferredTransport":"JSONRPC","additionalInterfaces":[{"url":"` + proxy + `/rpc","transport":"JSONRPC"}]}`,
		},
		{
			"1.0", "http://gateway/agents/researcher/",
			`{"supportedInterfaces":[{"url":"grpc://x","protocolBinding":"GRPC"},{"url":"http://gateway/agents/researcher/a2a/v1","protocolBinding":"JSONRPC","protocolVersion":"1.0"},{"url":"https://public.example.com/","protocolBinding":"HTTP+JSON"},{"url":"http://gateway/agents/researcher2","protocolBinding":"HTTP+JSON"}]}`,
			`{"supportedInterfaces":[{"url":"` + proxy + `/a2a/v1","protocolBinding":"JSONRPC","protocolVersion":"1.0"},{"url":"` + proxy + `","protocolBinding":"HTTP+JSON"},{"url":"` + proxy + `","protocolBinding":"HTTP+JSON"}]}`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := rewriter(t, tt.base).Rewrite([]byte(tt.card))
			if err != nil {
				t.Fatal(err)
			}
			if !sameJSON(t, got, tt.want) {
				t.Errorf("Rewrite() = %s\nwant %s", got, tt.want)
			}
		})
	}
	for name, card := range map[string]string{
		"not JSON": "<html>", "null": "null", "gRPC only": `{"url":"grpc://x","preferredTransport":"GRPC"}`, "interfaces of other shape": `{"supportedInterfaces":{}}`,
	} {
		if got, err := rewriter(t, "http://r").Rewrite([]byte(card)); err == nil {
			t.Errorf("%s: Rewrite() = %s", name, got)
		}
	}

	got, err := rewriter(t, "http://r").RewriteResult([]byte(`{"jsonrpc":"2.0","id":1,"result":{"url":"http://r/x"}}`))
	if err != nil || !sameJSON(t, got, `{"jsonrpc":"2.0","id":1,"result":{"url":"`+proxy+`/x"}}`) {
		t.Errorf("RewriteResult() = %s, %v", got, err)
	}
	failed := `{"jsonrpc":"2.0","id":1,"error":{"code":-32007}}`
	if got, err := rewriter(t, "http://r").RewriteResult([]byte(failed)); err != nil || string(got) != failed {
		t.Errorf("RewriteResult() of an error = %s, %v", got, err)
	}
}

func sameJSON(t *testing.T, got []byte, want string) bool {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatalf("%s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(a, b)
}

func TestObserver(t *testing.T) {
	event := func(results ...string) string {
		var b strings.Builder
		for _, r := range results {
			b.WriteString("event: message\r\ndata: " + r + "\r\n\r\n")
		}
		return b.String()
	}
	for _, tt := range []struct {
		name   string
		stream bool
		body   string
		want   Outcome
	}{
		{"0.3 task", false, `{"jsonrpc":"2.0","id":1,"result":{"kind":"task","id":"t1","contextId":"c1","status":{"state":"working"}}}`, Outcome{Found: true, TaskID: "t1", ContextID: "c1", State: "working"}},
		{"0.3 message", false, `{"jsonrpc":"2.0","id":1,"result":{"kind":"message","messageId":"m","contextId":"c1","parts":[]}}`, Outcome{Found: true, Message: true, ContextID: "c1"}},
		{"1.0 task", false, `{"jsonrpc":"2.0","id":1,"result":{"task":{"id":"t1","contextId":"c1","status":{"state":"TASK_STATE_INPUT_REQUIRED"}}}}`, Outcome{Found: true, TaskID: "t1", ContextID: "c1", State: StateInputRequired}},
		{"1.0 message over HTTP", false, `{"message":{"messageId":"m"}}`, Outcome{Found: true, Message: true}},
		{"task over HTTP", false, `{"id":"t1","status":{"state":"TASK_STATE_COMPLETED"}}`, Outcome{Found: true, TaskID: "t1", State: StateCompleted}},
		{"error", false, `{"jsonrpc":"2.0","id":1,"error":{"code":-32001}}`, Outcome{Found: true, Error: json.RawMessage(`{"code":-32001}`)}},
		{"task list", false, `{"tasks":[{"id":"t1"}]}`, Outcome{}},
		{"unexpected types", false, `{"id":"t1","contextId":5,"status":{"state":"failed"}}`, Outcome{Found: true, TaskID: "t1", State: StateFailed}},
		{"other content", false, `<html>`, Outcome{}},
		{"0.3 stream", true, event(
			`{"jsonrpc":"2.0","id":1,"result":{"kind":"task","id":"t1","contextId":"c1","status":{"state":"submitted"}}}`,
			`{"jsonrpc":"2.0","id":1,"result":{"kind":"artifact-update","taskId":"t1","contextId":"c1","artifact":{}}}`,
			`{"jsonrpc":"2.0","id":1,"result":{"kind":"status-update","taskId":"t1","contextId":"c1","status":{"state":"completed"},"final":true}}`,
		), Outcome{Found: true, TaskID: "t1", ContextID: "c1", State: StateCompleted}},
		{"1.0 stream without a final newline", true,
			"data: " + `{"task":{"id":"t1","status":{"state":"TASK_STATE_WORKING"}}}` + "\n\ndata: " + `{"statusUpdate":{"taskId":"t1","status":{"state":"TASK_STATE_CANCELED"}}}`,
			Outcome{Found: true, TaskID: "t1", State: StateCanceled}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o := NewObserver(tt.stream)
			for _, b := range []byte(tt.body) {
				_, _ = o.Write([]byte{b})
			}
			got := o.Outcome()
			if got.Found && len(got.Error) == 0 && len(got.Result) == 0 {
				t.Error("no result")
			}
			got.Result = nil
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Outcome() = %+v, want %+v", got, tt.want)
			}
		})
	}
	o := NewObserver(false)
	chunk := make([]byte, 1<<20)
	for range 20 {
		_, _ = o.Write(chunk)
	}
	if o.buf != nil || o.Outcome().Found {
		t.Error("an oversized response is still buffered")
	}
}

func TestWriteError(t *testing.T) {
	write := func(r *Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		WriteError(w, r, http.StatusForbidden, CodeDenied, "kap_denied", "not granted")
		return w
	}
	w := write(&Request{RPC: true, ID: json.RawMessage(`"a"`)})
	want := `{"jsonrpc":"2.0","id":"a","error":{"code":-32050,"message":"not granted","data":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"KAP_DENIED","domain":"kap.dev"}]}}`
	if w.Code != http.StatusOK || !sameJSON(t, w.Body.Bytes(), want) {
		t.Errorf("JSON-RPC: %d %s", w.Code, w.Body)
	}
	w = write(&Request{RPC: true, Stream: true})
	data, ok := strings.CutPrefix(w.Body.String(), "data: ")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/event-stream" || !ok || !strings.HasSuffix(data, "\n\n") || !strings.Contains(data, `"id":null`) {
		t.Errorf("JSON-RPC stream: %d %s", w.Code, w.Body)
	}
	for _, r := range []*Request{nil, {Stream: true}} {
		w = write(r)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"status":"PERMISSION_DENIED"`) || !strings.Contains(w.Body.String(), "not granted") {
			t.Errorf("HTTP: %d %s", w.Code, w.Body)
		}
	}
}

func TestStatusNames(t *testing.T) {
	for status, want := range map[int]string{
		http.StatusBadRequest: "INVALID_ARGUMENT", http.StatusUnauthorized: "UNAUTHENTICATED", http.StatusForbidden: "PERMISSION_DENIED",
		http.StatusNotFound: "NOT_FOUND", http.StatusServiceUnavailable: "UNAVAILABLE", http.StatusInternalServerError: "INTERNAL",
	} {
		if got := statusName(status); got != want {
			t.Errorf("status %d = %s, want %s", status, got, want)
		}
	}
}
