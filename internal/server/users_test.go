package server

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
)

// serveUsers makes the triage agent authenticate users and call the tickets
// server on their behalf.
func serveUsers(t *testing.T, c client.Client) {
	t.Helper()
	ctx := context.Background()
	key := types.NamespacedName{Namespace: "team-a", Name: "triage"}
	agent := &kapv1alpha1.Agent{}
	if err := c.Get(ctx, key, agent); err != nil {
		t.Fatal(err)
	}
	agent.Spec.Users = &kapv1alpha1.UsersSpec{IdentityProvider: "corp", Audiences: []string{"triage"}}
	if err := c.Update(ctx, agent); err != nil {
		t.Fatal(err)
	}
	servers := &kapv1alpha1.ToolServerList{}
	if err := c.List(ctx, servers, client.InNamespace("team-a")); err != nil {
		t.Fatal(err)
	}
	for i := range servers.Items {
		servers.Items[i].Spec.UserToken = &kapv1alpha1.UserTokenSpec{Audience: "tickets"}
		if err := c.Update(ctx, &servers.Items[i]); err != nil {
			t.Fatal(err)
		}
	}
}

func identityProvider(namespace, issuer string) *kapv1alpha1.IdentityProvider {
	return &kapv1alpha1.IdentityProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "corp", Namespace: namespace},
		Spec: kapv1alpha1.IdentityProviderSpec{Issuer: issuer,
			TokenExchange: &kapv1alpha1.TokenExchangeSpec{ClientID: "kap", ClientSecretRef: kapv1alpha1.SecretKeyReference{Name: "corp", Key: "secret"}}},
	}
}

func TestBundleCarriesIdentityProvider(t *testing.T) {
	ctx := context.Background()
	h, c := newHandler(t)
	b := h.Builder
	serveUsers(t, c)

	bundle, err := b.Build(ctx, "team-a", "triage", "")
	if err != nil {
		t.Fatal(err)
	}
	if bundle.IdentityProvider != nil {
		t.Errorf("identity provider that does not exist = %+v", bundle.IdentityProvider)
	}

	// A provider with the same name in another namespace is not the agent's.
	for _, obj := range []client.Object{
		identityProvider("team-b", "https://other.example.com"),
		identityProvider("team-a", "https://login.example.com"),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "corp", Namespace: "team-a"}, Data: map[string][]byte{"secret": []byte("s3cret"), "unrelated": []byte("x")}},
	} {
		if err := c.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	with, err := b.Build(ctx, "team-a", "triage", "")
	if err != nil {
		t.Fatal(err)
	}
	if ip := with.IdentityProvider; ip == nil || ip.Spec.Issuer != "https://login.example.com" {
		t.Fatalf("identity provider = %+v", ip)
	}
	if with.Credentials["corp/secret"] != "s3cret" || with.Credentials["corp/unrelated"] != "" {
		t.Errorf("credentials = %v", with.Credentials)
	}
	if with.Version == bundle.Version {
		t.Error("the version did not change with the identity provider")
	}
}

func TestBundleDescribesUsersOfPeers(t *testing.T) {
	ctx := context.Background()
	h, c := newHandler(t)
	agent := &kapv1alpha1.Agent{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "team-a", Name: "triage"}, agent); err != nil {
		t.Fatal(err)
	}
	agent.Spec.Agents = []kapv1alpha1.AgentAccess{{Agent: "crm"}, {Agent: "search"}, {Agent: "misconfigured"}}
	if err := c.Update(ctx, agent); err != nil {
		t.Fatal(err)
	}
	peer := func(name string, users *kapv1alpha1.UsersSpec) *kapv1alpha1.Agent {
		return &kapv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team-a"},
			Spec: kapv1alpha1.AgentSpec{A2A: &kapv1alpha1.A2ASpec{URL: "http://" + name}, Users: users}}
	}
	for _, obj := range []client.Object{
		identityProvider("team-a", "https://login.example.com"),
		peer("crm", &kapv1alpha1.UsersSpec{IdentityProvider: "corp", Audiences: []string{"crm", "crm-legacy"}, Header: "X-User-Token"}),
		peer("search", nil),
		peer("misconfigured", &kapv1alpha1.UsersSpec{IdentityProvider: "absent", Audiences: []string{"x"}}),
	} {
		if err := c.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	bundle, err := h.Builder.Build(ctx, "team-a", "triage", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Peers) != 3 {
		t.Fatalf("peers = %+v", bundle.Peers)
	}
	for _, p := range bundle.Peers {
		switch {
		case p.Name != "crm" && p.Users != nil:
			t.Errorf("%s has users %+v", p.Name, p.Users)
		case p.Name == "crm" && (p.Users == nil || *p.Users != config.PeerUsers{Issuer: "https://login.example.com", Audience: "crm", Header: "X-User-Token"}):
			t.Errorf("crm has users %+v", p.Users)
		}
	}
	// The identity provider of a peer is not a credential of the caller.
	if bundle.IdentityProvider != nil || bundle.Credentials["corp/secret"] != "" {
		t.Errorf("identity provider = %+v, credentials = %v", bundle.IdentityProvider, bundle.Credentials)
	}
}

// Sidecars of earlier versions would call the servers without a user's token.
func TestConfigHandlerDropsUserToolsForOldSidecars(t *testing.T) {
	h, c := newHandler(t)
	serveUsers(t, c)
	load := func(query string) config.Bundle {
		t.Helper()
		var b config.Bundle
		if err := json.Unmarshal(get(h, "agent", query).Body.Bytes(), &b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	current, old := load("?features="+config.Features()), load("?features="+config.FeatureApprovals+","+config.FeatureA2A)
	if len(current.ToolServers) == 0 {
		t.Error("a current sidecar does not receive the tool server")
	}
	if len(old.ToolServers) != 0 {
		t.Errorf("an old sidecar receives %+v", old.ToolServers)
	}
	if old.Version == current.Version {
		t.Error("the bundles have the same version")
	}
	if w := get(h, "agent", "?features="+config.FeatureApprovals+","+config.FeatureA2A+"&version="+old.Version); w.Code != http.StatusNotModified {
		t.Errorf("status for the version of the reduced bundle = %d", w.Code)
	}
}
