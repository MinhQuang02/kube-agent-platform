package sidecar

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/proxy"
	"github.com/MinhQuang02/kube-agent-platform/internal/identity"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
	kapserver "github.com/MinhQuang02/kube-agent-platform/internal/server"
)

func TestJWKSPathMatchesServer(t *testing.T) {
	if JWKSPath != kapserver.JWKSPath {
		t.Errorf("sidecar requests %s, server serves %s", JWKSPath, kapserver.JWKSPath)
	}
}

func newSigner(t *testing.T) (*identity.Signer, identity.JWK) {
	t.Helper()
	key, err := identity.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	s, err := identity.NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	jwk, err := identity.PublicJWK(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return s, jwk
}

func TestCallerVerifier(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	first, firstKey := newSigner(t)
	second, secondKey := newSigner(t)
	unknown, _ := newSigner(t)
	published := identity.JWKS{Keys: []identity.JWK{firstKey}}
	requests, down := 0, true
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if down || r.URL.Path != JWKSPath {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(published)
	}))
	defer srv.Close()
	v, err := NewCallerVerifier(srv.URL, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	if err != nil {
		t.Fatal(err)
	}
	v.now = func() time.Time { return now }
	verify := func(s *identity.Signer, audience string) error {
		t.Helper()
		token, err := s.Sign(&identity.Claims{Audience: []string{"me"}, NotBefore: now.Add(5 * time.Second).Unix(), Expiry: now.Add(time.Minute).Unix()})
		if err != nil {
			t.Fatal(err)
		}
		_, err = v.Verify(context.Background(), token, audience)
		return err
	}

	if err := verify(first, "me"); !errors.Is(err, proxy.ErrVerification) {
		t.Errorf("without a key set: %v", err)
	}
	down = false
	// The clock of the server is slightly ahead.
	if err := verify(first, "me"); err != nil {
		t.Errorf("valid token: %v", err)
	}
	if err := verify(first, "other"); !errors.Is(err, identity.ErrNotAudience) || errors.Is(err, proxy.ErrVerification) {
		t.Errorf("another audience: %v", err)
	}
	if requests != 2 {
		t.Errorf("key set requested %d times, want 2", requests)
	}

	// Tokens with unknown keys cannot cause a request each.
	for range 5 {
		if err := verify(unknown, "me"); !errors.Is(err, identity.ErrUnknownKey) {
			t.Errorf("unknown key: %v", err)
		}
	}
	if requests != 2 {
		t.Errorf("key set requested %d times, want 2", requests)
	}
	published.Keys = append(published.Keys, secondKey)
	now = now.Add(keySetRetryInterval)
	if err := verify(second, "me"); err != nil || requests != 3 {
		t.Errorf("new key: %v after %d requests", err, requests)
	}

	// The last key set remains in use while the server is down.
	down = true
	now = now.Add(keySetTTL + time.Second)
	if err := verify(first, "me"); err != nil || requests != 4 {
		t.Errorf("while the server is down: %v after %d requests", err, requests)
	}
	down = false
	published.Keys = published.Keys[1:]
	now = now.Add(keySetRetryInterval)
	if err := verify(first, "me"); !errors.Is(err, identity.ErrUnknownKey) {
		t.Errorf("key that is no longer published: %v", err)
	}
}

func TestTokenClientForAgents(t *testing.T) {
	var bodies []kapserver.TokenRequestBody
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body kapserver.TokenRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		bodies = append(bodies, body)
		_ = json.NewEncoder(w).Encode(kapserver.TokenResponseBody{Token: "t", ExpiresAt: time.Now().Add(5 * time.Minute)})
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("sa"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := NewTokenClient(srv.URL, tokenFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	if err != nil {
		t.Fatal(err)
	}
	peer := policy.AgentRef{Namespace: "team-b", Name: "researcher"}
	root := &identity.RunRef{Namespace: "team-c", Agent: "front", Run: "f1"}
	for _, d := range []identity.Delegation{{Depth: 1}, {Depth: 1}, {Depth: 2, Root: root}, {Depth: 2, Root: root}, {Depth: 2}} {
		if tok, err := c.AgentToken(context.Background(), peer, "run-1", d); err != nil || tok != "t" {
			t.Fatalf("AgentToken() = %q, %v", tok, err)
		}
	}
	if _, err := c.Token(context.Background(), peer.String(), "run-1"); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 4 {
		t.Fatalf("%d requests, want 4: %+v", len(bodies), bodies)
	}
	if b := bodies[1]; b.ToolServer != "" || *b.Agent != (kapserver.AgentName{Namespace: "team-b", Name: "researcher"}) || b.Run != "run-1" ||
		b.Delegation.Depth != 2 || *b.Delegation.Root != *root {
		t.Errorf("request = %+v", b)
	}
	if b := bodies[3]; b.ToolServer != "team-b/researcher" || b.Agent != nil || b.Delegation != nil {
		t.Errorf("request for a tool server = %+v", b)
	}
}
