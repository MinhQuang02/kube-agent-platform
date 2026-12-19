package sidecar

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestViolationReporterRetriesUntilAccepted(t *testing.T) {
	var attempts atomic.Int32
	var got atomic.Pointer[Violation]
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != ViolationsPath || r.Header.Get("Authorization") != "Bearer sidecar-token" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		if attempts.Add(1) == 1 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		var v Violation
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		got.Store(&v)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("sidecar-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := NewViolationReporter(srv.URL+"/", caPEM(srv), token, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.Report(ctx, Violation{Kind: ViolationBypass, Message: "m", Sockets: []Socket{{Protocol: "tcp", Local: "10.0.0.1:1234"}}})
	v := got.Load()
	if v == nil || attempts.Load() != 2 {
		t.Fatalf("attempts = %d, violation = %+v", attempts.Load(), v)
	}
	if v.Kind != ViolationBypass || len(v.Sockets) != 1 || v.Sockets[0].Local != "10.0.0.1:1234" {
		t.Errorf("violation = %+v", v)
	}
}

func TestViolationReporterStopsWithTheContext(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	r, err := NewViolationReporter(srv.URL, caPEM(srv), filepath.Join(t.TempDir(), "missing"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() { r.Report(ctx, Violation{Kind: ViolationBypass}); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Report did not return after the context ended")
	}

	if _, err := NewViolationReporter("http://server", nil, "token", nil); err == nil {
		t.Error("a plain HTTP server URL was accepted")
	}
}
