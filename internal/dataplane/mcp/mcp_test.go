package mcp

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func allowSearch(tool string) bool { return strings.HasPrefix(tool, "search") }

func TestParseRequestAndToolCalls(t *testing.T) {
	msgs, batch, err := ParseRequest([]byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"create_ticket","arguments":{"priority":"P1"}}}`))
	if err != nil || batch || len(msgs) != 1 || !msgs[0].IsRequest() {
		t.Fatalf("ParseRequest() = %+v, %v, %v", msgs, batch, err)
	}
	calls, err := ToolCalls(msgs)
	if err != nil || len(calls) != 1 {
		t.Fatalf("ToolCalls() = %+v, %v", calls, err)
	}
	if c := calls[0]; c.Name != "create_ticket" || c.Arguments["priority"] != "P1" || string(c.ID) != "7" {
		t.Errorf("call = %+v", c)
	}

	msgs, batch, err = ParseRequest([]byte(` [{"jsonrpc":"2.0","id":"a","method":"tools/list"},{"jsonrpc":"2.0","method":"notifications/initialized"}]`))
	if err != nil || !batch || len(msgs) != 2 {
		t.Fatalf("batch = %+v, %v, %v", msgs, batch, err)
	}
	if ids := ToolsListIDs(msgs); !ids[`"a"`] || len(ids) != 1 {
		t.Errorf("ToolsListIDs() = %v", ids)
	}
	if msgs[1].IsRequest() || msgs[1].IsResponse() {
		t.Error("notification classified as request or response")
	}

	if _, _, err := ParseRequest([]byte("{")); err == nil {
		t.Error("invalid JSON accepted")
	}
	bad, _, _ := ParseRequest([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`))
	if _, err := ToolCalls(bad); err == nil {
		t.Error("tools/call without name accepted")
	}
}

