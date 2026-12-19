package mcp

import (
	"bytes"
	"io"
)

// SSERewriter relays a server-sent event stream of JSON-RPC messages and
// filters the results of tracked tools/list responses. Events are written as
// soon as they are complete, so streaming latency is preserved.
type SSERewriter struct {
	w       io.Writer
	ids     map[string]bool
	allowed func(string) bool

	partial []byte   // incomplete line
	event   [][]byte // lines of the current event
}

// NewSSERewriter returns a rewriter that writes the filtered stream to w.
func NewSSERewriter(w io.Writer, ids map[string]bool, allowed func(string) bool) *SSERewriter {
	return &SSERewriter{w: w, ids: ids, allowed: allowed}
}

// Write consumes stream bytes.
func (s *SSERewriter) Write(p []byte) (int, error) {
	s.partial = append(s.partial, p...)
	for {
		i := bytes.IndexByte(s.partial, '\n')
		if i < 0 {
			break
		}
		line := s.partial[:i+1]
		s.partial = s.partial[i+1:]
		if err := s.line(line); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Flush writes any buffered data, for example an event that was not
// terminated by a blank line when the stream ended.
func (s *SSERewriter) Flush() error {
	if len(s.partial) > 0 {
		s.event = append(s.event, s.partial)
		s.partial = nil
	}
	return s.emit()
}

func (s *SSERewriter) line(line []byte) error {
	if len(bytes.TrimRight(line, "\r\n")) == 0 {
		s.event = append(s.event, line)
		return s.emit()
	}
	s.event = append(s.event, append([]byte(nil), line...))
	return nil
}

// emit writes the current event, rewriting its data if it carries a tracked
// tools/list response.
func (s *SSERewriter) emit() error {
	if len(s.event) == 0 {
		return nil
	}
	defer func() { s.event = s.event[:0] }()

	var data [][]byte
	dataLines := 0
	for _, l := range s.event {
		if v, ok := bytes.CutPrefix(bytes.TrimRight(l, "\r\n"), []byte("data:")); ok {
			data = append(data, bytes.TrimPrefix(v, []byte(" ")))
			dataLines++
		}
	}
	var out bytes.Buffer
	if dataLines > 0 && len(s.ids) > 0 {
		joined := bytes.Join(data, []byte("\n"))
		rewritten := rewriteMessage(joined, s.ids, s.allowed)
		if !bytes.Equal(rewritten, joined) {
			written := false
			for _, l := range s.event {
				if bytes.HasPrefix(l, []byte("data:")) {
					if !written {
						out.WriteString("data: ")
						out.Write(rewritten)
						out.WriteByte('\n')
						written = true
					}
					continue
				}
				out.Write(l)
			}
			_, err := s.w.Write(out.Bytes())
			return err
		}
	}
	for _, l := range s.event {
		out.Write(l)
	}
	_, err := s.w.Write(out.Bytes())
	return err
}
