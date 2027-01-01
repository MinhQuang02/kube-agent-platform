package controller

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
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
	apiServiceNames := []string{"v1beta1.records.kap.dev", "v1alpha1.records.kap.dev"}
	apiService := func(name string) *unstructured.Unstructured {
		version, _, _ := strings.Cut(name, ".")
		svc := &unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": name},
			"spec":     map[string]any{"group": "records.kap.dev", "version": version},
		}}
		svc.SetGroupVersionKind(APIServiceGVK)
		return svc
	}
	validating := &admissionregistrationv1.ValidatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: "kap-pod-validator"},
		Webhooks:   []admissionregistrationv1.ValidatingWebhook{{Name: "pods.kap.dev"}},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(apiService(apiServiceNames[0]), apiService(apiServiceNames[1]), validating).Build()
	r := &CertificateRotator{
		Certs:             &certs.Manager{Client: c, Namespace: "kap-system", DNSNames: []string{"kap-server.kap-system.svc"}},
		AuditKeys:         &certs.AuditKeys{Client: c, Namespace: "kap-system"},
		IdentityKeys:      &certs.IdentityKeys{Client: c, Namespace: "kap-system"},
		SessionKey:        &certs.ConsoleSessionKey{Client: c, Namespace: "kap-system"},
		Client:            c,
		ValidatingWebhook: "kap-pod-validator",
		APIServices:       apiServiceNames,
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
	for _, name := range apiServiceNames {
		if err := c.Get(ctx, client.ObjectKey{Name: name}, got); err != nil {
			t.Fatal(err)
		}
		bundle, _, _ := unstructured.NestedString(got.Object, "spec", "caBundle")
		if decoded, err := base64.StdEncoding.DecodeString(bundle); err != nil || !bytes.Equal(decoded, r.CA()) {
			t.Errorf("CA bundle of %s = %q, %v", name, bundle, err)
		}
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
	_ = c.Get(ctx, client.ObjectKeyFromObject(got), got)
	if got.GetResourceVersion() != version {
		t.Error("APIService updated without a change")
	}

	// A missing APIService is not an error, and does not keep others from being updated.
	if err := c.Delete(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := r.Sync(ctx); err != nil {
		t.Errorf("sync without the APIService: %v", err)
	}
}
