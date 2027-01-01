package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Extra keys that bound service account tokens carry about their pod.
const (
	extraPodName = "authentication.kubernetes.io/pod-name"
	extraPodUID  = "authentication.kubernetes.io/pod-uid"
	extraNode    = "authentication.kubernetes.io/node-name"
)

// Caller identifies the pod that sent a request.
type Caller struct {
	Namespace      string
	ServiceAccount string
	PodName        string
	PodUID         string
	// NodeName is the node of the pod, if the token carries it.
	NodeName string
	// Revision is the revision of the agent that the pod runs, if the agent
	// has revisions. It is known once a PodVerifier verified the pod.
	Revision string
}

// ErrUnauthenticated is returned for missing, invalid or unsuitable tokens.
var ErrUnauthenticated = errors.New("unauthenticated")

// Authenticator identifies the caller of a request from its bearer token.
type Authenticator interface {
	Authenticate(ctx context.Context, token string) (*Caller, error)
}

// TokenReviewer creates the TokenReview API resource.
type TokenReviewer interface {
	Create(ctx context.Context, review *authenticationv1.TokenReview, opts metav1.CreateOptions) (*authenticationv1.TokenReview, error)
}

// TokenReviewAuthenticator authenticates projected service account tokens
// with the TokenReview API. Tokens must be issued for its audience and bound to
// a pod. Results are cached for a short time, which bounds the delay with
// which a revoked token is rejected.
type TokenReviewAuthenticator struct {
	Reviews  TokenReviewer
	Audience string
	TTL      time.Duration
	now      func() time.Time

	reviews singleflight.Group
	mu      sync.Mutex
	cache   map[[sha256.Size]byte]cachedCaller
}

type cachedCaller struct {
	caller  Caller
	expires time.Time
}

const maxCachedTokens = 10000

// Authenticate implements Authenticator.
func (a *TokenReviewAuthenticator) Authenticate(ctx context.Context, token string) (*Caller, error) {
	if token == "" {
		return nil, fmt.Errorf("%w: no bearer token", ErrUnauthenticated)
	}
	now := time.Now
	if a.now != nil {
		now = a.now
	}
	key := sha256.Sum256([]byte(token))
	a.mu.Lock()
	if c, ok := a.cache[key]; ok && now().Before(c.expires) {
		a.mu.Unlock()
		caller := c.caller
		return &caller, nil
	}
	a.mu.Unlock()

	review, err := shared(ctx, &a.reviews, string(key[:]), func(ctx context.Context) (*authenticationv1.TokenReview, error) {
		return a.Reviews.Create(ctx, &authenticationv1.TokenReview{
			Spec: authenticationv1.TokenReviewSpec{Token: token, Audiences: []string{a.Audience}},
		}, metav1.CreateOptions{})
	})
	if err != nil {
		return nil, fmt.Errorf("reviewing token: %w", err)
	}
	caller, err := callerFromReview(review, a.Audience)
	if err != nil {
		return nil, err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cache == nil {
		a.cache = map[[sha256.Size]byte]cachedCaller{}
	}
	if len(a.cache) >= maxCachedTokens {
		a.evict(now())
	}
	ttl := a.TTL
	if ttl <= 0 {
		ttl = time.Minute
	}
	a.cache[key] = cachedCaller{caller: *caller, expires: now().Add(ttl)}
	return caller, nil
}

// evict removes expired callers from the cache, or any if none expired.
func (a *TokenReviewAuthenticator) evict(now time.Time) {
	maps.DeleteFunc(a.cache, func(_ [sha256.Size]byte, c cachedCaller) bool { return !now.Before(c.expires) })
	for key := range a.cache {
		if len(a.cache) < maxCachedTokens {
			return
		}
		delete(a.cache, key)
	}
}

func callerFromReview(review *authenticationv1.TokenReview, audience string) (*Caller, error) {
	st := review.Status
	if !st.Authenticated {
		reason := st.Error
		if reason == "" {
			reason = "token rejected"
		}
		return nil, fmt.Errorf("%w: %s", ErrUnauthenticated, reason)
	}
	if !slices.Contains(st.Audiences, audience) {
		return nil, fmt.Errorf("%w: token is not issued for audience %q", ErrUnauthenticated, audience)
	}
	parts := strings.Split(st.User.Username, ":")
	if len(parts) != 4 || parts[0] != "system" || parts[1] != "serviceaccount" {
		return nil, fmt.Errorf("%w: %q is not a service account", ErrUnauthenticated, st.User.Username)
	}
	pod, uid := first(st.User.Extra[extraPodName]), first(st.User.Extra[extraPodUID])
	if pod == "" || uid == "" {
		return nil, fmt.Errorf("%w: token is not bound to a pod", ErrUnauthenticated)
	}
	return &Caller{Namespace: parts[2], ServiceAccount: parts[3], PodName: pod, PodUID: uid,
		NodeName: first(st.User.Extra[extraNode])}, nil
}

func first(v authenticationv1.ExtraValue) string {
	if len(v) == 0 {
		return ""
	}
	return v[0]
}
