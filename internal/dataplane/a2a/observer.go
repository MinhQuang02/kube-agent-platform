package a2a

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
)

// maxObserved bounds the memory used to observe a response.
const maxObserved = 16 << 20

// States of a task, as named by protocol version 0.3.
const (
	StateInputRequired = "input-required"
	StateAuthRequired  = "auth-required"
	StateCompleted     = "completed"
	StateFailed        = "failed"
	StateCanceled      = "canceled"
	StateRejected      = "rejected"
)

// Final reports whether a task in the state is done.
func Final(state string) bool {
	switch state {
	case StateCompleted, StateFailed, StateCanceled, StateRejected:
		return true
	}
	return false
}

// Interrupted reports whether a task in the state waits for the client.
func Interrupted(state string) bool {
	return state == StateInputRequired || state == StateAuthRequired
}

// normalizeState maps the state names of version 1.0 to those of 0.3.
func normalizeState(s string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(s, "TASK_STATE_")), "_", "-")
}

// Outcome is what a response reports about the work of the agent.
type Outcome struct {
	// Found reports whether the response was understood.
	Found bool
	// Message reports whether the agent answered with a message instead of a
	// task.
	Message bool
	// TaskID, ContextID and State describe the task, if the agent works on one.
	TaskID    string
	ContextID string
	State     string
	// Error is the error of a JSON-RPC error response.
	Error json.RawMessage
	// Result is the last task, message or event of the response.
	Result json.RawMessage
}

// Observer extracts the outcome from the body of a response, which holds JSON
// or a server-sent event stream. It is written to as the body is relayed and
// never alters it.
type Observer struct {
	stream   bool
	buf      []byte
	data     [][]byte
	size     int
	overflow bool
	outcome  Outcome
}

// NewObserver returns an observer of a response body.
func NewObserver(stream bool) *Observer { return &Observer{stream: stream} }

// Write consumes body bytes.
func (o *Observer) Write(p []byte) (int, error) {
	if o.overflow {
		return len(p), nil
	}
	o.buf = append(o.buf, p...)
	if o.stream {
		for {
			i := bytes.IndexByte(o.buf, '\n')
			if i < 0 {
				break
			}
			o.line(bytes.TrimRight(o.buf[:i], "\r"))
			o.buf = o.buf[i+1:]
		}
	}
	if len(o.buf)+o.size > maxObserved {
		o.overflow, o.buf, o.data, o.size = true, nil, nil, 0
	}
	return len(p), nil
}

func (o *Observer) line(line []byte) {
	if len(line) == 0 {
		o.endEvent()
		return
	}
	if v, ok := bytes.CutPrefix(line, []byte("data:")); ok {
		v = bytes.TrimPrefix(v, []byte(" "))
		o.size += len(v)
		o.data = append(o.data, bytes.Clone(v))
	}
}

func (o *Observer) endEvent() {
	if len(o.data) > 0 {
		o.inspect(bytes.Join(o.data, []byte("\n")))
	}
	o.data, o.size = nil, 0
}

// Outcome returns the observed outcome. Call it after the body was consumed.
func (o *Observer) Outcome() Outcome {
	if o.stream {
		if len(o.buf) > 0 {
			o.line(bytes.TrimRight(o.buf, "\r"))
		}
		o.endEvent()
	} else if len(o.buf) > 0 {
		o.inspect(o.buf)
	}
	o.buf = nil
	return o.outcome
}

// status is the status of a task.
type status struct {
	State string `json:"state"`
}

// result covers the objects that responses and events carry: tasks, messages
// and update events. In version 1.0 they are wrapped in an object with one
// field that names the kind; in earlier versions, the kind is a field of the
// object.
type result struct {
	ID        string  `json:"id"`
	TaskID    string  `json:"taskId"`
	ContextID string  `json:"contextId"`
	MessageID string  `json:"messageId"`
	Status    *status `json:"status"`

	Task           *result `json:"task"`
	Message        *result `json:"message"`
	StatusUpdate   *result `json:"statusUpdate"`
	ArtifactUpdate *result `json:"artifactUpdate"`
}

func (o *Observer) inspect(data []byte) {
	data = bytes.TrimSpace(data)
	var envelope struct {
		JSONRPC string          `json:"jsonrpc"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(data, &envelope) != nil {
		return
	}
	if envelope.JSONRPC != "" {
		if len(envelope.Error) > 0 {
			o.outcome.Found, o.outcome.Error = true, envelope.Error
			return
		}
		data = envelope.Result
	}
	var r result
	if len(data) == 0 {
		return
	}
	// The decoder skips fields of unexpected types and reports them at the end.
	var typeErr *json.UnmarshalTypeError
	if err := json.Unmarshal(data, &r); err != nil && !errors.As(err, &typeErr) {
		return
	}
	for _, inner := range []*result{r.Task, r.StatusUpdate, r.ArtifactUpdate, r.Message} {
		if inner != nil {
			r = *inner
			break
		}
	}
	taskID := r.TaskID
	if taskID == "" && r.Status != nil {
		taskID = r.ID
	}
	o.outcome.Message = r.MessageID != "" && r.Status == nil
	if taskID == "" && !o.outcome.Message {
		return
	}
	o.outcome.Found, o.outcome.Result = true, bytes.Clone(data)
	if taskID != "" {
		o.outcome.TaskID = taskID
	}
	if r.ContextID != "" {
		o.outcome.ContextID = r.ContextID
	}
	if r.Status != nil && r.Status.State != "" {
		o.outcome.State = normalizeState(r.Status.State)
	}
}
