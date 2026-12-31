// Package oidc authenticates users by the tokens that an OpenID Connect provider
// issued to them, and exchanges these tokens for ones that are limited to
// another service, as defined by RFC 8693.
package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	requestTimeout = 10 * time.Second
	// metadataTTL is the age at which the metadata and the keys of a provider
	// are requested again, so that keys that are no longer published stop being
	// accepted.
	metadataTTL = 10 * time.Minute
	// refreshInterval is the minimum time between requests for the keys, which
	// tokens signed with unknown keys cause.
	refreshInterval = 10 * time.Second
	// clockSkew is the tolerated difference to the clock of the provider.
	clockSkew = 30 * time.Second
	// maxResponse bounds the responses of providers.
	maxResponse = 1 << 20
	// maxProviders bounds the providers whose keys are kept. A sidecar uses one,
	// and others only after a change of the configuration.
	maxProviders = 16
)

// ErrUnavailable reports that the provider could not be used, as opposed to a
// token that it does not accept.
var ErrUnavailable = errors.New("the identity provider is not available")

// Provider is an OpenID Connect provider.
type Provider struct {
	// Issuer is the iss claim of the provider's tokens and the base URL of its
	// metadata.
	Issuer string
	// JWKSURL overrides the jwks_uri of the metadata.
	JWKSURL string
	// UsernameClaim and GroupsClaim name the claims that describe a user, if
	// set.
	UsernameClaim string
	GroupsClaim   string
	// Exchange is the client that exchanges tokens, or nil if the provider does
	// not.
	Exchange *ExchangeClient
}

// ExchangeClient is the OAuth client that exchanges tokens.
type ExchangeClient struct {
	// TokenURL overrides the token_endpoint of the metadata.
	TokenURL string
	ID       string
	Secret   string
	// SecretInBody sends the ID and the secret in the body of requests instead
	// of with HTTP Basic authentication.
	SecretInBody bool
}

// User is an authenticated user.
type User struct {
	// Issuer and Subject identify the user.
	Issuer  string
	Subject string
	// Name is a name for display, if the provider's configuration names a claim
	// for it.
	Name   string
	Groups []string
}

// Is reports whether u and o are the same user.
func (u *User) Is(o *User) bool {
	if u == nil || o == nil {
		return u == o
	}
	return u.Issuer == o.Issuer && u.Subject == o.Subject
}

// Token is a verified token of a user.
type Token struct {
	User    User
	Raw     string
	Expires time.Time
}

// Client verifies and exchanges tokens. It is safe for concurrent use.
type Client struct {
	http *http.Client
	now  func() time.Time

	group     singleflight.Group
	mu        sync.Mutex
	providers map[providerKey]*providerState
	exchanged map[exchangeKey]cachedToken
}

// providerKey identifies what is cached for a provider: its keys and metadata.
type providerKey struct {
	issuer, jwksURL string
}

// NewClient returns a client that sends requests with the transport, or with a
// clone of http.DefaultTransport if it is nil.
func NewClient(transport http.RoundTripper) *Client {
	if transport == nil {
		transport = http.DefaultTransport.(*http.Transport).Clone()
	}
	return &Client{
		http: &http.Client{
			Transport: transport,
			Timeout:   requestTimeout,
			// Requests carry tokens and the client's secret, which must reach
			// the configured URLs only.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now:       time.Now,
		providers: map[providerKey]*providerState{},
		exchanged: map[exchangeKey]cachedToken{},
	}
}

// metadata is the part of a provider's metadata that the client uses.
type metadata struct {
	Issuer        string `json:"issuer"`
	JWKSURI       string `json:"jwks_uri"`
	TokenEndpoint string `json:"token_endpoint"`
}

// discover returns the metadata of a provider.
func (c *Client) discover(ctx context.Context, issuer string) (*metadata, error) {
	var m metadata
	if err := c.getJSON(ctx, strings.TrimSuffix(issuer, "/")+"/.well-known/openid-configuration", &m); err != nil {
		return nil, fmt.Errorf("reading the provider's metadata: %w", err)
	}
	// A document for another issuer would make its keys valid for this one.
	if m.Issuer != issuer {
		return nil, fmt.Errorf("the provider's metadata names the issuer %q instead of %q", m.Issuer, issuer)
	}
	return &m, nil
}

func (c *Client) getJSON(ctx context.Context, rawURL string, v any) error {
	if err := checkURL(rawURL); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s responded %s", rawURL, resp.Status)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("invalid response of %s: %w", rawURL, err)
	}
	return nil
}

func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid URL %q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("invalid URL %q: an http or https URL with a host is required", raw)
	}
	return nil
}
