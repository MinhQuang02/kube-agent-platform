// Package oidctest provides an OpenID Connect provider for tests. It issues the
// tokens that a test asks for, and exchanges them as defined by RFC 8693.
package oidctest

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// Provider is an http.Handler that serves the metadata, the keys and the token
// endpoint of a provider.
type Provider struct {
	// Issuer is the URL at which the provider is served.
	Issuer string
	// ClientID and ClientSecret authenticate the client that exchanges tokens.
	// The provider exchanges only tokens that name the client as an audience.
	ClientID     string
	ClientSecret string
	// Lifetime of exchanged tokens. Defaults to five minutes.
	Lifetime time.Duration

	mu        sync.Mutex
	keys      []jose.JSONWebKey
	refused   map[string]string
	exchanges []url.Values
	requests  map[string]int
}

// New returns a provider with a signing key.
func New(issuer, clientID, clientSecret string) (*Provider, error) {
	p := &Provider{Issuer: issuer, ClientID: clientID, ClientSecret: clientSecret, refused: map[string]string{}, requests: map[string]int{}}
	if err := p.Rotate(); err != nil {
		return nil, err
	}
	return p, nil
}

// Rotate makes the provider sign with a new key, and publish only that key.
func (p *Provider) Rotate() error {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys = []jose.JSONWebKey{{Key: key, KeyID: fmt.Sprintf("key-%d", time.Now().UnixNano()), Algorithm: string(jose.RS256), Use: "sig"}}
	return nil
}

// Refuse makes the provider refuse to issue tokens for an audience.
func (p *Provider) Refuse(audience, code string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refused[audience] = code
}

// Exchanges returns the parameters of the token exchanges so far.
func (p *Provider) Exchanges() []url.Values {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.exchanges)
}

// Requests returns the number of requests to a path.
func (p *Provider) Requests(path string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.requests[path]
}

// Token returns a token of a user for an audience, valid for an hour. Further
// claims replace the defaults; nil removes a claim.
func (p *Provider) Token(subject, audience string, claims map[string]any) (string, error) {
	now := time.Now()
	all := map[string]any{"iss": p.Issuer, "sub": subject, "aud": []string{audience, p.ClientID},
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}
	maps.Copy(all, claims)
	maps.DeleteFunc(all, func(_ string, v any) bool { return v == nil })
	return p.sign(all)
}

func (p *Provider) sign(claims map[string]any) (string, error) {
	p.mu.Lock()
	key := p.keys[0]
	p.mu.Unlock()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("at+jwt"))
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	jws, err := signer.Sign(payload)
	if err != nil {
		return "", err
	}
	return jws.CompactSerialize()
}

// Verify returns the claims of a token that the provider issued.
func (p *Provider) Verify(token string) (map[string]any, error) {
	jws, err := jose.ParseSignedCompact(token, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	key := p.keys[0].Public()
	p.mu.Unlock()
	payload, err := jws.Verify(key.Key)
	if err != nil {
		return nil, err
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, err
	}
	return claims, nil
}

func (p *Provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.requests[r.URL.Path]++
	p.mu.Unlock()
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		respond(w, http.StatusOK, map[string]any{"issuer": p.Issuer, "jwks_uri": p.Issuer + "/keys", "token_endpoint": p.Issuer + "/token"})
	case "/keys":
		p.mu.Lock()
		public := make([]jose.JSONWebKey, len(p.keys))
		for i := range p.keys {
			public[i] = p.keys[i].Public()
		}
		p.mu.Unlock()
		respond(w, http.StatusOK, jose.JSONWebKeySet{Keys: public})
	case "/token":
		p.exchange(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (p *Provider) exchange(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, code string) {
		respond(w, status, map[string]string{"error": code, "error_description": "the request was not accepted"})
	}
	if r.Method != http.MethodPost || r.ParseForm() != nil {
		fail(http.StatusBadRequest, "invalid_request")
		return
	}
	id, secret, basic := r.BasicAuth()
	if basic {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if id != p.ClientID || secret != p.ClientSecret {
		fail(http.StatusUnauthorized, "invalid_client")
		return
	}
	p.mu.Lock()
	p.exchanges = append(p.exchanges, r.PostForm)
	refused := p.refused[r.PostForm.Get("audience")]
	p.mu.Unlock()
	if r.PostForm.Get("grant_type") != "urn:ietf:params:oauth:grant-type:token-exchange" {
		fail(http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	subject, err := p.Verify(r.PostForm.Get("subject_token"))
	if err != nil || !hasAudience(subject["aud"], p.ClientID) {
		fail(http.StatusBadRequest, "invalid_request")
		return
	}
	if refused != "" {
		fail(http.StatusBadRequest, refused)
		return
	}
	lifetime := p.Lifetime
	if lifetime <= 0 {
		lifetime = 5 * time.Minute
	}
	now := time.Now()
	claims := maps.Clone(subject)
	// The client is an audience too, so that a called agent can exchange the
	// token again.
	claims["aud"] = []string{r.PostForm.Get("audience"), p.ClientID}
	claims["azp"] = p.ClientID
	claims["scope"] = r.PostForm.Get("scope")
	claims["iat"], claims["exp"] = now.Unix(), now.Add(lifetime).Unix()
	token, err := p.sign(claims)
	if err != nil {
		fail(http.StatusInternalServerError, "server_error")
		return
	}
	respond(w, http.StatusOK, map[string]any{"access_token": token, "token_type": "Bearer", "expires_in": int(lifetime.Seconds()),
		"issued_token_type": "urn:ietf:params:oauth:token-type:access_token"})
}

func hasAudience(aud any, want string) bool {
	switch v := aud.(type) {
	case string:
		return v == want
	case []any:
		return slices.Contains(v, any(want))
	}
	return false
}

func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Bearer returns the token of an Authorization header.
func Bearer(h http.Header) string {
	return strings.TrimPrefix(h.Get("Authorization"), "Bearer ")
}
