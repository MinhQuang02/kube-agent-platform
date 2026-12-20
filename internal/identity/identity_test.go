package identity

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func testClaims(now time.Time) *Claims {
	return &Claims{
		Issuer: "https://kap-server.kap-system.svc", Subject: Subject("team-a", "triage"),
		Audience: []string{"http://tools.team-a.svc:8080/mcp"},
		IssuedAt: now.Unix(), NotBefore: now.Unix(), Expiry: now.Add(TokenTTL).Unix(), ID: "j1",
		Kap: AgentClaims{Namespace: "team-a", Agent: "triage", ServiceAccount: "triage",
			Pod: Pod{Name: "triage-0", UID: "uid-1"}, Run: "run-1"},
	}
}

func newTestSigner(t *testing.T) (*Signer, JWKS) {
	t.Helper()
	key, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	jwk, err := PublicJWK(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return s, JWKS{Keys: []JWK{jwk}}
}

func TestSignAndVerify(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s, keys := newTestSigner(t)
	if keys.Keys[0].KeyID != s.KeyID() || len(s.KeyID()) != 16 {
		t.Fatalf("key IDs: signer %q, JWK %q", s.KeyID(), keys.Keys[0].KeyID)
	}
	token, err := s.Sign(testClaims(now))
	if err != nil {
		t.Fatal(err)
	}
	header, _ := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[0])
	var h map[string]string
	if err := json.Unmarshal(header, &h); err != nil || h["alg"] != "ES256" || h["typ"] != "JWT" || h["kid"] != s.KeyID() {
		t.Errorf("header = %s", header)
	}
	c, err := Verify(token, keys, "http://tools.team-a.svc:8080/mcp", now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if c.Subject != "kap:agent:team-a:triage" || c.Kap.Run != "run-1" || c.Kap.Pod.UID != "uid-1" {
		t.Errorf("claims = %+v", c)
	}
}

func TestVerifyRejects(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s, keys := newTestSigner(t)
	_, otherKeys := newTestSigner(t)
	token, err := s.Sign(testClaims(now))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	forged := testClaims(now)
	forged.Kap.Agent = "admin"
	payload, _ := json.Marshal(forged)
	tampered := parts[0] + "." + base64.RawURLEncoding.EncodeToString(payload) + "." + parts[2]

	for name, tc := range map[string]struct {
		token    string
		keys     JWKS
		audience string
		at       time.Time
		want     error
	}{
		"tampered claims": {tampered, keys, "http://tools.team-a.svc:8080/mcp", now, ErrSignature},
		"unknown key":     {token, otherKeys, "http://tools.team-a.svc:8080/mcp", now, ErrUnknownKey},
		"expired":         {token, keys, "http://tools.team-a.svc:8080/mcp", now.Add(TokenTTL), ErrExpired},
		"not yet valid":   {token, keys, "http://tools.team-a.svc:8080/mcp", now.Add(-time.Second), ErrExpired},
		"other audience":  {token, keys, "http://other.svc/mcp", now, ErrNotAudience},
		"malformed":       {"a.b", keys, "http://tools.team-a.svc:8080/mcp", now, ErrMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Verify(tc.token, tc.keys, tc.audience, tc.at); !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestJWKSAdd(t *testing.T) {
	_, keys := newTestSigner(t)
	_, other := newTestSigner(t)
	if keys.Add(keys.Keys[0]) {
		t.Error("a key was added twice")
	}
	if !keys.Add(other.Keys[0]) || len(keys.Keys) != 2 {
		t.Errorf("keys = %+v", keys.Keys)
	}
}
