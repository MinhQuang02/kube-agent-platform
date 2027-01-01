package oidc

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	grantTokenExchange = "urn:ietf:params:oauth:grant-type:token-exchange"
	typeAccessToken    = "urn:ietf:params:oauth:token-type:access_token"
	// maxExchanged bounds the cache, which holds a token per user token and
	// target.
	maxExchanged = 4096
	// refreshMargin is the remaining lifetime below which a cached token is
	// replaced, so that it does not expire in flight.
	refreshMargin = time.Minute
	// maxLifetime bounds how long a token is cached.
	maxLifetime = 24 * time.Hour
)

// Target is the service that a token is requested for.
type Target struct {
	Audience string
	Resource string
	Scopes   []string
}

// RefusedError reports that the provider refused to issue a token for a user.
type RefusedError struct {
	// Code is the OAuth error code, such as access_denied.
	Code string
	// Description explains the error to operators. It may repeat contents of the
	// request, and must not be passed on to agents.
	Description string
}

func (e *RefusedError) Error() string {
	return "the identity provider refused to issue a token: " + e.Code
}

// ErrExpired reports that the token of the user expired, so that the agent can
// no longer act for the user.
var ErrExpired = errors.New("the token of the user has expired")

// exchangeKey identifies an exchanged token. The user's token is hashed, which
// keeps the key small.
type exchangeKey struct {
	issuer, tokenURL, client   string
	subject                    [sha256.Size]byte
	audience, resource, scopes string
}

type cachedToken struct {
	token string
	// usable is until when the token is handed out.
	usable time.Time
}

// Exchange returns a token with which the bearer acts for the user of a token
// at the target. The error is a RefusedError if the provider does not permit
// it, ErrExpired if the user's token expired, and wraps ErrUnavailable if the
// provider could not be used.
func (c *Client) Exchange(ctx context.Context, p *Provider, t *Token, target Target) (string, error) {
	if p.Exchange == nil {
		return "", fmt.Errorf("%w: it is not configured to exchange tokens", ErrUnavailable)
	}
	if !c.now().Before(t.Expires) {
		return "", ErrExpired
	}
	key := exchangeKey{issuer: p.Issuer, tokenURL: p.Exchange.TokenURL, client: p.Exchange.ID, subject: sha256.Sum256([]byte(t.Raw)),
		audience: target.Audience, resource: target.Resource, scopes: strings.Join(target.Scopes, " ")}
	if token, ok := c.exchangedToken(key); ok {
		return token, nil
	}
	return c.sharedExchange(ctx, key, p, t, target)
}

// exchangedToken returns a cached token that is still handed out.
func (c *Client) exchangedToken(key exchangeKey) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cached, ok := c.exchanged[key]
	return cached.token, ok && c.now().Before(cached.usable)
}

// sharedExchange exchanges a token once for concurrent callers.
func (c *Client) sharedExchange(ctx context.Context, key exchangeKey, p *Provider, t *Token, target Target) (string, error) {
	v, err, _ := c.group.Do(fmt.Sprintf("exchange %q %x", []string{key.issuer, key.tokenURL, key.client, key.audience, key.resource, key.scopes}, key.subject), func() (any, error) {
		// Another caller may have finished since this one looked at the cache.
		if token, ok := c.exchangedToken(key); ok {
			return token, nil
		}
		// The request serves other callers too, and must not end with this one.
		issued, err := c.exchange(context.WithoutCancel(ctx), p, t, target)
		if err != nil {
			return nil, err
		}
		c.store(key, issued)
		return issued.token, nil
	})
	if err != nil {
		return "", err
	}
	return v.(string), nil
}

// store caches a token. When the cache is full, it drops the tokens that are no
// longer handed out, then everything if that is not enough.
func (c *Client) store(key exchangeKey, t cachedToken) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if !now.Before(t.usable) {
		return
	}
	if len(c.exchanged) >= maxExchanged {
		for k, v := range c.exchanged {
			if !now.Before(v.usable) {
				delete(c.exchanged, k)
			}
		}
		if len(c.exchanged) >= maxExchanged {
			clear(c.exchanged)
		}
	}
	c.exchanged[key] = t
}

