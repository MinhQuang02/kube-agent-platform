package oidc

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/MinhQuang02/kube-agent-platform/internal/oidc/oidctest"
)

const (
	clientID     = "kap client"
	clientSecret = "s3cret:/+%"
)

// startProvider serves a provider, and returns a client whose clock the test
// controls.
func startProvider(t *testing.T) (*oidctest.Provider, *Provider, *Client, *time.Time) {
	t.Helper()
	srv := httptest.NewServer(nil)
	t.Cleanup(srv.Close)
	idp, err := oidctest.New(srv.URL, clientID, clientSecret)
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = idp
	c := NewClient(nil)
	now := time.Now()
	c.now = func() time.Time { return now }
	return idp, &Provider{Issuer: srv.URL, UsernameClaim: "email", GroupsClaim: "groups",
		Exchange: &ExchangeClient{ID: clientID, Secret: clientSecret}}, c, &now
}

func issue(t *testing.T, idp *oidctest.Provider, subject string, claims map[string]any) string {
	t.Helper()
	token, err := idp.Token(subject, "support-agent", claims)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestVerify(t *testing.T) {
	idp, p, c, now := startProvider(t)
	ctx := context.Background()
	audiences := []string{"other", "support-agent"}

	raw := issue(t, idp, "alice", map[string]any{"email": "alice@example.com", "groups": []string{"support", "eu"}})
	token, err := c.Verify(ctx, p, audiences, raw)
	if err != nil {
		t.Fatal(err)
	}
	if u := token.User; u.Subject != "alice" || u.Issuer != p.Issuer || u.Name != "alice@example.com" || !slices.Equal(u.Groups, []string{"support", "eu"}) {
		t.Errorf("user = %+v", u)
	}
	if token.Raw != raw || token.Expires.Before(now.Add(59*time.Minute)) {
		t.Errorf("token expires %s", token.Expires)
	}

	// A single audience or group may be a string; other claims are optional.
	raw = issue(t, idp, "bob", map[string]any{"aud": "support-agent", "groups": "ops"})
	if token, err = c.Verify(ctx, p, audiences, raw); err != nil || !slices.Equal(token.User.Groups, []string{"ops"}) || token.User.Name != "" {
		t.Errorf("Verify() = %+v, %v", token, err)
	}

	for name, claims := range map[string]map[string]any{
		"another audience":  {"aud": "billing"},
		"no audience":       {"aud": nil},
		"another issuer":    {"iss": "https://login.example.org"},
		"expired":           {"exp": now.Add(-time.Minute).Unix()},
		"no expiry":         {"exp": nil},
		"not valid yet":     {"nbf": now.Add(time.Minute).Unix()},
		"no subject":        {"sub": nil},
		"line break in sub": {"sub": "alice\r\nX-Kap-Caller: team-a/admin"},
		"long subject":      {"sub": strings.Repeat("a", 256)},
		"bound to a key":    {"cnf": map[string]string{"jkt": "thumbprint"}},
		"name is a number":  {"email": 7},
		"groups are maps":   {"groups": map[string]string{"a": "b"}},
	} {
		t.Run(name, func(t *testing.T) {
			token, err := c.Verify(ctx, p, audiences, issue(t, idp, "alice", claims))
			if err == nil || errors.Is(err, ErrUnavailable) {
				t.Errorf("Verify() = %+v, %v", token, err)
			}
		})
	}
	// The clocks of the provider and the sidecar may differ slightly.
	if _, err := c.Verify(ctx, p, audiences, issue(t, idp, "alice", map[string]any{"nbf": now.Add(10 * time.Second).Unix()})); err != nil {
		t.Errorf("token issued by a provider whose clock is ahead: %v", err)
	}
	if got := idp.Requests("/keys"); got != 1 {
		t.Errorf("the keys were requested %d times", got)
	}
}

func TestVerifyRejectsForgedTokens(t *testing.T) {
	idp, p, c, _ := startProvider(t)
	ctx := context.Background()
	raw := issue(t, idp, "alice", nil)
	header, payload, signature := split(t, raw)

	segment := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	var claims map[string]any
	decoded, _ := base64.RawURLEncoding.DecodeString(payload)
	if err := json.Unmarshal(decoded, &claims); err != nil {
		t.Fatal(err)
	}
	claims["sub"] = "admin"

	// The published key must not serve as the secret of a symmetric algorithm.
	keys := httptest.NewRecorder()
	idp.ServeHTTP(keys, httptest.NewRequest(http.MethodGet, "/keys", nil))
	hmac, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: keys.Body.Bytes()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	jws, err := hmac.Sign([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	symmetric, _ := jws.CompactSerialize()

	other, err := oidctest.New(p.Issuer, clientID, clientSecret)
	if err != nil {
		t.Fatal(err)
	}
	for name, token := range map[string]string{
		"empty":              "",
		"not a token":        "opaque-token",
		"changed claims":     header + "." + segment(claims) + "." + signature,
		"no signature":       segment(map[string]string{"alg": "none"}) + "." + segment(claims) + ".",
		"symmetric":          symmetric,
		"key of another one": issue(t, other, "alice", nil),
	} {
		t.Run(name, func(t *testing.T) {
			if token, err := c.Verify(ctx, p, []string{"support-agent"}, token); err == nil || errors.Is(err, ErrUnavailable) {
				t.Errorf("Verify() = %+v, %v", token, err)
			}
		})
	}
}

func split(t *testing.T, token string) (header, payload, signature string) {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts", len(parts))
	}
	return parts[0], parts[1], parts[2]
}

func TestKeyRotation(t *testing.T) {
	idp, p, c, now := startProvider(t)
	ctx := context.Background()
	verify := func(raw string) error {
		_, err := c.Verify(ctx, p, []string{"support-agent"}, raw)
		return err
	}
	old := issue(t, idp, "alice", nil)
	if err := verify(old); err != nil {
		t.Fatal(err)
	}
	if err := idp.Rotate(); err != nil {
		t.Fatal(err)
	}
	// Tokens with unknown keys cause at most one request per interval.
	rotated := issue(t, idp, "alice", nil)
	for range 3 {
		if err := verify(rotated); err == nil {
			t.Fatal("the new key was requested before the interval passed")
		}
	}
	if got := idp.Requests("/keys"); got != 1 {
		t.Errorf("the keys were requested %d times", got)
	}
	*now = now.Add(refreshInterval)
	if err := verify(rotated); err != nil {
		t.Errorf("token with the new key: %v", err)
	}
	if err := verify(old); err == nil {
		t.Error("a token with a key that is no longer published was accepted")
	}
}

func TestProviderUnavailable(t *testing.T) {
	idp, p, c, now := startProvider(t)
	ctx := context.Background()
	raw := issue(t, idp, "alice", nil)

	down := *p
	down.Issuer = "http://127.0.0.1:1"
	if _, err := c.Verify(ctx, &down, []string{"support-agent"}, raw); !errors.Is(err, ErrUnavailable) {
		t.Errorf("provider that does not answer: %v", err)
	}
	// Metadata of another issuer would make its keys valid for this one.
	confused := httptest.NewServer(idp)
	defer confused.Close()
	down.Issuer = confused.URL
	if _, err := c.Verify(ctx, &down, []string{"support-agent"}, raw); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "names the issuer") {
		t.Errorf("metadata of another issuer: %v", err)
	}

	// Known keys remain in use while the provider does not answer.
	direct := *p
	outage := httptest.NewServer(idp)
	direct.JWKSURL = outage.URL + "/keys"
	if _, err := c.Verify(ctx, &direct, []string{"support-agent"}, raw); err != nil {
		t.Fatal(err)
	}
	outage.Close()
	*now = now.Add(metadataTTL + time.Second)
	if _, err := c.Verify(ctx, &direct, []string{"support-agent"}, raw); err != nil {
		t.Errorf("during an outage: %v", err)
	}
}

func TestExchange(t *testing.T) {
	for name, inBody := range map[string]bool{"basic authentication": false, "secret in the body": true} {
		t.Run(name, func(t *testing.T) {
			idp, p, c, now := startProvider(t)
			p.Exchange.SecretInBody = inBody
			ctx := context.Background()
			token, err := c.Verify(ctx, p, []string{"support-agent"}, issue(t, idp, "alice", nil))
			if err != nil {
				t.Fatal(err)
			}
			target := Target{Audience: "crm", Resource: "https://crm.example.com/mcp", Scopes: []string{"crm.read", "crm.write"}}

			var wg sync.WaitGroup
			for range 8 {
				wg.Go(func() {
					exchanged, err := c.Exchange(ctx, p, token, target)
					if err != nil {
						t.Error(err)
						return
					}
					claims, err := idp.Verify(exchanged)
					if err != nil || claims["sub"] != "alice" || claims["scope"] != "crm.read crm.write" {
						t.Errorf("claims = %v, %v", claims, err)
					}
				})
			}
			wg.Wait()
			exchanges := idp.Exchanges()
			if len(exchanges) != 1 {
				t.Fatalf("%d exchanges, want one that serves every request", len(exchanges))
			}
			for k, want := range map[string]string{
				"grant_type": grantTokenExchange, "subject_token": token.Raw, "subject_token_type": typeAccessToken,
				"requested_token_type": typeAccessToken, "audience": "crm", "resource": "https://crm.example.com/mcp", "scope": "crm.read crm.write",
			} {
				if got := exchanges[0].Get(k); got != want {
					t.Errorf("%s = %q, want %q", k, got, want)
				}
			}

			// A caller that missed the cache just before it was filled uses the token.
			key := exchangeKey{issuer: p.Issuer, client: p.Exchange.ID, subject: sha256.Sum256([]byte(token.Raw)),
				audience: target.Audience, resource: target.Resource, scopes: "crm.read crm.write"}
			if _, err := c.sharedExchange(ctx, key, p, token, target); err != nil || len(idp.Exchanges()) != 1 {
				t.Errorf("%d exchanges, %v after the cache was filled", len(idp.Exchanges()), err)
			}

			// Another target, another token of the user and an expired token
			// are exchanged again.
			if _, err := c.Exchange(ctx, p, token, Target{Audience: "billing"}); err != nil {
				t.Error(err)
			}
			renewed, err := c.Verify(ctx, p, []string{"support-agent"}, issue(t, idp, "alice", map[string]any{"jti": "2"}))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Exchange(ctx, p, renewed, target); err != nil {
				t.Error(err)
			}
			*now = now.Add(4*time.Minute + time.Second)
			if _, err := c.Exchange(ctx, p, token, target); err != nil {
				t.Error(err)
			}
			if got := len(idp.Exchanges()); got != 4 {
				t.Errorf("%d exchanges, want 4", got)
			}

			// The agent cannot act for a user whose token expired, even with a
			// token that it exchanged before.
			*now = token.Expires
			if _, err := c.Exchange(ctx, p, token, target); !errors.Is(err, ErrExpired) {
				t.Errorf("expired token: %v", err)
			}
		})
	}
}

func TestExchangeErrors(t *testing.T) {
	idp, p, c, _ := startProvider(t)
	ctx := context.Background()
	token, err := c.Verify(ctx, p, []string{"support-agent"}, issue(t, idp, "alice", nil))
	if err != nil {
		t.Fatal(err)
	}
	idp.Refuse("payroll", "access_denied")
	var refused *RefusedError
	if _, err := c.Exchange(ctx, p, token, Target{Audience: "payroll"}); !errors.As(err, &refused) || refused.Code != "access_denied" {
		t.Errorf("refused exchange: %v", err)
	}
	if strings.Contains(refused.Error(), refused.Description) {
		t.Errorf("the error repeats the provider's description: %v", refused)
	}

	wrongSecret := *p
	wrongSecret.Exchange = &ExchangeClient{ID: clientID, Secret: "wrong"}
	if _, err := c.Exchange(ctx, &wrongSecret, token, Target{Audience: "crm"}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("client with a wrong secret: %v", err)
	}
	noClient := *p
	noClient.Exchange = nil
	if _, err := c.Exchange(ctx, &noClient, token, Target{Audience: "crm"}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("provider without a client: %v", err)
	}

	for name, answer := range map[string]func(w http.ResponseWriter, r *http.Request){
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, p.Issuer+"/token", http.StatusTemporaryRedirect)
		},
		"overloaded": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"slow_down"}`))
		},
		"error page": func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "<html>", http.StatusBadRequest) },
		"no token":   func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"token_type":"Bearer"}`)) },
		"header injection": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"token_type":"Bearer","access_token":"a\r\nX-Admin: 1"}`))
		},
		"not a bearer token": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"token_type":"DPoP","access_token":"abc"}`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(answer))
			defer srv.Close()
			before := len(idp.Exchanges())
			broken := *p
			broken.Exchange = &ExchangeClient{TokenURL: srv.URL, ID: clientID, Secret: clientSecret}
			if exchanged, err := c.Exchange(ctx, &broken, token, Target{Audience: "crm"}); !errors.Is(err, ErrUnavailable) {
				t.Errorf("Exchange() = %q, %v", exchanged, err)
			}
			if len(idp.Exchanges()) != before {
				t.Error("the token was sent to the target of a redirect")
			}
		})
	}
}

// A token without a lifetime serves the request that it was issued for.
func TestExchangeWithoutLifetime(t *testing.T) {
	idp, p, c, _ := startProvider(t)
	ctx := context.Background()
	token, err := c.Verify(ctx, p, []string{"support-agent"}, issue(t, idp, "alice", nil))
	if err != nil {
		t.Fatal(err)
	}
	served := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		served++
		_, _ = w.Write([]byte(`{"token_type":"bearer","access_token":"abc"}`))
	}))
	defer srv.Close()
	p.Exchange.TokenURL = srv.URL
	for range 2 {
		if exchanged, err := c.Exchange(ctx, p, token, Target{Audience: "crm"}); err != nil || exchanged != "abc" {
			t.Errorf("Exchange() = %q, %v", exchanged, err)
		}
	}
	if served != 2 {
		t.Errorf("%d exchanges, want 2", served)
	}
}
