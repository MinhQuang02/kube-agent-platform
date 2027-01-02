// Package a2a implements the parts of the data plane that understand the
// Agent2Agent (A2A) protocol: classifying the requests of clients, rewriting
// agent cards, observing the state of tasks in responses and formatting
// errors.
//
// It covers the JSON-RPC and HTTP+JSON bindings of protocol versions 0.2 to
// 1.0, whose methods and task states have different names.
package a2a

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/strictjson"
)

// Kind is what a request does.
type Kind int

// Request kinds.
const (
	// KindSend sends a message, which starts or continues work of the agent.
	// Methods that this package does not know are of this kind too, so that
	// they are governed like messages.
	KindSend Kind = iota
	// KindTask reads or manages tasks that exist.
	KindTask
	// KindCard reads the agent card.
	KindCard
)

// Request is a request of an A2A client.
type Request struct {
	Kind Kind
	// RPC reports whether the request uses the JSON-RPC binding, and ID is the
	// request's JSON-RPC ID.
	RPC bool
	ID  json.RawMessage
	// Method is the JSON-RPC method, or the operation in the path of the
	// HTTP+JSON binding.
	Method string
	// Stream reports whether the client expects an event stream.
	Stream bool

	// Message is the sent message as decoded JSON, and Text the text of its
	// parts, separated by newlines. They are empty for methods that this
	// package does not know and whose parameters hold no message.
	Message map[string]any
	Text    string
	// TaskID is the task that the request refers to, and ContextID the context
	// of the sent message.
	TaskID    string
	ContextID string

	params []byte
}

// Content returns what identifies a message when the agent repeats it, since
// the IDs of messages differ between repetitions.
func (r *Request) Content() map[string]any {
	if r.Message == nil {
		return map[string]any{"method": r.Method, "params": string(r.params)}
	}
	return map[string]any{"parts": r.Message["parts"]}
}

type method struct {
	kind   Kind
	stream bool
}

// methods are the JSON-RPC methods, by their names in versions 0.x and 1.0.
var methods = map[string]method{
	"message/send":         {KindSend, false},
	"message/stream":       {KindSend, true},
	"SendMessage":          {KindSend, false},
	"SendStreamingMessage": {KindSend, true},
	"tasks/sendSubscribe":  {KindSend, true},

	"tasks/get":         {KindTask, false},
	"tasks/list":        {KindTask, false},
	"tasks/cancel":      {KindTask, false},
	"tasks/resubscribe": {KindTask, true},
	"GetTask":           {KindTask, false},
	"ListTasks":         {KindTask, false},
	"CancelTask":        {KindTask, false},
	"SubscribeToTask":   {KindTask, true},

	"tasks/pushNotificationConfig/set":    {KindTask, false},
	"tasks/pushNotificationConfig/get":    {KindTask, false},
	"tasks/pushNotificationConfig/list":   {KindTask, false},
	"tasks/pushNotificationConfig/delete": {KindTask, false},
	"CreateTaskPushNotificationConfig":    {KindTask, false},
	"GetTaskPushNotificationConfig":       {KindTask, false},
	"ListTaskPushNotificationConfigs":     {KindTask, false},
	"DeleteTaskPushNotificationConfig":    {KindTask, false},

	"agent/getAuthenticatedExtendedCard": {KindCard, false},
	"agent/authenticatedExtendedCard":    {KindCard, false},
	"GetExtendedAgentCard":               {KindCard, false},
}

// Paths of the HTTP+JSON binding. They may follow a prefix, such as the version
// or a tenant.
var (
	cardPath = regexp.MustCompile(`(^|/)(\.well-known/agent(-card)?\.json|extendedAgentCard|v1/card)$`)
	sendPath = regexp.MustCompile(`(^|/)(message:(send|stream))$`)
	taskPath = regexp.MustCompile(`(^|/)tasks(/([^/:]+)(/pushNotificationConfigs(/[^/]+)?|:cancel|:subscribe)?)?$`)
)

// ErrNotA2A is returned for requests that are not part of the protocol.
var ErrNotA2A = errors.New("the request is not part of the A2A protocol")

// Parse classifies a request by its HTTP method, the path below the agent's
// base URL and the body. Bodies that the agent could read differently are
// rejected.
func Parse(httpMethod, path string, body []byte) (*Request, error) {
	path = strings.TrimSuffix(path, "/")
	switch httpMethod {
	case http.MethodGet:
		if cardPath.MatchString(path) {
			return &Request{Kind: KindCard, Method: "card"}, nil
		}
		if m := taskPath.FindStringSubmatch(path); m != nil {
			return &Request{Kind: KindTask, Method: "tasks", TaskID: m[3], Stream: m[4] == ":subscribe"}, nil
		}
	case http.MethodDelete:
		if m := taskPath.FindStringSubmatch(path); len(m) > 0 && m[5] != "" {
			return &Request{Kind: KindTask, Method: "tasks" + m[4], TaskID: m[3]}, nil
		}
	case http.MethodPost:
		if m := sendPath.FindStringSubmatch(path); m != nil {
			if err := rejectRPC(body); err != nil {
				return nil, err
			}
			return parseSend(&Request{Kind: KindSend, Method: m[2], Stream: m[3] == "stream"}, body)
		}
		if m := taskPath.FindStringSubmatch(path); len(m) > 0 && m[4] != "" && m[5] == "" {
			if err := rejectRPC(body); err != nil {
				return nil, err
			}
			return &Request{Kind: KindTask, Method: "tasks" + m[4], TaskID: m[3], Stream: m[4] == ":subscribe"}, nil
		}
		return parseRPC(body)
	}
	return nil, ErrNotA2A
}

