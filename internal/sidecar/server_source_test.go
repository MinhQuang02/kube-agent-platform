package sidecar

import (
	"context"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	kapserver "github.com/MinhQuang02/kube-agent-platform/internal/server"
)

func TestConfigPathMatchesServer(t *testing.T) {
	if ConfigPath != kapserver.ConfigPath {
		t.Errorf("sidecar requests %s, server serves %s", ConfigPath, kapserver.ConfigPath)
	}
}

// fakeServer serves bundle versions and records request headers.
type fakeServer struct {
	mu       sync.Mutex
	version  string
	tokens   []string
	failures atomic.Int32
	changed  chan struct{}
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.failures.Load() > 0 {
		f.failures.Add(-1)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	f.mu.Lock()
	f.tokens = append(f.tokens, r.Header.Get("Authorization"))
	version, changed := f.version, f.changed
	f.mu.Unlock()
	// The server hardens the policies of sidecars that do not hold calls.
	if r.URL.Query().Get("features") != config.FeatureApprovals+","+config.FeatureA2A {
		http.Error(w, "no features", http.StatusBadRequest)
		return
	}
	if r.URL.Query().Get("version") == version {
		wait, _ := time.ParseDuration(r.URL.Query().Get("wait"))
		select {
		case <-changed:
			f.mu.Lock()
			version = f.version
			f.mu.Unlock()
		case <-time.After(wait):
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	_, _ = fmt.Fprintf(w, `{"version":%q,"agent":{"metadata":{"name":"a","namespace":"n"}}}`, version)
}

func (f *fakeServer) publish(version string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.version = version
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *fakeServer) seenTokens() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.tokens...)
}

func TestServerSource(t *testing.T) {
	fake := &fakeServer{version: "v1", changed: make(chan struct{})}
	srv := httptest.NewTLSServer(fake)
	defer srv.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("token-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	applied := make(chan string, 10)
	src := &ServerSource{URL: srv.URL + "/", TokenFile: tokenFile, CA: ca, Wait: 200 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		src.Run(ctx, func(b *config.Bundle) error {
			applied <- b.Version
			return nil
		})
	}()

	expect := func(version string) {
		t.Helper()
		select {
		case v := <-applied:
			if v != version {
				t.Fatalf("applied %s, want %s", v, version)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("version %s was not applied", version)
		}
	}
	expect("v1")

	// The token is read again for every request.
	if err := os.WriteFile(tokenFile, []byte("token-2"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	fake.publish("v2")
	expect("v2")
	tokens := fake.seenTokens()
	if tokens[0] != "Bearer token-1" || tokens[len(tokens)-1] != "Bearer token-2" {
		t.Errorf("tokens = %v", tokens)
	}

	// The source recovers from server errors.
	fake.failures.Store(2)
	time.Sleep(300 * time.Millisecond)
	fake.publish("v3")
	expect("v3")

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("source did not stop")
	}
	select {
	case v := <-applied:
		t.Errorf("unexpected version %s applied", v)
	default:
	}
}

func TestServerSourceRejectsInsecureConfiguration(t *testing.T) {
	for _, src := range []*ServerSource{
		{URL: "http://kap-server.kap-system.svc"},
		{URL: "not a url"},
		{URL: "https://kap-server.kap-system.svc", CA: []byte("not pem")},
	} {
		if err := src.init(); err == nil {
			t.Errorf("init(%+v) succeeded", src)
		}
	}
}

func TestServerSourceUntrustedServer(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	other := httptest.NewTLSServer(http.NotFoundHandler())
	defer other.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	_ = os.WriteFile(tokenFile, []byte("t"), 0o600)

	src := &ServerSource{URL: srv.URL, TokenFile: tokenFile, Wait: time.Second,
		CA: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: other.Certificate().Raw})}
	if err := src.init(); err != nil {
		t.Fatal(err)
	}
	if _, err := src.fetch(context.Background(), ""); err == nil {
		t.Error("fetch from a server with an untrusted certificate succeeded")
	}
}
