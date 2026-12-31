package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
	"github.com/MinhQuang02/kube-agent-platform/internal/identity"
	"github.com/MinhQuang02/kube-agent-platform/internal/revision"
)

// +kubebuilder:rbac:groups="",resources=configmaps,resourceNames=kap-identity-jwks,verbs=get

// Paths of the identity token endpoints.
const (
	// TokensPath issues identity tokens to sidecars.
	TokensPath = "/v1/sidecar/tokens"
	// DiscoveryPath and JWKSPath publish the issuer's metadata and keys, so
	// that tool servers can verify identity tokens.
	DiscoveryPath = "/.well-known/openid-configuration"
	JWKSPath      = "/.well-known/jwks.json"
)

// TokenRequestBody is the body of an identity token request.
type TokenRequestBody struct {
	// ToolServer names the ToolServer the token is presented to.
	ToolServer string `json:"toolServer,omitempty"`
	// Agent is the agent the token is presented to, instead of a tool server.
	Agent *AgentName `json:"agent,omitempty"`
	// Run is the run of the request, if it belongs to one.
	Run string `json:"run,omitempty"`
	// Delegation describes the chain of agent calls that a call to an agent
	// belongs to.
	Delegation *identity.Delegation `json:"delegation,omitempty"`
}

// AgentName identifies an agent.
type AgentName struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// TokenResponseBody is the body of an identity token response.
type TokenResponseBody struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// maxRunIDLength bounds the run IDs written into tokens.
const maxRunIDLength = 256

// IdentityKeys reads the identity signing key and the published key set from
// the platform namespace, and caches them for TTL.
type IdentityKeys struct {
	Reader    client.Reader
	Namespace string
	TTL       time.Duration

	mu       sync.Mutex
	signer   *identity.Signer
	jwks     []byte
	loadedAt time.Time
	now      func() time.Time
}

// Signer returns the signer of identity tokens.
func (k *IdentityKeys) Signer(ctx context.Context) (*identity.Signer, error) {
	if err := k.load(ctx); err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.signer, nil
}

// JWKS returns the published key set.
func (k *IdentityKeys) JWKS(ctx context.Context) ([]byte, error) {
	if err := k.load(ctx); err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.jwks, nil
}

func (k *IdentityKeys) load(ctx context.Context) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := time.Now()
	if k.now != nil {
		now = k.now()
	}
	ttl := k.TTL
	if ttl <= 0 {
		ttl = time.Minute
	}
	if k.signer != nil && now.Sub(k.loadedAt) < ttl {
		return nil
	}
	signer, jwks, err := k.read(ctx)
	if err != nil {
		if k.signer != nil {
			// Keep serving the keys read last; the key set includes earlier
			// keys, so tokens remain verifiable.
			return nil
		}
		return err
	}
	k.signer, k.jwks, k.loadedAt = signer, jwks, now
	return nil
}

func (k *IdentityKeys) read(ctx context.Context) (*identity.Signer, []byte, error) {
	secret := &corev1.Secret{}
	if err := k.Reader.Get(ctx, types.NamespacedName{Namespace: k.Namespace, Name: certs.IdentityKeySecretName}, secret); err != nil {
		return nil, nil, fmt.Errorf("reading the identity key: %w", err)
	}
	key, err := certs.ParseIdentityKey(secret.Data[certs.KeyIdentityPrivateKey])
	if err != nil {
		return nil, nil, err
	}
	signer, err := identity.NewSigner(key)
	if err != nil {
		return nil, nil, err
	}
	cm := &corev1.ConfigMap{}
	if err := k.Reader.Get(ctx, types.NamespacedName{Namespace: k.Namespace, Name: certs.IdentityJWKSConfigMapName}, cm); err != nil {
		return nil, nil, fmt.Errorf("reading the identity key set: %w", err)
	}
	set, err := certs.ParseJWKS(cm.Data[certs.KeyJWKS])
	if err != nil {
		return nil, nil, err
	}
	// The controller publishes the key before it is used; a key set without
	// the signing key means that publication is behind, and tokens would not
	// verify.
	published := false
	for _, jwk := range set.Keys {
		published = published || jwk.KeyID == signer.KeyID()
	}
	if !published {
		return nil, nil, errors.New("the identity signing key is not published yet")
	}
	jwks, err := json.Marshal(set)
	if err != nil {
		return nil, nil, err
	}
	return signer, jwks, nil
}