// rejectRPC rejects JSON-RPC requests sent to a path of the HTTP+JSON binding:
// an agent that serves JSON-RPC at every path would execute their method
// instead of the operation in the path.
func rejectRPC(body []byte) error {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	var m map[string]any
	if err := strictjson.Unmarshal(body, &m); err != nil {
		return fmt.Errorf("invalid request: %w", err)
	}
	for name := range m {
		if strings.EqualFold(name, "jsonrpc") || strings.EqualFold(name, "method") {
			return errors.New("invalid request: JSON-RPC requests cannot be sent to a path of the HTTP+JSON binding")
		}
	}
	return nil
}

// parseRPC parses a JSON-RPC request. A2A has no batches.
func parseRPC(body []byte) (*Request, error) {
	var m struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := strictjson.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("invalid JSON-RPC request: %w", err)
	}
	if m.Method == "" {
		return nil, errors.New("invalid JSON-RPC request: a method is required")
	}
	r := &Request{RPC: true, ID: m.ID, Method: m.Method}
	if known, ok := methods[m.Method]; ok {
		r.Kind, r.Stream = known.kind, known.stream
	}
	if r.Kind == KindSend {
		return parseSend(r, m.Params)
	}
	if len(m.Params) > 0 {
		var p struct {
			ID     string `json:"id"`
			TaskID string `json:"taskId"`
		}
		// Parameters of other shapes refer to no task.
		if strictjson.Unmarshal(m.Params, &p) == nil {
			r.TaskID = p.TaskID
			if r.TaskID == "" {
				r.TaskID = p.ID
			}
		}
	}
	return r, nil
}

// parseSend reads the message from the parameters of a request that sends it.
func parseSend(r *Request, params []byte) (*Request, error) {
	r.params = params
	if len(params) == 0 {
		return r, nil
	}
	var p struct {
		Message map[string]any `json:"message"`
	}
	if err := strictjson.Unmarshal(params, &p); err != nil {
		return r, fmt.Errorf("invalid %s parameters: %w", r.Method, err)
	}
	// Guardrails read the fields of the message by name, and the agent may
	// ignore case.
	if err := strictjson.CheckNames(p.Message); err != nil {
		return r, fmt.Errorf("invalid message: %w", err)
	}
	r.Message = p.Message
	r.TaskID, _ = p.Message["taskId"].(string)
	r.ContextID, _ = p.Message["contextId"].(string)
	parts, _ := p.Message["parts"].([]any)
	for _, part := range parts {
		if fields, ok := part.(map[string]any); ok {
			if err := strictjson.CheckNames(fields); err != nil {
				return r, fmt.Errorf("invalid message part: %w", err)
			}
		}
	}
	r.Text = MessageText(p.Message)
	return r, nil
}

// MessageText returns the text of the parts of a message, separated by newlines.
func MessageText(message map[string]any) string {
	parts, _ := message["parts"].([]any)
	var text []string
	for _, part := range parts {
		fields, _ := part.(map[string]any)
		if t, ok := fields["text"].(string); ok {
			text = append(text, t)
		}
	}
	return strings.Join(text, "\n")
}

// CodeDenied is the JSON-RPC error code of requests that the platform denied.
// It is in the range that JSON-RPC reserves for servers and is not used by A2A.
const CodeDenied = -32050

// JSON-RPC error codes.
const (
	CodeInvalidRequest = -32600
	CodeInternalError  = -32603
)

// errorDetails describes an error in the form of google.rpc.ErrorInfo, which
// A2A 1.0 uses in both bindings.
func errorDetails(reason string) []map[string]any {
	return []map[string]any{{
		"@type":  "type.googleapis.com/google.rpc.ErrorInfo",
		"reason": strings.ToUpper(reason),
		"domain": "kap.dev",
	}}
}

// WriteError answers a request with an error, in the form that the client
// expects for its binding. JSON-RPC errors are sent with status 200, and as an
// event to clients that expect a stream, since A2A clients discard the message
// of other responses. status applies to the HTTP+JSON binding, and reason is a
// machine-readable identifier.
func WriteError(w http.ResponseWriter, r *Request, status, code int, reason, message string) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	if r == nil || !r.RPC {
		h.Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
			"code": status, "status": statusName(status), "message": message, "details": errorDetails(reason),
		}})
		return
	}
	id := r.ID
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{
		"code": code, "message": message, "data": errorDetails(reason),
	}})
	if r.Stream {
		h.Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", body)
		return
	}
	h.Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// statusName returns the google.rpc.Code name of an HTTP status.
func statusName(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusMethodNotAllowed:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	}
	return "INTERNAL"
}
