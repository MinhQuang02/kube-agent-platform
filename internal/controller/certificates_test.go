package controller

import (
	"bytes"
	"context"
	"encoding/base64"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
)

func TestCertificateRotatorDistributesCA(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	apiService := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "v1alpha1.records.kap.dev"},
		"spec":     map[string]any{"group": "records.kap.dev", "version": "v1alpha1"},
	}}
	apiService.SetGroupVersionKind(APIServiceGVK)
	validating := &admissionregistrationv1.ValidatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: "kap-pod-validator"},
		Webhooks:   []admissionregistrationv1.ValidatingWebhook{{Name: "pods.kap.dev"}},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(apiService, validating).Build()
	r := &CertificateRotator{
		Certs:             &certs.Manager{Client: c, Namespace: "kap-system", DNSNames: []string{"kap-server.kap-system.svc"}},
		AuditKeys:         &certs.AuditKeys{Client: c, Namespace: "kap-system"},
		IdentityKeys:      &certs.IdentityKeys{Client: c, Namespace: "kap-system"},
		SessionKey:        &certs.ConsoleSessionKey{Client: c, Namespace: "kap-system"},
		Client:            c,
		ValidatingWebhook: "kap-pod-validator",
		APIService:        "v1alpha1.records.kap.dev",
	}
	ctx := context.Background()
	if err := r.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.CA()) == 0 {
		t.Fatal("no CA after sync")
	}

	got := &unstructured.Unstructured{}
	got.SetGroupVersionKind(APIServiceGVK)
	if err := c.Get(ctx, client.ObjectKey{Name: "v1alpha1.records.kap.dev"}, got); err != nil {
		t.Fatal(err)
	}
	bundle, _, _ := unstructured.NestedString(got.Object, "spec", "caBundle")
	if decoded, err := base64.StdEncoding.DecodeString(bundle); err != nil || !bytes.Equal(decoded, r.CA()) {
		t.Errorf("APIService CA bundle = %q, %v", bundle, err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(validating), validating); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(validating.Webhooks[0].ClientConfig.CABundle, r.CA()) {
		t.Error("webhook CA bundle not set")
	}

	// A second sync changes nothing.
	version := got.GetResourceVersion()
	if err := r.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	_ = c.Get(ctx, client.ObjectKey{Name: "v1alpha1.records.kap.dev"}, got)
	if got.GetResourceVersion() != version {
		t.Error("APIService updated without a change")
	}

	// A missing APIService is not an error.
	if err := c.Delete(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := r.Sync(ctx); err != nil {
		t.Errorf("sync without the APIService: %v", err)
	}
}
