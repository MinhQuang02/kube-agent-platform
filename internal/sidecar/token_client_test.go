package sidecar

import (
	"context"
	"encoding/json"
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

	kapserver "github.com/MinhQuang02/kube-agent-platform/internal/server"
)

func TestTokensPathMatchesServer(t *testing.T) {
	if TokensPath != kapserver.TokensPath {
		t.Errorf("sidecar requests %s, server serves %s", TokensPath, kapserver.TokensPath)
	}
}

// newTokenServer serves tokens named after the request and counts requests.
func newTokenServer(t *testing.T, now *time.Time, fail *atomic.Bool) (*TokenClient, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != TokensPath || r.Header.Get("Authorization") != "Bearer sa-token" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if fail.Load() {
			http.Error(w, "tool server \"x\" is not granted to the agent", http.StatusForbidden)
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		time.Sleep(20 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":     fmt.Sprintf("%s/%s/%d", body["toolServer"], body["run"], calls.Load()),
			"expiresAt": now.Add(5 * time.Minute),
		})
	}))
	t.Cleanup(srv.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("sa-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	c, err := NewTokenClient(srv.URL, tokenFile, ca)
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return *now }
	return c, &calls
}

func TestTokenClientCachesPerServerAndRun(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	var fail atomic.Bool
	c, calls := newTokenServer(t, &now, &fail)
	ctx := context.Background()

	// Concurrent requests for the same token share one server request.
	var wg sync.WaitGroup
	tokens := make([]string, 8)
	for i := range tokens {
		wg.Go(func() {
			tok, err := c.Token(ctx, "billing", "run-1")
			if err != nil {
				t.Error(err)
			}
			tokens[i] = tok
		})
	}
	wg.Wait()
	if calls.Load() != 1 || tokens[0] != "billing/run-1/1" || tokens[7] != tokens[0] {
		t.Fatalf("calls = %d, tokens = %v", calls.Load(), tokens)
	}

	// Other runs and servers get their own tokens; the first stays cached.
	if tok, _ := c.Token(ctx, "billing", "run-2"); tok != "billing/run-2/2" {
		t.Errorf("token of another run = %q", tok)
	}
	if tok, _ := c.Token(ctx, "tickets", ""); tok != "tickets//3" {
		t.Errorf("token outside a run = %q", tok)
	}
	now = now.Add(3 * time.Minute)
	if tok, _ := c.Token(ctx, "billing", "run-1"); tok != "billing/run-1/1" {
		t.Errorf("cached token = %q", tok)
	}
	// A token that expires within the refresh margin is replaced.
	now = now.Add(90 * time.Second)
	if tok, _ := c.Token(ctx, "billing", "run-1"); tok != "billing/run-1/4" {
		t.Errorf("renewed token = %q", tok)
	}

	fail.Store(true)
	if _, err := c.Token(ctx, "billing", "run-3"); err == nil {
		t.Error("a refused request returned a token")
	}
}

func TestTokenClientBoundsItsCache(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	c := &TokenClient{now: func() time.Time { return now }, cache: map[tokenKey]cachedToken{}}
	for i := range maxCachedTokens {
		c.store(tokenKey{recipient: "s", run: fmt.Sprint(i)}, cachedToken{token: "t", expires: now.Add(time.Duration(i%2) * 5 * time.Minute)})
	}
	// Expiring tokens are dropped first.
	c.store(tokenKey{recipient: "s", run: "new"}, cachedToken{token: "t", expires: now.Add(5 * time.Minute)})
	if len(c.cache) != maxCachedTokens/2+1 {
		t.Errorf("cached tokens = %d", len(c.cache))
	}
}