func TestDeniedResult(t *testing.T) {
	var resp struct {
		ID     int
		Result struct {
			IsError bool
			Content []struct{ Type, Text string }
		}
	}
	if err := json.Unmarshal(DeniedResult(json.RawMessage("3"), "denied by policy"), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.ID != 3 || !resp.Result.IsError || resp.Result.Content[0].Text != "denied by policy" {
		t.Errorf("denied result = %+v", resp)
	}
	var errResp struct {
		ID    any
		Error struct{ Code int }
	}
	if err := json.Unmarshal(ErrorResponse(nil, CodeInvalidRequest, "x"), &errResp); err != nil || errResp.ID != nil || errResp.Error.Code != CodeInvalidRequest {
		t.Errorf("error response = %+v, %v", errResp, err)
	}
}

const toolsListResult = `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"search_tickets","inputSchema":{"type":"object"}},{"name":"delete_ticket"}],"nextCursor":"c2"}}`

func toolNames(t *testing.T, msg []byte) []string {
	t.Helper()
	var m struct {
		Result struct {
			Tools      []struct{ Name string }
			NextCursor string
		}
	}
	if err := json.Unmarshal(msg, &m); err != nil {
		t.Fatalf("decoding %s: %v", msg, err)
	}
	if m.Result.NextCursor != "c2" {
		t.Errorf("nextCursor lost: %s", msg)
	}
	var names []string
	for _, tool := range m.Result.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestRewriteJSON(t *testing.T) {
	ids := map[string]bool{"1": true}
	out := RewriteJSON([]byte(toolsListResult), ids, allowSearch)
	if names := toolNames(t, out); len(names) != 1 || names[0] != "search_tickets" {
		t.Errorf("tools = %v", names)
	}
	// Responses to other requests are untouched.
	if out := RewriteJSON([]byte(toolsListResult), map[string]bool{"2": true}, allowSearch); !bytes.Equal(out, []byte(toolsListResult)) {
		t.Errorf("unrelated response rewritten: %s", out)
	}
	batch := RewriteJSON([]byte("["+toolsListResult+`,{"jsonrpc":"2.0","id":9,"result":{}}]`), ids, allowSearch)
	var msgs []json.RawMessage
	if err := json.Unmarshal(batch, &msgs); err != nil || len(msgs) != 2 {
		t.Fatalf("batch = %s, %v", batch, err)
	}
	if names := toolNames(t, msgs[0]); len(names) != 1 {
		t.Errorf("batch tools = %v", names)
	}
}

func TestSSERewriter(t *testing.T) {
	stream := "event: message\nid: 1\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{}}\n\n" +
		"event: message\r\ndata: " + toolsListResult + "\r\n\r\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":5,\"result\":{\"tools\":[{\"name\":\"delete_ticket\"}]}}\n\n"
	var out bytes.Buffer
	rw := NewSSERewriter(&out, map[string]bool{"1": true}, allowSearch)
	// Feed the stream in small chunks to exercise line reassembly.
	for i := 0; i < len(stream); i += 7 {
		end := min(i+7, len(stream))
		if _, err := rw.Write([]byte(stream[i:end])); err != nil {
			t.Fatal(err)
		}
	}
	if err := rw.Flush(); err != nil {
		t.Fatal(err)
	}
	events := strings.Split(strings.TrimSpace(strings.ReplaceAll(out.String(), "\r\n", "\n")), "\n\n")
	if len(events) != 3 {
		t.Fatalf("got %d events:\n%s", len(events), out.String())
	}
	if !strings.Contains(events[0], "notifications/progress") || !strings.Contains(events[0], "id: 1") {
		t.Errorf("notification event changed: %q", events[0])
	}
	if !strings.HasPrefix(events[1], "event: message") {
		t.Errorf("event field lost: %q", events[1])
	}
	_, data, found := strings.Cut(events[1], "data: ")
	if !found {
		t.Fatalf("no data in event %q", events[1])
	}
	if names := toolNames(t, []byte(data)); len(names) != 1 || names[0] != "search_tickets" {
		t.Errorf("filtered tools = %v", names)
	}
	if !strings.Contains(events[2], "delete_ticket") {
		t.Errorf("untracked response was filtered: %q", events[2])
	}
}

func TestSSERewriterFlushesUnterminatedEvent(t *testing.T) {
	var out bytes.Buffer
	rw := NewSSERewriter(&out, nil, allowSearch)
	if _, err := rw.Write([]byte("data: {\"x\":1}")); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Error("incomplete event written early")
	}
	if err := rw.Flush(); err != nil || out.String() != "data: {\"x\":1}" {
		t.Errorf("flushed %q, %v", out.String(), err)
	}
}

func TestResultObserverJSON(t *testing.T) {
	o := NewResultObserver(json.RawMessage(`7`), false)
	body := `{"jsonrpc":"2.0","id":7,"result":{"content":[{"type":"text","text":"boom"}],"isError":true}}`
	for _, chunk := range []string{body[:10], body[10:]} {
		if _, err := o.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	out := o.Outcome()
	if !out.Found || !out.Failed() {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestResultObserverBatch(t *testing.T) {
	o := NewResultObserver(json.RawMessage(`"b"`), false)
	_, _ = o.Write([]byte(`[{"jsonrpc":"2.0","id":"a","result":{}},{"jsonrpc":"2.0","id":"b","error":{"code":-32602,"message":"bad"}}]`))
	out := o.Outcome()
	if !out.Found || len(out.Error) == 0 || !out.Failed() {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestResultObserverStream(t *testing.T) {
	o := NewResultObserver(json.RawMessage(`3`), true)
	stream := "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{}}\n\n" +
		"id: e2\r\ndata: {\"jsonrpc\":\"2.0\",\"id\":3,\r\ndata: \"result\":{\"content\":[]}}\r\n\r\n"
	for i := 0; i < len(stream); i += 9 {
		end := min(i+9, len(stream))
		_, _ = o.Write([]byte(stream[i:end]))
	}
	out := o.Outcome()
	if !out.Found || out.Failed() || !strings.Contains(string(out.Result), "content") {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestResultObserverUnterminatedEvent(t *testing.T) {
	o := NewResultObserver(json.RawMessage(`1`), true)
	_, _ = o.Write([]byte(`data: {"jsonrpc":"2.0","id":1,"result":{"isError":false}}`))
	if out := o.Outcome(); !out.Found || out.Failed() {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestResultObserverMissingResponse(t *testing.T) {
	o := NewResultObserver(json.RawMessage(`1`), false)
	_, _ = o.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{}}`))
	if out := o.Outcome(); out.Found {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestToolCallRawArgumentsAndProgressToken(t *testing.T) {
	msgs, _, err := ParseRequest([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"refund",` +
		`"arguments":{"amount":12345678901234567890},"_meta":{"progressToken":"p-1"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	calls, err := ToolCalls(msgs)
	if err != nil || len(calls) != 1 {
		t.Fatalf("ToolCalls() = %+v, %v", calls, err)
	}
	if c := calls[0]; string(c.RawArguments) != `{"amount":12345678901234567890}` || string(c.ProgressToken) != `"p-1"` {
		t.Errorf("call = %+v", c)
	}
	msgs, _, _ = ParseRequest([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x","arguments":null}}`))
	if calls, _ := ToolCalls(msgs); calls[0].RawArguments != nil || calls[0].ProgressToken != nil {
		t.Errorf("call without arguments = %+v", calls[0])
	}
	var n map[string]any
	if err := json.Unmarshal(ProgressNotification(json.RawMessage(`7`), 2, "waiting"), &n); err != nil ||
		n["method"] != "notifications/progress" || n["params"].(map[string]any)["progressToken"] != 7.0 {
		t.Errorf("ProgressNotification() = %v, %v", n, err)
	}
}
