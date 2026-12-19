package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// User is an authenticated user of the server's API.
type User struct {
	Name   string
	UID    string
	Groups []string
	Extra  map[string]authorizationv1.ExtraValue
}

// UserAuthenticator authenticates bearer tokens accepted by the Kubernetes API
// server, such as those kubectl uses, with the TokenReview API. The token is
// only reviewed, never stored or forwarded.
type UserAuthenticator struct {
	Reviews TokenReviewer
	TTL     time.Duration
	cache   ttlCache[User]
}

// Authenticate returns the user that a token belongs to.
func (a *UserAuthenticator) Authenticate(ctx context.Context, token string) (*User, error) {
	if token == "" {
		return nil, fmt.Errorf("%w: no bearer token", ErrUnauthenticated)
	}
	key := sha256.Sum256([]byte(token))
	if u, ok := a.cache.get(key); ok {
		return &u, nil
	}
	review, err := a.Reviews.Create(ctx, &authenticationv1.TokenReview{Spec: authenticationv1.TokenReviewSpec{Token: token}}, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("reviewing token: %w", err)
	}
	st := review.Status
	if !st.Authenticated {
		reason := st.Error
		if reason == "" {
			reason = "token rejected"
		}
		return nil, fmt.Errorf("%w: %s", ErrUnauthenticated, reason)
	}
	u := User{Name: st.User.Username, UID: st.User.UID, Groups: st.User.Groups}
	if len(st.User.Extra) > 0 {
		u.Extra = make(map[string]authorizationv1.ExtraValue, len(st.User.Extra))
		for k, v := range st.User.Extra {
			u.Extra[k] = authorizationv1.ExtraValue(v)
		}
	}
	a.cache.put(key, u, a.TTL)
	return &u, nil
}

// AccessReviewer creates the SubjectAccessReview API resource.
type AccessReviewer interface {
	Create(ctx context.Context, review *authorizationv1.SubjectAccessReview, opts metav1.CreateOptions) (*authorizationv1.SubjectAccessReview, error)
}

// AccessAuthorizer decides whether users may perform an action with the
// SubjectAccessReview API, so that access is governed by the cluster's RBAC
// configuration. Decisions are cached for a short time.
type AccessAuthorizer struct {
	Reviews AccessReviewer
	TTL     time.Duration
	cache   ttlCache[bool]
}

// Allowed reports whether u may perform the action described by attrs.
func (a *AccessAuthorizer) Allowed(ctx context.Context, u *User, attrs authorizationv1.ResourceAttributes) (bool, error) {
	raw, err := json.Marshal(struct {
		User  *User
		Attrs authorizationv1.ResourceAttributes
	}{u, attrs})
	if err != nil {
		return false, err
	}
	key := sha256.Sum256(raw)
	if allowed, ok := a.cache.get(key); ok {
		return allowed, nil
	}
	review, err := a.Reviews.Create(ctx, &authorizationv1.SubjectAccessReview{Spec: authorizationv1.SubjectAccessReviewSpec{
		ResourceAttributes: &attrs,
		User:               u.Name,
		UID:                u.UID,
		Groups:             u.Groups,
		Extra:              u.Extra,
	}}, metav1.CreateOptions{})
	if err != nil {
		return false, fmt.Errorf("reviewing access: %w", err)
	}
	allowed := review.Status.Allowed && !review.Status.Denied
	ttl := a.TTL
	if ttl <= 0 {
		ttl = 10 * time.Second
	}
	a.cache.put(key, allowed, ttl)
	return allowed, nil
}

// ttlCache is a bounded cache of values keyed by hashes, whose entries expire.
type ttlCache[T any] struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]ttlEntry[T]
}

type ttlEntry[T any] struct {
	value   T
	expires time.Time
}

func (c *ttlCache[T]) get(key [sha256.Size]byte) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || !time.Now().Before(e.expires) {
		var zero T
		return zero, false
	}
	return e.value, true
}

func (c *ttlCache[T]) put(key [sha256.Size]byte, v T, ttl time.Duration) {
	if ttl <= 0 {
		ttl = time.Minute
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil || len(c.entries) >= maxCachedTokens {
		c.entries = map[[sha256.Size]byte]ttlEntry[T]{}
	}
	c.entries[key] = ttlEntry[T]{value: v, expires: time.Now().Add(ttl)}
}
