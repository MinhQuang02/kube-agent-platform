package mcp

import (
	"bytes"
	"encoding/json"
)

// maxObservedMessage bounds the memory used to observe a response.
const maxObservedMessage = 16 << 20

// Outcome is the response to an observed request.
type Outcome struct {
	// Found reports whether the response was seen.
	Found bool
	// Result is the result of a successful response.
	Result json.RawMessage
	// Error is the error of a JSON-RPC error response.
	Error json.RawMessage
}

// Failed reports whether the request failed, either with a JSON-RPC error or
// with a tool result marked as an error.
func (o Outcome) Failed() bool {
	if len(o.Error) > 0 {
		return true
	}
	var r struct {
		IsError bool `json:"isError"`
	}
	return json.Unmarshal(o.Result, &r) == nil && r.IsError
}

// ResultObserver extracts the response to one request from a response body,
// which holds either JSON (a message or a batch) or a server-sent event
// stream. It is written to as the body is relayed and never alters it.
type ResultObserver struct {
	id     string
	stream bool

	buf      []byte   // JSON body, or the incomplete line of a stream
	data     [][]byte // data lines of the current event
	size     int
	overflow bool
	outcome  Outcome
}

// NewResultObserver returns an observer of the response to the request with
// the given id.
func NewResultObserver(id json.RawMessage, stream bool) *ResultObserver {
	return &ResultObserver{id: string(bytes.TrimSpace(id)), stream: stream}
}

// Write consumes body bytes.
func (o *ResultObserver) Write(p []byte) (int, error) {
	if o.outcome.Found || o.overflow {
		return len(p), nil
	}
	o.buf = append(o.buf, p...)
	if !o.stream {
		if len(o.buf) > maxObservedMessage {
			o.overflow, o.buf = true, nil
		}
		return len(p), nil
	}
	for !o.outcome.Found {
		i := bytes.IndexByte(o.buf, '\n')
		if i < 0 {
			break
		}
		line := bytes.TrimRight(o.buf[:i], "\r")
		o.buf = o.buf[i+1:]
		if len(line) == 0 {
			o.endEvent()
			continue
		}
		if v, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			v = bytes.TrimPrefix(v, []byte(" "))
			o.size += len(v)
			o.data = append(o.data, append([]byte(nil), v...))
		}
	}
	if len(o.buf)+o.size > maxObservedMessage {
		o.overflow, o.buf, o.data = true, nil, nil
	}
	return len(p), nil
}

// Outcome returns the observed response. Call it after the body was consumed.
func (o *ResultObserver) Outcome() Outcome {
	if o.outcome.Found || o.overflow {
		return o.outcome
	}
	if o.stream {
		if len(o.buf) > 0 {
			if v, ok := bytes.CutPrefix(bytes.TrimRight(o.buf, "\r"), []byte("data:")); ok {
				o.data = append(o.data, bytes.TrimPrefix(v, []byte(" ")))
			}
			o.buf = nil
		}
		o.endEvent()
		return o.outcome
	}
	body := bytes.TrimSpace(o.buf)
	if len(body) > 0 && body[0] == '[' {
		var msgs []json.RawMessage
		if json.Unmarshal(body, &msgs) == nil {
			for _, m := range msgs {
				if o.inspect(m) {
					break
				}
			}
		}
	} else {
		o.inspect(body)
	}
	return o.outcome
}

func (o *ResultObserver) endEvent() {
	if len(o.data) == 0 {
		return
	}
	o.inspect(bytes.Join(o.data, []byte("\n")))
	o.data, o.size = nil, 0
}

func (o *ResultObserver) inspect(data []byte) bool {
	var m Message
	if json.Unmarshal(data, &m) != nil || !m.IsResponse() || string(bytes.TrimSpace(m.ID)) != o.id {
		return false
	}
	o.outcome = Outcome{Found: true, Result: m.Result, Error: m.Error}
	return true
}
