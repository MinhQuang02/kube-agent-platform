// Package mcp implements the parts of the tool proxy that understand the Model
// Context Protocol over Streamable HTTP: extracting tool calls from JSON-RPC
// requests, producing denial results and filtering tool lists in responses.
package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/strictjson"
)

// Methods governed by the proxy.
const (
	MethodToolsCall = "tools/call"
	MethodToolsList = "tools/list"
)

// Message is a JSON-RPC 2.0 message. Requests have a method and an id,
// notifications have a method and no id, responses have an id and a result or
// an error.
type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

// IsRequest reports whether the message is a request.
func (m *Message) IsRequest() bool { return m.Method != "" && len(m.ID) > 0 }

// IsResponse reports whether the message is a response.
func (m *Message) IsResponse() bool { return m.Method == "" && len(m.ID) > 0 }

// ErrBatchNotSupported is returned for JSON-RPC batches that contain tool calls.
var ErrBatchNotSupported = errors.New("batched tool calls are not supported by the platform")

// ParseRequest parses the body of a client POST. It returns the messages and
// whether the body was a JSON-RPC batch. Documents that the tool server could
// read differently are rejected.
func ParseRequest(body []byte) ([]Message, bool, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var msgs []Message
		if err := strictjson.Unmarshal(trimmed, &msgs); err != nil {
			return nil, true, fmt.Errorf("invalid JSON-RPC batch: %w", err)
		}
		return msgs, true, nil
	}
	var m Message
	if err := strictjson.Unmarshal(trimmed, &m); err != nil {
		return nil, false, fmt.Errorf("invalid JSON-RPC message: %w", err)
	}
	return []Message{m}, false, nil
}

// ToolCall is a tools/call request.
type ToolCall struct {
	ID        json.RawMessage
	Name      string
	Arguments map[string]any
	// RawArguments is the arguments object as sent, which keeps the exact
	// form of numbers.
	RawArguments json.RawMessage
	// ProgressToken is the token with which the client accepts progress
	// notifications for the call, if any.
	ProgressToken json.RawMessage
}

// ToolCalls returns the tools/call requests among the messages.
func ToolCalls(msgs []Message) ([]ToolCall, error) {
	var calls []ToolCall
	for i := range msgs {
		m := &msgs[i]
		if m.Method != MethodToolsCall {
			continue
		}
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
			Meta      struct {
				ProgressToken json.RawMessage `json:"progressToken"`
			} `json:"_meta"`
		}
		if err := strictjson.Unmarshal(m.Params, &p); err != nil {
			return nil, fmt.Errorf("invalid tools/call params: %w", err)
		}
		if p.Name == "" {
			return nil, errors.New("invalid tools/call params: a tool name is required")
		}
		// Guardrails read arguments by name, and tool servers may ignore case.
		if err := strictjson.CheckNames(p.Arguments); err != nil {
			return nil, fmt.Errorf("invalid tools/call arguments: %w", err)
		}
		var raw struct {
			Arguments json.RawMessage `json:"arguments"`
		}
		_ = json.Unmarshal(m.Params, &raw)
		if bytes.Equal(bytes.TrimSpace(raw.Arguments), []byte("null")) {
			raw.Arguments = nil
		}
		calls = append(calls, ToolCall{ID: m.ID, Name: p.Name, Arguments: p.Arguments, RawArguments: raw.Arguments,
			ProgressToken: p.Meta.ProgressToken})
	}
	return calls, nil
}

// ToolsListIDs returns the ids of tools/list requests among the messages,
// keyed by their JSON encoding.
func ToolsListIDs(msgs []Message) map[string]bool {
	ids := map[string]bool{}
	for i := range msgs {
		if msgs[i].Method == MethodToolsList && len(msgs[i].ID) > 0 {
			ids[string(bytes.TrimSpace(msgs[i].ID))] = true
		}
	}
	return ids
}

// DeniedResult returns a tools/call response that reports the denial as a tool
// execution error. Returning a result rather than a protocol error lets the
// agent's model read the reason and adapt instead of retrying.
func DeniedResult(id json.RawMessage, reason string) []byte {
	resp := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result": map[string]any{
			"content": []map[string]string{{"type": "text", "text": reason}},
			"isError": true,
		},
	}
	b, _ := json.Marshal(resp)
	return b
}

// ProgressNotification returns a notifications/progress message for the
// request that carries the progress token.
func ProgressNotification(token json.RawMessage, progress int, message string) []byte {
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/progress",
		"params":  map[string]any{"progressToken": token, "progress": progress, "message": message},
	})
	return b
}

// ErrorResponse returns a JSON-RPC error response.
func ErrorResponse(id json.RawMessage, code int, message string) []byte {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   map[string]any{"code": code, "message": message},
	})
	return b
}

// JSON-RPC error codes.
const (
	CodeInvalidRequest = -32600
	CodeParseError     = -32700
	CodeInternalError  = -32603
)

// FilterToolsResult removes tools that are not allowed from a tools/list
// result. Unknown fields of the result and of each tool are preserved.
func FilterToolsResult(result json.RawMessage, allowed func(tool string) bool) (json.RawMessage, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(result, &doc); err != nil {
		return nil, err
	}
	raw, ok := doc["tools"]
	if !ok {
		return result, nil
	}
	var tools []json.RawMessage
	if err := json.Unmarshal(raw, &tools); err != nil {
		return nil, err
	}
	kept := make([]json.RawMessage, 0, len(tools))
	for _, t := range tools {
		var named struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(t, &named) == nil && allowed(named.Name) {
			kept = append(kept, t)
		}
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		return nil, err
	}
	doc["tools"] = encoded
	return json.Marshal(doc)
}

// rewriteMessage filters the result of a single JSON-RPC message if it is a
// response to one of the tracked tools/list requests. It returns the input
// unchanged otherwise.
func rewriteMessage(data []byte, ids map[string]bool, allowed func(string) bool) []byte {
	var m Message
	if json.Unmarshal(data, &m) != nil || !m.IsResponse() || len(m.Result) == 0 || !ids[string(bytes.TrimSpace(m.ID))] {
		return data
	}
	filtered, err := FilterToolsResult(m.Result, allowed)
	if err != nil {
		return data
	}
	m.Result = filtered
	out, err := json.Marshal(m)
	if err != nil {
		return data
	}
	return out
}

// RewriteJSON filters tools/list results in a JSON response body, which holds
// a single message or a batch.
func RewriteJSON(body []byte, ids map[string]bool, allowed func(string) bool) []byte {
	if len(ids) == 0 {
		return body
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var msgs []json.RawMessage
		if json.Unmarshal(trimmed, &msgs) != nil {
			return body
		}
		for i := range msgs {
			msgs[i] = rewriteMessage(msgs[i], ids, allowed)
		}
		out, err := json.Marshal(msgs)
		if err != nil {
			return body
		}
		return out
	}
	return rewriteMessage(trimmed, ids, allowed)
}