// TokensHandler issues identity tokens to sidecars, for the tool servers that
// their agent is granted and that receive identity tokens, and for calls to the
// agents that their agent is granted and that admit it.
type TokensHandler struct {
	Auth   Authenticator
	Pods   *PodVerifier
	Reader client.Reader
	Keys   *IdentityKeys
	// Issuer is the iss claim of the tokens.
	Issuer string
	Logger *slog.Logger
	now    func() time.Time
}

func (h *TokensHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	log := h.Logger
	if log == nil {
		log = slog.Default()
	}
	caller, agentName, ok := identify(w, r, h.Auth, h.Pods, log)
	if !ok {
		return
	}
	var body TokenRequestBody
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
		http.Error(w, "invalid token request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if (body.ToolServer == "") == (body.Agent == nil) || len(body.Run) > maxRunIDLength {
		http.Error(w, fmt.Sprintf("invalid token request: either a tool server or an agent, and a run ID of at most %d characters are required", maxRunIDLength), http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	agent := &kapv1alpha1.Agent{}
	if err := h.Reader.Get(ctx, types.NamespacedName{Namespace: caller.Namespace, Name: agentName}, agent); err != nil {
		http.Error(w, "the agent could not be read", http.StatusServiceUnavailable)
		return
	}
	agent, err := revision.Effective(ctx, h.Reader, agent, caller.Revision)
	if err != nil {
		log.Error("reading the revision of a pod failed", "namespace", caller.Namespace, "agent", agentName, "error", err)
		http.Error(w, "the revision of the agent could not be read", http.StatusServiceUnavailable)
		return
	}
	var audience string
	var refused *refusal
	if body.Agent != nil {
		audience, refused = h.agentAudience(ctx, agent, body.Agent, body.Delegation)
	} else {
		body.Delegation = nil
		audience, refused = h.toolServerAudience(ctx, agent, body.ToolServer)
	}
	if refused != nil {
		http.Error(w, refused.message, refused.status)
		return
	}
	signer, err := h.Keys.Signer(ctx)
	if err != nil {
		log.Error("identity tokens cannot be issued", "error", err)
		http.Error(w, "identity tokens cannot be issued", http.StatusServiceUnavailable)
		return
	}
	now := time.Now()
	if h.now != nil {
		now = h.now()
	}
	expiry := now.Add(identity.TokenTTL)
	jti := make([]byte, 16)
	_, _ = rand.Read(jti)
	token, err := signer.Sign(&identity.Claims{
		Issuer:    h.Issuer,
		Subject:   identity.Subject(caller.Namespace, agentName),
		Audience:  []string{audience},
		IssuedAt:  now.Unix(),
		NotBefore: now.Unix(),
		Expiry:    expiry.Unix(),
		ID:        hex.EncodeToString(jti),
		Kap: identity.AgentClaims{
			Namespace:      caller.Namespace,
			Agent:          agentName,
			ServiceAccount: caller.ServiceAccount,
			Pod:            identity.Pod{Name: caller.PodName, UID: caller.PodUID},
			Run:            body.Run,
			Delegation:     body.Delegation,
		},
	})
	if err != nil {
		http.Error(w, "signing the token failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(TokenResponseBody{Token: token, ExpiresAt: time.Unix(expiry.Unix(), 0).UTC()})
}

// refusal is the answer to a token request that is not granted.
type refusal struct {
	status  int
	message string
}

func refuse(status int, format string, args ...any) (string, *refusal) {
	return "", &refusal{status, fmt.Sprintf(format, args...)}
}

// toolServerAudience returns the audience of the tokens for a tool server.
func (h *TokensHandler) toolServerAudience(ctx context.Context, agent *kapv1alpha1.Agent, name string) (string, *refusal) {
	if !slices.ContainsFunc(agent.Spec.Tools, func(t kapv1alpha1.ToolAccess) bool { return t.Server == name }) {
		return refuse(http.StatusForbidden, "tool server %q is not granted to the agent", name)
	}
	ts := &kapv1alpha1.ToolServer{}
	switch err := h.Reader.Get(ctx, types.NamespacedName{Namespace: agent.Namespace, Name: name}, ts); {
	case apierrors.IsNotFound(err):
		return refuse(http.StatusNotFound, "tool server %q does not exist", name)
	case err != nil:
		return refuse(http.StatusServiceUnavailable, "the tool server could not be read")
	case ts.Spec.IdentityToken == nil:
		return refuse(http.StatusBadRequest, "tool server %q does not receive identity tokens", name)
	}
	return ts.Spec.IdentityTokenAudience(), nil
}

// agentAudience returns the audience of the tokens for calls to an agent.
func (h *TokensHandler) agentAudience(ctx context.Context, agent *kapv1alpha1.Agent, callee *AgentName, d *identity.Delegation) (string, *refusal) {
	granted := slices.ContainsFunc(agent.Spec.Agents, func(a kapv1alpha1.AgentAccess) bool {
		return a.Agent == callee.Name && a.NamespaceOr(agent.Namespace) == callee.Namespace
	})
	if !granted {
		return refuse(http.StatusForbidden, "agent %s/%s is not granted to the agent", callee.Namespace, callee.Name)
	}
	depth := kapv1alpha1.DefaultMaxDelegationDepth
	if l := agent.Spec.Limits; l != nil && l.MaxDelegationDepth != nil {
		depth = int(*l.MaxDelegationDepth)
	}
	if d == nil || d.Depth < 1 || d.Depth > depth {
		return refuse(http.StatusForbidden, "the chain of delegation must have between 1 and %d calls", depth)
	}
	if r := d.Root; r != nil && (len(r.Namespace) > 63 || len(r.Agent) > 253 || len(r.Run) > maxRunIDLength) {
		return refuse(http.StatusBadRequest, "the root run is not valid")
	}
	peer := &kapv1alpha1.Agent{}
	err := h.Reader.Get(ctx, types.NamespacedName{Namespace: callee.Namespace, Name: callee.Name}, peer)
	if client.IgnoreNotFound(err) != nil {
		return refuse(http.StatusServiceUnavailable, "the called agent could not be read")
	}
	// Whether an agent of another namespace exists is not disclosed.
	if err != nil || !peer.Spec.A2A.Admits(peer.Namespace, agent.Namespace, agent.Name) {
		return refuse(http.StatusForbidden, "agent %s/%s does not exist or does not admit calls from the agent", callee.Namespace, callee.Name)
	}
	return identity.Subject(callee.Namespace, callee.Name), nil
}

// IssuerHandler publishes the issuer's OpenID Connect discovery document and
// key set, without authentication.
type IssuerHandler struct {
	Keys   *IdentityKeys
	Issuer string
}

// Register registers the handler's paths.
func (h *IssuerHandler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+DiscoveryPath, h.discovery)
	mux.HandleFunc("GET "+JWKSPath, h.keys)
}

func (h *IssuerHandler) discovery(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer":                                h.Issuer,
		"jwks_uri":                              h.Issuer + JWKSPath,
		"response_types_supported":              []string{"id_token"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{identity.Algorithm},
	})
}

func (h *IssuerHandler) keys(w http.ResponseWriter, r *http.Request) {
	jwks, err := h.Keys.JWKS(r.Context())
	if err != nil {
		http.Error(w, "the key set is not available", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/jwk-set+json")
	// Verifiers fetch the key set again when they see an unknown key ID, so a
	// short cache lifetime suffices for rotations.
	w.Header().Set("Cache-Control", "public, max-age=60")
	_, _ = w.Write(jwks)
}
