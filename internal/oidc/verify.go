package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
)

const (
	// maxSubject is the maximum length of sub claims, as defined by OpenID
	// Connect.
	maxSubject = 255
	maxName    = 256
	maxGroups  = 1000
)

// algorithms are the accepted signature algorithms. Symmetric algorithms are
// excluded: they would make the published keys secrets.
var algorithms = []jose.SignatureAlgorithm{
	jose.RS256, jose.RS384, jose.RS512, jose.PS256, jose.PS384, jose.PS512,
	jose.ES256, jose.ES384, jose.ES512, jose.EdDSA,
}

// errUnknownKey reports a token signed with a key that the provider does not
// publish.
var errUnknownKey = errors.New("the token is signed with an unknown key")

// providerState holds the metadata and keys of a provider.
type providerState struct {
	metadata  *metadata
	keys      []jose.JSONWebKey
	fetched   time.Time
	attempted time.Time
}

// Verify checks that the provider issued a token for one of the audiences and
// that it is valid now, and returns it with its user. The error wraps
// ErrUnavailable if the token could not be checked.
func (c *Client) Verify(ctx context.Context, p *Provider, audiences []string, raw string) (*Token, error) {
	jws, err := jose.ParseSignedCompact(raw, algorithms)
	if err != nil {
		// The error of the library may repeat parts of the token.
		return nil, errors.New("the token is not a JSON Web Token with a supported signature algorithm")
	}
	st, err := c.state(ctx, p, false)
	if err != nil {
		return nil, err
	}
	payload, err := verifySignature(jws, st.keys)
	if errors.Is(err, errUnknownKey) {
		// The provider may have started to use a new key.
		if st, err = c.state(ctx, p, true); err != nil {
			return nil, err
		}
		payload, err = verifySignature(jws, st.keys)
	}
	if err != nil {
		return nil, err
	}
	return c.checkClaims(p, audiences, raw, payload)
}

// verifySignature returns the payload of a token signed with one of the keys. A
// token that names no key may be signed with any of them.
func verifySignature(jws *jose.JSONWebSignature, keys []jose.JSONWebKey) ([]byte, error) {
	header := jws.Signatures[0].Header
	err := errUnknownKey
	for i := range keys {
		k := &keys[i]
		if header.KeyID != "" && k.KeyID != header.KeyID || k.Algorithm != "" && k.Algorithm != header.Algorithm {
			continue
		}
		payload, verr := jws.Verify(k.Key)
		if verr == nil {
			return payload, nil
		}
		if header.KeyID != "" {
			err = errors.New("the signature of the token is not valid")
		}
	}
	return nil, err
}

// claims are the registered claims that the client checks.
type claims struct {
	Issuer       string          `json:"iss"`
	Subject      string          `json:"sub"`
	Audience     stringList      `json:"aud"`
	Expiry       *float64        `json:"exp"`
	NotBefore    *float64        `json:"nbf"`
	Confirmation json.RawMessage `json:"cnf"`
}

// stringList is a claim that is a string or a list of strings.
type stringList []string

func (l *stringList) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*l = stringList{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*l = many
	return nil
}

