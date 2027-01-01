package sidecar

import (
	"bytes"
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

	"github.com/MinhQuang02/kube-agent-platform/internal/identity"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// TokensPath is the path of the server's identity token endpoint.
const TokensPath = "/v1/sidecar/tokens"

const (
	// tokenRefreshMargin is the remaining lifetime below which a cached token
	// is replaced, so that tool servers never receive a token that expires in
	// flight.
	tokenRefreshMargin = time.Minute
	// maxCachedTokens bounds the cache, which holds a token per tool server
	// and run.
	maxCachedTokens = 4096
)

// TokenClient obtains the identity tokens that the sidecar presents to tool
// servers and to the sidecars of other agents, and caches them per recipient
// and run.
type TokenClient struct {
	server *Server
	client *http.Client
	now    func() time.Time

	group singleflight.Group
	mu    sync.Mutex
	cache map[tokenKey]cachedToken
}

// tokenKey identifies a token. The depth is 0 for tool servers.
type tokenKey struct {
	recipient, run string
	depth          int
	root           identity.RunRef
}

type tokenRequest struct {
	ToolServer string               `json:"toolServer,omitempty"`
	Agent      *agentName           `json:"agent,omitempty"`
	Run        string               `json:"run,omitempty"`
	Delegation *identity.Delegation `json:"delegation,omitempty"`
}

type agentName struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type cachedToken struct {
	token   string
	expires time.Time
}

// NewTokenClient creates a client of the server.
func NewTokenClient(server *Server) *TokenClient {
	return &TokenClient{server: server, client: server.client(10 * time.Second), now: time.Now, cache: map[tokenKey]cachedToken{}}
}

// Token returns an identity token for a tool server and a run, which is empty
// for requests outside any run.
func (c *TokenClient) Token(ctx context.Context, server, run string) (string, error) {
	return c.token(ctx, tokenKey{recipient: server, run: run}, tokenRequest{ToolServer: server, Run: run})
}

// AgentToken returns an identity token for a call to another agent. The run is
// empty for requests outside any run.
func (c *TokenClient) AgentToken(ctx context.Context, peer policy.AgentRef, run string, d identity.Delegation) (string, error) {
	key := tokenKey{recipient: peer.String(), run: run, depth: d.Depth}
	if d.Root != nil {
		key.root = *d.Root
	}
	return c.token(ctx, key, tokenRequest{Agent: &agentName{peer.Namespace, peer.Name}, Run: run, Delegation: &d})
}

func (c *TokenClient) token(ctx context.Context, key tokenKey, request tokenRequest) (string, error) {
	if token, ok := c.cached(key); ok {
		return token, nil
	}
	return c.sharedFetch(ctx, key, request)
}

// cached returns a cached token that does not have to be replaced yet.
func (c *TokenClient) cached(key tokenKey) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.cache[key]
	return t.token, ok && t.expires.Sub(c.now()) > tokenRefreshMargin
}

// sharedFetch requests a token once for concurrent callers.
func (c *TokenClient) sharedFetch(ctx context.Context, key tokenKey, request tokenRequest) (string, error) {
	v, err, _ := c.group.Do(fmt.Sprintf("%q", []any{key}), func() (any, error) {
		// Another caller may have finished since this one looked at the cache.
		if token, ok := c.cached(key); ok {
			return token, nil
		}
		// The request serves other callers too, and must not end with this one.
		t, err := c.fetch(context.WithoutCancel(ctx), request)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		c.store(key, t)
		c.mu.Unlock()
		return t.token, nil
	})
	if err != nil {
		return "", err
	}
	return v.(string), nil
}

// store caches a token. When the cache is full, it drops the tokens that
// would be replaced anyway, then everything if that is not enough.
func (c *TokenClient) store(key tokenKey, t cachedToken) {
	if len(c.cache) >= maxCachedTokens {
		now := c.now()
		for k, v := range c.cache {
			if v.expires.Sub(now) <= tokenRefreshMargin {
				delete(c.cache, k)
			}
		}
		if len(c.cache) >= maxCachedTokens {
			clear(c.cache)
		}
	}
	c.cache[key] = t
}

func (c *TokenClient) fetch(ctx context.Context, request tokenRequest) (cachedToken, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return cachedToken{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.server.url+TokensPath, bytes.NewReader(body))
	if err != nil {
		return cachedToken{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := c.server.authorize(req); err != nil {
		return cachedToken{}, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return cachedToken{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return cachedToken{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return cachedToken{}, fmt.Errorf("server responded %s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expiresAt"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return cachedToken{}, fmt.Errorf("invalid token response: %w", err)
	}
	if out.Token == "" {
		return cachedToken{}, errors.New("invalid token response: no token")
	}
	return cachedToken{token: out.Token, expires: out.ExpiresAt}, nil
}
