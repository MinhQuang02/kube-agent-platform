package sidecar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/proxy"
	"github.com/MinhQuang02/kube-agent-platform/internal/identity"
)

// JWKSPath is the path of the server's public identity keys.
const JWKSPath = "/.well-known/jwks.json"

const (
	// keySetTTL is the age at which the key set is requested again, so that
	// keys that are no longer published stop being accepted.
	keySetTTL = 10 * time.Minute
	// keySetRetryInterval is the minimum time between requests for the key set,
	// which tokens with unknown keys cause.
	keySetRetryInterval = 10 * time.Second
	// clockSkew is the tolerated difference to the clock of the server.
	clockSkew = 30 * time.Second
)

// CallerVerifier verifies the identity tokens of calling agents with the public
// keys of the server.
type CallerVerifier struct {
	url    string
	client *http.Client
	now    func() time.Time

	group     singleflight.Group
	mu        sync.Mutex
	keys      identity.JWKS
	fetched   time.Time
	attempted time.Time
}

// NewCallerVerifier creates a verifier that reads the keys of the server at
// serverURL.
func NewCallerVerifier(serverURL string, ca []byte) (*CallerVerifier, error) {
	c, err := newServerClient(serverURL, ca, 10*time.Second)
	if err != nil {
		return nil, err
	}
	return &CallerVerifier{url: strings.TrimSuffix(serverURL, "/") + JWKSPath, client: c, now: time.Now}, nil
}

// Verify returns the claims of a token issued for the audience.
func (v *CallerVerifier) Verify(ctx context.Context, token, audience string) (*identity.Claims, error) {
	keys, err := v.keySet(ctx, false)
	if err != nil {
		return nil, err
	}
	claims, err := v.verify(token, keys, audience)
	if errors.Is(err, identity.ErrUnknownKey) {
		// The server may have started to use a new key.
		if keys, err = v.keySet(ctx, true); err != nil {
			return nil, err
		}
		claims, err = v.verify(token, keys, audience)
	}
	return claims, err
}

func (v *CallerVerifier) verify(token string, keys identity.JWKS, audience string) (*identity.Claims, error) {
	now := v.now()
	var claims *identity.Claims
	var err error
	for _, skew := range []time.Duration{0, clockSkew, -clockSkew} {
		if claims, err = identity.Verify(token, keys, audience, now.Add(skew)); !errors.Is(err, identity.ErrExpired) {
			break
		}
	}
	return claims, err
}

// keySet returns the key set, and requests it if it is old or refresh is set.
// If the server does not answer, the last key set remains in use.
func (v *CallerVerifier) keySet(ctx context.Context, refresh bool) (identity.JWKS, error) {
	now := v.now()
	v.mu.Lock()
	keys, known := v.keys, !v.fetched.IsZero()
	due := !known || refresh || now.Sub(v.fetched) > keySetTTL
	if known && now.Sub(v.attempted) < keySetRetryInterval {
		due = false
	}
	v.mu.Unlock()
	if !due {
		return keys, nil
	}
	result, err, _ := v.group.Do("", func() (any, error) {
		// The request serves other callers too, and must not end with this one.
		keys, err := v.fetch(context.WithoutCancel(ctx))
		v.mu.Lock()
		defer v.mu.Unlock()
		v.attempted = now
		if err != nil {
			return v.keys, err
		}
		v.keys, v.fetched = keys, now
		return keys, nil
	})
	if err != nil && !known {
		return identity.JWKS{}, fmt.Errorf("%w: %w", proxy.ErrVerification, err)
	}
	return result.(identity.JWKS), nil
}

func (v *CallerVerifier) fetch(ctx context.Context) (identity.JWKS, error) {
	var keys identity.JWKS
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.url, nil)
	if err != nil {
		return keys, err
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return keys, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return keys, err
	}
	if resp.StatusCode != http.StatusOK {
		return keys, fmt.Errorf("server responded %s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	if err := json.Unmarshal(data, &keys); err != nil {
		return keys, fmt.Errorf("invalid key set: %w", err)
	}
	return keys, nil
}
