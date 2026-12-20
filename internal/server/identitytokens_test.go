package server

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
	"github.com/MinhQuang02/kube-agent-platform/internal/identity"
)

var tokenNow = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

// newTokensHandler returns a handler whose agent triage is granted the tool
// servers tickets, which does not receive identity tokens, and billing, which
// does.
func newTokensHandler(t *testing.T) (*TokensHandler, client.Client) {
	t.Helper()
	ctx := context.Background()
	ch, c := newHandler(t)
	agent := &kapv1alpha1.Agent{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "team-a", Name: "triage"}, agent); err != nil {
		t.Fatal(err)
	}
	agent.Spec.Tools = append(agent.Spec.Tools, kapv1alpha1.ToolAccess{Server: "billing"}, kapv1alpha1.ToolAccess{Server: "missing"})
	if err := c.Update(ctx, agent); err != nil {
		t.Fatal(err)
	}
	objs := []client.Object{
		&kapv1alpha1.ToolServer{
			ObjectMeta: metav1.ObjectMeta{Name: "billing", Namespace: "team-a"},
			Spec: kapv1alpha1.ToolServerSpec{URL: "http://billing.team-a.svc:8080/mcp",
				IdentityToken: &kapv1alpha1.IdentityTokenSpec{Header: "Authorization"}},
		},
		&kapv1alpha1.ToolServer{
			ObjectMeta: metav1.ObjectMeta{Name: "ungranted", Namespace: "team-a"},
			Spec: kapv1alpha1.ToolServerSpec{URL: "http://other.team-a.svc:8080/mcp",
				IdentityToken: &kapv1alpha1.IdentityTokenSpec{}},
		},
	}
	for _, obj := range objs {
		if err := c.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := (&certs.IdentityKeys{Client: c, Namespace: "kap-system"}).Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	keys := &IdentityKeys{Reader: c, Namespace: "kap-system"}
	return &TokensHandler{Auth: ch.Auth, Pods: ch.Pods, Reader: c, Keys: keys,
		Issuer: "https://kap-server.kap-system.svc", now: func() time.Time { return tokenNow }}, c
}

func postToken(h http.Handler, token string, body TokenRequestBody) (*httptest.ResponseRecorder, TokenResponseBody) {
	data, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, TokensPath, strings.NewReader(string(data)))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var resp TokenResponseBody
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	return w, resp
}

func publishedKeys(t *testing.T, c client.Client) identity.JWKS {
	t.Helper()
	cm := &corev1.ConfigMap{}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "kap-system", Name: certs.IdentityJWKSConfigMapName}, cm); err != nil {
		t.Fatal(err)
	}
	set, err := certs.ParseJWKS(cm.Data[certs.KeyJWKS])
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func TestTokensHandlerIssuesTokens(t *testing.T) {
	h, c := newTokensHandler(t)
	w, resp := postToken(h, "agent", TokenRequestBody{ToolServer: "billing", Run: "run-1"})
	if w.Code != http.StatusOK {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	if !resp.ExpiresAt.Equal(tokenNow.Add(identity.TokenTTL)) || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("expiry = %v, headers = %v", resp.ExpiresAt, w.Header())
	}
	claims, err := identity.Verify(resp.Token, publishedKeys(t, c), "http://billing.team-a.svc:8080/mcp", tokenNow)
	if err != nil {
		t.Fatal(err)
	}
	want := identity.AgentClaims{Namespace: "team-a", Agent: "triage", ServiceAccount: "kap-agent-triage",
		Pod: identity.Pod{Name: "triage-abc", UID: "uid-1"}, Run: "run-1"}
	if claims.Kap != want || claims.Issuer != "https://kap-server.kap-system.svc" || claims.Subject != "kap:agent:team-a:triage" ||
		claims.ID == "" || claims.Expiry-claims.IssuedAt != int64(identity.TokenTTL.Seconds()) {
		t.Errorf("claims = %+v", claims)
	}
}

func TestTokensHandlerRefuses(t *testing.T) {
	h, _ := newTokensHandler(t)
	for _, tt := range []struct {
		name   string
		token  string
		body   TokenRequestBody
		status int
	}{
		{"unauthenticated", "unknown", TokenRequestBody{ToolServer: "billing"}, http.StatusUnauthorized},
		{"not a sidecar of the agent", "impostor", TokenRequestBody{ToolServer: "billing"}, http.StatusForbidden},
		{"tool server not granted", "agent", TokenRequestBody{ToolServer: "ungranted"}, http.StatusForbidden},
		{"tool server missing", "agent", TokenRequestBody{ToolServer: "missing"}, http.StatusNotFound},
		{"no identity tokens", "agent", TokenRequestBody{ToolServer: "tickets"}, http.StatusBadRequest},
		{"no tool server", "agent", TokenRequestBody{}, http.StatusBadRequest},
		{"run ID too long", "agent", TokenRequestBody{ToolServer: "billing", Run: strings.Repeat("r", maxRunIDLength+1)}, http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if w, _ := postToken(h, tt.token, tt.body); w.Code != tt.status {
				t.Errorf("status = %d, want %d: %s", w.Code, tt.status, w.Body)
			}
		})
	}
}

func TestIdentityKeysWaitForPublication(t *testing.T) {
	h, c := newTokensHandler(t)
	// A signing key whose public key is not published yet is not used.
	key, err := identity.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	secret := &corev1.Secret{}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "kap-system", Name: certs.IdentityKeySecretName}, secret); err != nil {
		t.Fatal(err)
	}
	secret.Data[certs.KeyIdentityPrivateKey] = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err := c.Update(context.Background(), secret); err != nil {
		t.Fatal(err)
	}
	if w, _ := postToken(h, "agent", TokenRequestBody{ToolServer: "billing"}); w.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", w.Code)
	}
}

func TestIssuerHandler(t *testing.T) {
	h, c := newTokensHandler(t)
	mux := http.NewServeMux()
	(&IssuerHandler{Keys: h.Keys, Issuer: h.Issuer}).Register(mux)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, DiscoveryPath, nil))
	var doc map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil || doc["issuer"] != h.Issuer ||
		doc["jwks_uri"] != "https://kap-server.kap-system.svc/.well-known/jwks.json" {
		t.Errorf("discovery document = %s", w.Body)
	}

	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, JWKSPath, nil))
	var set identity.JWKS
	if err := json.Unmarshal(w.Body.Bytes(), &set); err != nil || len(set.Keys) != 1 ||
		set.Keys[0].KeyID != publishedKeys(t, c).Keys[0].KeyID || w.Header().Get("Content-Type") != "application/jwk-set+json" {
		t.Errorf("key set = %d %s", w.Code, w.Body)
	}
}