func (c *Client) tokenURL(ctx context.Context, p *Provider) (string, error) {
	if p.Exchange.TokenURL != "" {
		return p.Exchange.TokenURL, nil
	}
	st, err := c.state(ctx, p, false)
	if err != nil {
		return "", err
	}
	m := st.metadata
	if m == nil {
		// The keys are read from a configured URL.
		if m, err = c.discover(ctx, p.Issuer); err != nil {
			return "", fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
	}
	if m.TokenEndpoint == "" {
		return "", fmt.Errorf("%w: its metadata names no token endpoint", ErrUnavailable)
	}
	return m.TokenEndpoint, nil
}

func (c *Client) exchange(ctx context.Context, p *Provider, t *Token, target Target) (cachedToken, error) {
	endpoint, err := c.tokenURL(ctx, p)
	if err != nil {
		return cachedToken{}, err
	}
	if err := checkURL(endpoint); err != nil {
		return cachedToken{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	form := url.Values{
		"grant_type":           {grantTokenExchange},
		"subject_token":        {t.Raw},
		"subject_token_type":   {typeAccessToken},
		"requested_token_type": {typeAccessToken},
	}
	if target.Audience != "" {
		form.Set("audience", target.Audience)
	}
	if target.Resource != "" {
		form.Set("resource", target.Resource)
	}
	if len(target.Scopes) > 0 {
		form.Set("scope", strings.Join(target.Scopes, " "))
	}
	if p.Exchange.SecretInBody {
		form.Set("client_id", p.Exchange.ID)
		form.Set("client_secret", p.Exchange.Secret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return cachedToken{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if !p.Exchange.SecretInBody {
		// RFC 6749 requires the form encoding of both values.
		req.SetBasicAuth(url.QueryEscape(p.Exchange.ID), url.QueryEscape(p.Exchange.Secret))
	}
	requested := c.now()
	resp, err := c.http.Do(req)
	if err != nil {
		return cachedToken{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return cachedToken{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if resp.StatusCode != http.StatusOK {
		return cachedToken{}, exchangeError(resp, data)
	}
	var out struct {
		AccessToken string  `json:"access_token"`
		TokenType   string  `json:"token_type"`
		ExpiresIn   float64 `json:"expires_in"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return cachedToken{}, fmt.Errorf("%w: its response is not valid JSON", ErrUnavailable)
	}
	switch {
	case !validToken(out.AccessToken):
		return cachedToken{}, fmt.Errorf("%w: its response has no usable token", ErrUnavailable)
	case !strings.EqualFold(out.TokenType, "Bearer"):
		return cachedToken{}, fmt.Errorf("%w: it issued a token of the unsupported type %q", ErrUnavailable, out.TokenType)
	}
	issued := cachedToken{token: out.AccessToken}
	if out.ExpiresIn > 0 {
		// Without a lifetime, the token serves this request only.
		lifetime := time.Duration(min(out.ExpiresIn, maxLifetime.Seconds())) * time.Second
		issued.usable = requested.Add(lifetime - min(refreshMargin, lifetime/4))
		if issued.usable.After(t.Expires) {
			issued.usable = t.Expires
		}
	}
	return issued, nil
}

// exchangeError tells the refusal to issue a token for a user from errors that
// requests for every user would cause.
func exchangeError(resp *http.Response, body []byte) error {
	var e struct {
		Code        string `json:"error"`
		Description string `json:"error_description"`
	}
	if json.Unmarshal(body, &e) != nil || !validErrorCode(e.Code) {
		return fmt.Errorf("%w: its token endpoint responded %s", ErrUnavailable, resp.Status)
	}
	switch e.Code {
	case "invalid_client", "unauthorized_client", "unsupported_grant_type", "server_error", "temporarily_unavailable":
		return fmt.Errorf("%w: %s: %s", ErrUnavailable, e.Code, e.Description)
	}
	if resp.StatusCode >= http.StatusInternalServerError || resp.StatusCode == http.StatusTooManyRequests {
		return fmt.Errorf("%w: its token endpoint responded %s: %s: %s", ErrUnavailable, resp.Status, e.Code, e.Description)
	}
	return &RefusedError{Code: e.Code, Description: e.Description}
}

func validErrorCode(s string) bool {
	return s != "" && len(s) <= 64 && !strings.ContainsFunc(s, func(r rune) bool {
		return r != '_' && r != '-' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	})
}

// validToken reports whether a token can be sent in a header.
func validToken(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' })
}