func (c *Client) checkClaims(p *Provider, audiences []string, raw string, payload []byte) (*Token, error) {
	var std claims
	if err := json.Unmarshal(payload, &std); err != nil {
		return nil, errors.New("the claims of the token are not valid")
	}
	now := c.now()
	switch {
	case std.Issuer != p.Issuer:
		return nil, errors.New("the token was issued by another issuer")
	case !slices.ContainsFunc(audiences, func(a string) bool { return slices.Contains(std.Audience, a) }):
		return nil, errors.New("the token was not issued for the agent")
	case std.Expiry == nil:
		return nil, errors.New("the token does not expire")
	case !now.Before(numericDate(*std.Expiry).Add(clockSkew)):
		return nil, errors.New("the token has expired")
	case std.NotBefore != nil && now.Add(clockSkew).Before(numericDate(*std.NotBefore)):
		return nil, errors.New("the token is not valid yet")
	case len(std.Confirmation) > 0 && string(std.Confirmation) != "null":
		// Whoever presents such a token must prove that it holds a key, which
		// the client cannot check.
		return nil, errors.New("the token is bound to a key of its holder, which is not supported")
	case !validSubject(std.Subject):
		return nil, fmt.Errorf("the token does not name its subject in at most %d printable characters", maxSubject)
	}
	t := &Token{User: User{Issuer: std.Issuer, Subject: std.Subject}, Raw: raw, Expires: numericDate(*std.Expiry)}

	var all map[string]json.RawMessage
	if err := json.Unmarshal(payload, &all); err != nil {
		return nil, errors.New("the claims of the token are not valid")
	}
	if v, ok := all[p.UsernameClaim]; ok && p.UsernameClaim != "" {
		if json.Unmarshal(v, &t.User.Name) != nil || len(t.User.Name) > maxName {
			return nil, fmt.Errorf("the %s claim of the token is not a string of at most %d bytes", p.UsernameClaim, maxName)
		}
	}
	if v, ok := all[p.GroupsClaim]; ok && p.GroupsClaim != "" {
		var groups stringList
		if json.Unmarshal(v, &groups) != nil || len(groups) > maxGroups {
			return nil, fmt.Errorf("the %s claim of the token is not a list of at most %d strings", p.GroupsClaim, maxGroups)
		}
		t.User.Groups = groups
	}
	return t, nil
}

func numericDate(v float64) time.Time { return time.Unix(int64(v), 0) }

// validSubject reports whether a subject can be passed on in a header.
func validSubject(s string) bool {
	return s != "" && len(s) <= maxSubject && strings.TrimSpace(s) == s &&
		!strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r > '~' })
}

// state returns the keys and metadata of a provider, and requests them if they
// are old or refresh is set. If the provider does not answer, the last ones
// remain in use.
func (c *Client) state(ctx context.Context, p *Provider, refresh bool) (*providerState, error) {
	key := providerKey{p.Issuer, p.JWKSURL}
	now := c.now()
	c.mu.Lock()
	st := c.providers[key]
	c.mu.Unlock()
	if st != nil {
		due := refresh || now.Sub(st.fetched) > metadataTTL
		if !due || now.Sub(st.attempted) < refreshInterval {
			return st, nil
		}
	}
	v, err, _ := c.group.Do(fmt.Sprintf("keys %q", []any{key}), func() (any, error) {
		// The request serves other callers too, and must not end with this one.
		next, err := c.fetch(context.WithoutCancel(ctx), p)
		switch {
		case err == nil:
			next.fetched = now
		case st == nil:
			return nil, err
		default:
			next = &providerState{metadata: st.metadata, keys: st.keys, fetched: st.fetched}
		}
		next.attempted = now
		c.mu.Lock()
		defer c.mu.Unlock()
		if _, ok := c.providers[key]; !ok && len(c.providers) >= maxProviders {
			clear(c.providers)
		}
		c.providers[key] = next
		return next, nil
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return v.(*providerState), nil
}

func (c *Client) fetch(ctx context.Context, p *Provider) (*providerState, error) {
	st := &providerState{}
	jwksURL := p.JWKSURL
	if jwksURL == "" {
		m, err := c.discover(ctx, p.Issuer)
		if err != nil {
			return nil, err
		}
		st.metadata, jwksURL = m, m.JWKSURI
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := c.getJSON(ctx, jwksURL, &set); err != nil {
		return nil, fmt.Errorf("reading the provider's keys: %w", err)
	}
	for _, raw := range set.Keys {
		// Keys of unknown types and for other uses are ignored.
		var k jose.JSONWebKey
		if err := k.UnmarshalJSON(raw); err != nil || !k.Valid() || !k.IsPublic() || k.Use == "enc" {
			continue
		}
		st.keys = append(st.keys, k)
	}
	if len(st.keys) == 0 {
		return nil, errors.New("the provider publishes no usable keys")
	}
	return st, nil
}
