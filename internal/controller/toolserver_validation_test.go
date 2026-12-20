package controller

import (
	"context"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

func TestToolServerIdentityTokenValidation(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	ctx := context.Background()
	credentials := &kapv1alpha1.SecretKeyReference{Name: "tools", Key: "token"}
	server := func(name string, creds *kapv1alpha1.SecretKeyReference, token *kapv1alpha1.IdentityTokenSpec) *kapv1alpha1.ToolServer {
		return &kapv1alpha1.ToolServer{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec:       kapv1alpha1.ToolServerSpec{URL: "http://tools:8080/mcp", CredentialsRef: creds, IdentityToken: token},
		}
	}

	defaulted := server("defaulted", nil, &kapv1alpha1.IdentityTokenSpec{})
	if err := k8sClient.Create(ctx, defaulted); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(defaulted), defaulted); err != nil {
		t.Fatal(err)
	}
	if defaulted.Spec.IdentityToken.Header != "Authorization" {
		t.Errorf("default header = %q", defaulted.Spec.IdentityToken.Header)
	}
	if err := k8sClient.Create(ctx, server("own-header", credentials, &kapv1alpha1.IdentityTokenSpec{Header: "X-Agent-Identity"})); err != nil {
		t.Errorf("a token in its own header next to a credential was rejected: %v", err)
	}

	for name, ts := range map[string]*kapv1alpha1.ToolServer{
		"credential and defaulted header": server("a", credentials, &kapv1alpha1.IdentityTokenSpec{}),
		"credential and Authorization":    server("b", credentials, &kapv1alpha1.IdentityTokenSpec{Header: "authorization"}),
		"invalid header name":             server("c", nil, &kapv1alpha1.IdentityTokenSpec{Header: "X Identity"}),
	} {
		t.Run(name, func(t *testing.T) {
			if err := k8sClient.Create(ctx, ts); !apierrors.IsInvalid(err) {
				t.Errorf("Create() error = %v, want Invalid", err)
			}
		})
	}
}
