package sidecar

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// EventsPath is the path of the server's step event endpoint.
const EventsPath = "/v1/sidecar/events"

// ServerSink sends step events to the platform server in batches. Events are
// buffered in memory and never block the request path: when the buffer is
// full, the oldest events are dropped and counted.
type ServerSink struct {
	url       string
	tokenFile string
	client    *http.Client
	log       *slog.Logger

	bufferSize    int
	batchSize     int
	flushInterval time.Duration

	mu  sync.Mutex
	buf []event.Step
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
		batchSize:     o.BatchSize,
		flushInterval: o.FlushInterval,
		wake:          make(chan struct{}, 1),
	}, nil
}

// Emit implements event.Sink.
func (s *ServerSink) Emit(step event.Step) {
	s.mu.Lock()
	if len(s.buf) >= s.bufferSize {
		s.buf = s.buf[1:]
		s.head++
		s.dropped++
	}
	s.buf = append(s.buf, step)
	full := len(s.buf) >= s.batchSize
	s.mu.Unlock()
	if full {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

// Dropped returns the number of events dropped because the buffer was full.
func (s *ServerSink) Dropped() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropped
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

// flush sends batches until the buffer is empty. A batch that cannot be sent
// stays in the buffer.
func (s *ServerSink) flush(ctx context.Context) error {
	for {
		s.mu.Lock()
		n := min(len(s.buf), s.batchSize)
		start := s.head
		batch := append([]event.Step(nil), s.buf[:n]...)
		s.mu.Unlock()
		if n == 0 {
			return nil
		}
		if err := s.send(ctx, batch); err != nil {
			return err
		}
		s.mu.Lock()
		// Events of the batch may have been dropped while it was in flight.
		if end := start + uint64(n); end > s.head {
			sent := min(int(end-s.head), len(s.buf))
			s.buf = s.buf[sent:]
			s.head += uint64(sent)
		}
		s.mu.Unlock()
	}
}

func (s *ServerSink) send(ctx context.Context, batch []event.Step) error {
	body, err := json.Marshal(batch)
	if err != nil {
		return err
	}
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
		// The server will never accept this batch; drop it rather than
		// blocking every later event.
		s.log.Error("the server rejected step events", "events", len(batch), "status", resp.Status, "message", strings.TrimSpace(string(msg)))
		return nil
	default:
		return fmt.Errorf("server responded %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
}
