package controller

import (
	"context"
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

func identityProvider(namespace, name string, mutate func(*kapv1alpha1.IdentityProviderSpec)) *kapv1alpha1.IdentityProvider {
	p := &kapv1alpha1.IdentityProvider{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: kapv1alpha1.IdentityProviderSpec{Issuer: "https://login.example.com/realms/corp",
			TokenExchange: &kapv1alpha1.TokenExchangeSpec{ClientID: "kap", ClientSecretRef: kapv1alpha1.SecretKeyReference{Name: "corp", Key: "secret"}}},
	}
	if mutate != nil {
		mutate(&p.Spec)
	}
	return p
}

func TestAgentReportsMissingIdentityProvider(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Spec.Users = &kapv1alpha1.UsersSpec{IdentityProvider: "corp", Audiences: []string{"support"}}
	})
	if agent.Spec.Users.Header != "Authorization" {
		t.Errorf("default header = %q", agent.Spec.Users.Header)
	}
	waitForAgentCondition(t, agent, kapv1alpha1.ConditionReady, metav1.ConditionFalse, kapv1alpha1.ReasonInvalidReferences)
	if err := k8sClient.Create(context.Background(), identityProvider(ns, "corp", nil)); err != nil {
		t.Fatal(err)
	}
	setAvailable(t, agent, corev1.ConditionTrue)
	waitForAgentCondition(t, agent, kapv1alpha1.ConditionReady, metav1.ConditionTrue, "")
}

func TestIdentityProviderReportsCredentials(t *testing.T) {
	requireEnvtest(t)
	ctx := context.Background()
	ns := newNamespace(t)
	if err := k8sClient.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "corp", Namespace: ns},
		StringData: map[string]string{"secret": "s3cret"}}); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		mutate func(*kapv1alpha1.IdentityProviderSpec)
		want   metav1.ConditionStatus
	}{
		"secret":      {nil, metav1.ConditionTrue},
		"no-exchange": {func(s *kapv1alpha1.IdentityProviderSpec) { s.TokenExchange = nil }, metav1.ConditionTrue},
		"no-secret":   {func(s *kapv1alpha1.IdentityProviderSpec) { s.TokenExchange.ClientSecretRef.Name = "absent" }, metav1.ConditionFalse},
	} {
		p := identityProvider(ns, name, tc.mutate)
		if err := k8sClient.Create(ctx, p); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the condition of identity provider "+name, func() error {
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p); err != nil {
				return err
			}
			if got, reason := conditionStatus(p.Status.Conditions, kapv1alpha1.ConditionReady); got != tc.want {
				return fmt.Errorf("Ready = %q (%s), want %q", got, reason, tc.want)
			}
			return nil
		})
	}
}

func TestUsersValidation(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := func(mutate func(*kapv1alpha1.Agent)) client.Object {
		a := managedAgent(kapv1alpha1.AgentModeService)
		a.Name, a.Namespace = "invalid", ns
		a.Spec.Users = &kapv1alpha1.UsersSpec{IdentityProvider: "corp", Audiences: []string{"support"}}
		mutate(a)
		return a
	}
	server := func(mutate func(*kapv1alpha1.ToolServerSpec)) client.Object {
		s := &kapv1alpha1.ToolServer{ObjectMeta: metav1.ObjectMeta{Name: "invalid", Namespace: ns},
			Spec: kapv1alpha1.ToolServerSpec{URL: "http://tools:8080/mcp", UserToken: &kapv1alpha1.UserTokenSpec{Audience: "crm"}}}
		mutate(&s.Spec)
		return s
	}
	credentials := &kapv1alpha1.SecretKeyReference{Name: "tools", Key: "token"}

	for name, obj := range map[string]client.Object{
		"task agent":             agent(func(a *kapv1alpha1.Agent) { a.Spec.Mode = kapv1alpha1.AgentModeTask }),
		"no audience":            agent(func(a *kapv1alpha1.Agent) { a.Spec.Users.Audiences = nil }),
		"no identity provider":   agent(func(a *kapv1alpha1.Agent) { a.Spec.Users.IdentityProvider = "" }),
		"invalid header":         agent(func(a *kapv1alpha1.Agent) { a.Spec.Users.Header = "X User" }),
		"issuer without a host":  identityProvider(ns, "invalid", func(s *kapv1alpha1.IdentityProviderSpec) { s.Issuer = "corp" }),
		"issuer with a query":    identityProvider(ns, "invalid", func(s *kapv1alpha1.IdentityProviderSpec) { s.Issuer = "https://login.example.com?tenant=1" }),
		"unknown authentication": identityProvider(ns, "invalid", func(s *kapv1alpha1.IdentityProviderSpec) { s.TokenExchange.ClientAuthentication = "None" }),
		"client without an ID":   identityProvider(ns, "invalid", func(s *kapv1alpha1.IdentityProviderSpec) { s.TokenExchange.ClientID = "" }),
		"token without a target": server(func(s *kapv1alpha1.ToolServerSpec) { s.UserToken = &kapv1alpha1.UserTokenSpec{} }),
		"token in the header of the credential": server(func(s *kapv1alpha1.ToolServerSpec) {
			s.CredentialsRef = credentials
		}),
		"token in the header of the identity token": server(func(s *kapv1alpha1.ToolServerSpec) {
			s.IdentityToken = &kapv1alpha1.IdentityTokenSpec{Header: "X-Token"}
			s.UserToken.Header = "x-token"
		}),
	} {
		t.Run("rejects "+name, func(t *testing.T) {
			if err := k8sClient.Create(context.Background(), obj); !apierrors.IsInvalid(err) {
				t.Errorf("Create() error = %v, want Invalid", err)
			}
		})
	}

	valid := server(func(s *kapv1alpha1.ToolServerSpec) {
		s.CredentialsRef = credentials
		s.IdentityToken = &kapv1alpha1.IdentityTokenSpec{Header: "X-Agent-Identity"}
		s.UserToken = &kapv1alpha1.UserTokenSpec{Scopes: []string{"crm.read"}, Header: "X-User-Token"}
	})
	valid.SetName("valid")
	if err := k8sClient.Create(context.Background(), valid); err != nil {
		t.Errorf("tokens in separate headers were rejected: %v", err)
	}
}
