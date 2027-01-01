package sidecar

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// EventsPath is the path of the server's step event endpoint.
const EventsPath = "/v1/sidecar/events"

// maxBatchBytes bounds the size of a request, which the server limits to 8 MiB.
const maxBatchBytes = 4 << 20

// ServerSink sends step events to the platform server in batches. Events are
// buffered in memory and never block the request path: when the buffer is
// full, the oldest events are dropped and counted. Before that, new events lose
// their payloads once the payloads would take up most of the buffer.
type ServerSink struct {
	url       string
	tokenFile string
	client    *http.Client
	log       *slog.Logger

	bufferSize    int
	bufferBytes   int
	batchSize     int
	flushInterval time.Duration

	mu sync.Mutex
	// buf holds the encoded events, and size is their size in bytes.
	buf  [][]byte
	size int
	// head is the sequence number of buf[0]; it advances as events are sent
	// or dropped.
	head    uint64
	dropped uint64
	wake    chan struct{}
}

// ServerSinkOptions configures a ServerSink.
type ServerSinkOptions struct {
	// URL is the base URL of the server.
	URL string
	// TokenFile holds the projected service account token.
	TokenFile string
	// CA is the PEM-encoded certificate authority of the server.
	CA []byte
	// BufferSize bounds the number of buffered events. Defaults to 10000.
	BufferSize int
	// BufferBytes bounds the size of the buffered events. Defaults to 32 MiB.
	BufferBytes int
	// BatchSize is the maximum number of events per request. Defaults to 500.
	BatchSize int
	// FlushInterval is how long events wait before they are sent. Defaults
	// to one second.
	FlushInterval time.Duration
	Logger        *slog.Logger
}

// NewServerSink creates a sink. Events are sent once Run is called.
func NewServerSink(o ServerSinkOptions) (*ServerSink, error) {
	client, err := newServerClient(o.URL, o.CA, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if o.BufferSize <= 0 {
		o.BufferSize = 10000
	}
	if o.BufferBytes <= 0 {
		o.BufferBytes = 32 << 20
	}
	if o.BatchSize <= 0 {
		o.BatchSize = 500
	}
	o.BatchSize = min(o.BatchSize, o.BufferSize)
	if o.FlushInterval <= 0 {
		o.FlushInterval = time.Second
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &ServerSink{
		url:           strings.TrimSuffix(o.URL, "/") + EventsPath,
		tokenFile:     o.TokenFile,
		client:        client,
		log:           o.Logger,
		bufferSize:    o.BufferSize,
		bufferBytes:   o.BufferBytes,
		batchSize:     o.BatchSize,
		flushInterval: o.FlushInterval,
		wake:          make(chan struct{}, 1),
	}, nil
}

// Emit implements event.Sink.
func (s *ServerSink) Emit(step event.Step) {
	step.Bound()
	data, err := encodeStep(step)
	if err != nil {
		s.log.Error("encoding a step event failed", "kind", step.Kind, "run", step.RunID, "error", err)
	}
	s.mu.Lock()
	if hasPayload := step.Request != nil || step.Response != nil; hasPayload && s.size+len(data) > s.bufferBytes/4*3 {
		step.Request, step.Response = nil, nil
		if data, err = json.Marshal(step); err != nil {
			data = nil
		}
	}
	if data == nil {
		s.dropped++
		s.mu.Unlock()
		return
	}
	for len(s.buf) > 0 && (len(s.buf) >= s.bufferSize || s.size+len(data) > s.bufferBytes) {
		s.remove(1)
		s.dropped++
	}
	s.buf = append(s.buf, data)
	s.size += len(data)
	full := len(s.buf) >= s.batchSize || s.size >= maxBatchBytes
	s.mu.Unlock()
	if full {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

// encodeStep encodes a step, without its payloads if they cannot be encoded.
func encodeStep(step event.Step) ([]byte, error) {
	data, err := json.Marshal(step)
	if err != nil && (step.Request != nil || step.Response != nil) {
		step.Request, step.Response = nil, nil
		data, err = json.Marshal(step)
	}
	return data, err
}

// remove removes the oldest n events. The caller holds the mutex.
func (s *ServerSink) remove(n int) {
	for i, data := range s.buf[:n] {
		s.size -= len(data)
		s.buf[i] = nil
	}
	s.buf = s.buf[n:]
	s.head += uint64(n)
}

// Dropped returns the number of events that were lost: because the buffer was
// full, or because the server rejected them.
func (s *ServerSink) Dropped() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropped
}

// Buffered returns the number of events that wait for their delivery.
func (s *ServerSink) Buffered() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.buf)
}

// Run sends buffered events until ctx is canceled, then makes a last attempt
// to send the remaining events.
func (s *ServerSink) Run(ctx context.Context) {
	t := time.NewTicker(s.flushInterval)
	defer t.Stop()
	backoff := minBackoff
	var retryAt time.Time
	for {
		select {
		case <-ctx.Done():
			s.drain()
			return
		case <-t.C:
		case <-s.wake:
		}
		if time.Now().Before(retryAt) {
			continue
		}
		if err := s.flush(ctx); err != nil {
			if ctx.Err() != nil {
				continue
			}
			s.log.Warn("sending step events failed", "error", err, "retryIn", backoff)
			retryAt = time.Now().Add(backoff)
			backoff = min(2*backoff, maxBackoff)
			continue
		}
		backoff, retryAt = minBackoff, time.Time{}
	}
}

func (s *ServerSink) drain() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.flush(ctx); err != nil {
		s.log.Warn("sending step events at shutdown failed", "error", err)
	}
}

// rejectedError reports a batch that the server will never accept.
type rejectedError struct{ status, message string }

func (e *rejectedError) Error() string {
	return "the server rejected the events: " + e.status + ": " + e.message
}

// flush sends batches until the buffer is empty. A batch that cannot be sent
// stays in the buffer. A batch that the server rejects is sent in smaller ones, so
// that only the events that cause the rejection are lost.
func (s *ServerSink) flush(ctx context.Context) error {
	limit := s.batchSize
	for {
		s.mu.Lock()
		start, n, size := s.head, 0, 0
		for n < min(len(s.buf), limit) && (n == 0 || size+len(s.buf[n]) <= maxBatchBytes) {
			size += len(s.buf[n])
			n++
		}
		batch := slices.Clone(s.buf[:n])
		s.mu.Unlock()
		if n == 0 {
			return nil
		}
		err := s.send(ctx, batch)
		var rejected *rejectedError
		switch {
		case errors.As(err, &rejected) && n > 1:
			limit = n / 2
			continue
		case errors.As(err, &rejected):
			s.log.Error("the server rejected a step event", "status", rejected.status, "message", rejected.message)
		case err != nil:
			return err
		default:
			limit = min(2*limit, s.batchSize)
		}
		s.mu.Lock()
		if rejected != nil {
			s.dropped++
		}
		// Events of the batch may have been dropped while it was in flight.
		if end := start + uint64(n); end > s.head {
			s.remove(min(int(end-s.head), len(s.buf)))
		}
		s.mu.Unlock()
	}
}

func (s *ServerSink) send(ctx context.Context, batch [][]byte) error {
	body := slices.Concat([]byte{'['}, bytes.Join(batch, []byte{','}), []byte{']'})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := authorize(req, s.tokenFile); err != nil {
		return err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch resp.StatusCode {
	case http.StatusAccepted, http.StatusOK:
		return nil
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return &rejectedError{resp.Status, strings.TrimSpace(string(msg))}
	default:
		return fmt.Errorf("server responded %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
}
