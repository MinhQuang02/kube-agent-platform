package sidecar

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

type eventServer struct {
	mu       sync.Mutex
	received []event.Step
	tokens   []string
	fail     atomic.Bool
	status   int
}

func (e *eventServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != EventsPath || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	if e.fail.Load() {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if e.status != 0 {
		http.Error(w, "rejected", e.status)
		return
	}
	var steps []event.Step
	if err := json.NewDecoder(r.Body).Decode(&steps); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	e.mu.Lock()
	e.received = append(e.received, steps...)
	e.tokens = append(e.tokens, r.Header.Get("Authorization"))
	e.mu.Unlock()
	w.WriteHeader(http.StatusAccepted)
}

func (e *eventServer) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.received)
}

func newTestSink(t *testing.T, srv *httptest.Server, o ServerSinkOptions) *ServerSink {
	t.Helper()
	t.Cleanup(srv.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("sidecar-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o.Server = testServer(t, srv, token)
	if o.FlushInterval == 0 {
		o.FlushInterval = 10 * time.Millisecond
	}
	return NewServerSink(o)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func step(run string) event.Step {
	return event.Step{Time: time.Now(), Kind: event.KindModelCall, RunID: run}
}

func TestServerSinkSendsBatches(t *testing.T) {
	es := &eventServer{}
	srv := httptest.NewTLSServer(es)
	defer srv.Close()
	sink := newTestSink(t, srv, ServerSinkOptions{BatchSize: 3})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { sink.Run(ctx); close(done) }()

	for i := range 7 {
		sink.Emit(step(string(rune('a' + i))))
	}
	waitFor(t, "all events", func() bool { return es.count() == 7 })
	// Delivery is at least once: canceling while the response to the last
	// batch is in flight would send that batch again when draining.
	waitFor(t, "all events to be acknowledged", func() bool { return sink.Buffered() == 0 })
	cancel()
	<-done

	es.mu.Lock()
	defer es.mu.Unlock()
	for i, s := range es.received {
		if s.RunID != string(rune('a'+i)) {
			t.Errorf("event %d has run %q; order was not preserved", i, s.RunID)
		}
	}
	for _, tok := range es.tokens {
		if tok != "Bearer sidecar-token" {
			t.Errorf("authorization = %q", tok)
		}
	}
}

func TestServerSinkRetriesAndDrains(t *testing.T) {
	es := &eventServer{}
	es.fail.Store(true)
	srv := httptest.NewTLSServer(es)
	defer srv.Close()
	sink := newTestSink(t, srv, ServerSinkOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { sink.Run(ctx); close(done) }()

	sink.Emit(step("r1"))
	sink.Emit(step("r2"))
	time.Sleep(50 * time.Millisecond)
	if es.count() != 0 {
		t.Fatal("events accepted by a failing server")
	}
	// Events kept while the server failed are sent at shutdown.
	es.fail.Store(false)
	cancel()
	<-done
	if es.count() != 2 {
		t.Errorf("received %d events after shutdown, want 2", es.count())
	}
}

func TestServerSinkRetriesAtShutdown(t *testing.T) {
	es := &eventServer{}
	es.fail.Store(true)
	sink := newTestSink(t, httptest.NewTLSServer(es), ServerSinkOptions{})
	sink.Emit(step("r1"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan struct{})
	go func() { sink.Run(ctx); close(done) }()
	time.Sleep(200 * time.Millisecond)
	es.fail.Store(false)
	<-done
	if es.count() != 1 {
		t.Errorf("received %d events after the server returned, want 1", es.count())
	}
}

func TestServerSinkGivesUpAtShutdownWhenRefused(t *testing.T) {
	es := &eventServer{status: http.StatusForbidden}
	sink := newTestSink(t, httptest.NewTLSServer(es), ServerSinkOptions{})
	sink.Emit(step("r1"))
	start := time.Now()
	sink.drain()
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("the sink sent a refused event for %s", elapsed)
	}
}

func TestServerSinkDropsOldestWhenFull(t *testing.T) {
	es := &eventServer{}
	srv := httptest.NewTLSServer(es)
	defer srv.Close()
	sink := newTestSink(t, srv, ServerSinkOptions{BufferSize: 3})
	for _, id := range []string{"r1", "r2", "r3", "r4", "r5"} {
		sink.Emit(step(id))
	}
	if sink.Dropped() != 2 {
		t.Errorf("dropped = %d, want 2", sink.Dropped())
	}
	if err := sink.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	es.mu.Lock()
	defer es.mu.Unlock()
	if len(es.received) != 3 || es.received[0].RunID != "r3" || es.received[2].RunID != "r5" {
		t.Errorf("received = %+v", es.received)
	}
}

func TestServerSinkLosesOnlyRejectedEvents(t *testing.T) {
	es := &eventServer{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"bad"`)) {
			http.Error(w, "invalid event batch", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		es.ServeHTTP(w, r)
	}))
	defer srv.Close()
	sink := newTestSink(t, srv, ServerSinkOptions{})
	for i := range 20 {
		if i == 7 {
			sink.Emit(step("bad"))
			continue
		}
		sink.Emit(step(strconv.Itoa(i)))
	}
	if err := sink.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if es.count() != 19 || sink.Dropped() != 1 || sink.Buffered() != 0 {
		t.Errorf("received = %d, dropped = %d, buffered = %d; want 19, 1 and 0", es.count(), sink.Dropped(), sink.Buffered())
	}
}

func TestServerSinkLimitsTheSizeOfBatches(t *testing.T) {
	es := &eventServer{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > 8<<20 {
			t.Errorf("a batch has %d bytes", r.ContentLength)
		}
		es.ServeHTTP(w, r)
	}))
	defer srv.Close()
	sink := newTestSink(t, srv, ServerSinkOptions{})
	payload := json.RawMessage(`"` + strings.Repeat("x", 60<<10) + `"`)
	for i := range 150 {
		s := step(strconv.Itoa(i))
		s.Request, s.Response = payload, payload
		sink.Emit(s)
	}
	if err := sink.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if es.count() != 150 || sink.Dropped() != 0 {
		t.Errorf("received = %d, dropped = %d; want all events", es.count(), sink.Dropped())
	}
}

// During an outage of the server, the payloads of steps are given up before steps.
func TestServerSinkLimitsItsMemory(t *testing.T) {
	sink := newTestSink(t, httptest.NewTLSServer(http.NotFoundHandler()), ServerSinkOptions{BufferBytes: 1 << 20})
	payload := json.RawMessage(`"` + strings.Repeat("x", 60<<10) + `"`)
	for i := range 500 {
		s := step(strconv.Itoa(i))
		s.Request = payload
		sink.Emit(s)
	}
	if sink.size > 1<<20 || sink.Dropped() != 0 || sink.Buffered() != 500 {
		t.Errorf("buffer = %d bytes of %d events, dropped = %d; want at most 1 MiB with all events", sink.size, sink.Buffered(), sink.Dropped())
	}
	for range 10_000 {
		sink.Emit(step(strings.Repeat("x", 200)))
	}
	size := 0
	for _, data := range sink.buf {
		size += len(data)
	}
	if sink.size != size || size > 1<<20 || sink.Dropped() == 0 {
		t.Errorf("buffer = %d bytes, counted %d, dropped = %d", size, sink.size, sink.Dropped())
	}
}

// An agent chooses the names of the tools that it calls.
func TestServerSinkBoundsEvents(t *testing.T) {
	es := &eventServer{}
	srv := httptest.NewTLSServer(es)
	defer srv.Close()
	sink := newTestSink(t, srv, ServerSinkOptions{})
	bad := step("r1")
	bad.Kind, bad.Tool = event.KindToolCall, "a\x00"+strings.Repeat("b", 10<<20)
	sink.Emit(bad)
	if err := sink.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if es.count() != 1 || len(es.received[0].Tool) > 1024 || strings.Contains(es.received[0].Tool, "\x00") {
		t.Errorf("received %d events", es.count())
	}
}
