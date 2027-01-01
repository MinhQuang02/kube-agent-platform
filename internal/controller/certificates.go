package controller

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
)

// +kubebuilder:rbac:groups="",namespace=kap-system,resources=secrets,verbs=get;create;update
// +kubebuilder:rbac:groups="",namespace=kap-system,resources=configmaps,verbs=get;create;update
// +kubebuilder:rbac:groups=admissionregistration.k8s.io,resources=mutatingwebhookconfigurations,resourceNames=kap-sidecar-injector,verbs=get;update
// +kubebuilder:rbac:groups=admissionregistration.k8s.io,resources=validatingwebhookconfigurations,resourceNames=kap-pod-validator,verbs=get;update
// +kubebuilder:rbac:groups=apiregistration.k8s.io,resources=apiservices,resourceNames=v1alpha1.records.kap.dev;v1beta1.records.kap.dev,verbs=get;update

// CertificateRotator keeps the platform's certificates and keys valid and
// distributes them: it renews the certificate authority and serving
// certificate in their Secrets, writes the serving certificate for the webhook
// server, publishes the CA certificate in a ConfigMap, keeps the CA bundle of
// the webhook configurations current, and provisions the audit signing key, the
// key that signs agent identity tokens and the web console's session key. It runs in every replica, since every replica
// serves webhooks.
type CertificateRotator struct {
	Certs *certs.Manager
	// AuditKeys provisions the audit signing key if set.
	AuditKeys *certs.AuditKeys
	// IdentityKeys provisions the key that signs agent identity tokens if set.
	IdentityKeys *certs.IdentityKeys
	// SessionKey provisions the web console's session key if set.
	SessionKey *certs.ConsoleSessionKey
	// Client reads and updates webhook configurations. It should not be
	// backed by a cache.
	Client client.Client
	// CertDir receives tls.crt and tls.key for the webhook server.
	CertDir string
	// MutatingWebhook and ValidatingWebhook name the webhook configurations
	// whose CA bundle is maintained.
	MutatingWebhook   string
	ValidatingWebhook string
	// APIServices names the APIServices of the server's aggregated API, whose
	// CA bundle is maintained.
	APIServices []string
	Interval    time.Duration

	ca atomic.Pointer[[]byte]
}

// CA returns the certificate authority, or nil before the first sync.
func (r *CertificateRotator) CA() []byte {
	if p := r.ca.Load(); p != nil {
		return *p
	}
	return nil
}

// Sync ensures the certificates and distributes them once.
func (r *CertificateRotator) Sync(ctx context.Context) error {
	mat, err := r.Certs.Ensure(ctx)
	if err != nil {
		return err
	}
	if r.CertDir != "" {
		if err := writeIfChanged(filepath.Join(r.CertDir, corev1.TLSCertKey), mat.Serving.Cert); err != nil {
			return err
		}
		if err := writeIfChanged(filepath.Join(r.CertDir, corev1.TLSPrivateKeyKey), mat.Serving.Key); err != nil {
			return err
		}
	}
	ca := mat.CACert
	r.ca.Store(&ca)
	var auditErr, identityErr, sessionErr error
	if r.AuditKeys != nil {
		_, auditErr = r.AuditKeys.Ensure(ctx)
	}
	if r.IdentityKeys != nil {
		_, identityErr = r.IdentityKeys.Ensure(ctx)
	}
	if r.SessionKey != nil {
		sessionErr = r.SessionKey.Ensure(ctx)
	}
	return errors.Join(r.Certs.PublishCA(ctx, ca), r.patchMutating(ctx, ca), r.patchValidating(ctx, ca),
		r.patchAPIServices(ctx, ca), auditErr, identityErr, sessionErr)
}

// APIServiceGVK is the kind of aggregated API registrations, which are handled
// as unstructured objects to avoid depending on the aggregator's API module.
var APIServiceGVK = schema.GroupVersionKind{Group: "apiregistration.k8s.io", Version: "v1", Kind: "APIService"}

func (r *CertificateRotator) patchAPIServices(ctx context.Context, ca []byte) error {
	errs := make([]error, 0, len(r.APIServices))
	for _, name := range r.APIServices {
		errs = append(errs, r.patchAPIService(ctx, name, ca))
	}
	return errors.Join(errs...)
}

func (r *CertificateRotator) patchAPIService(ctx context.Context, name string, ca []byte) error {
	svc := &unstructured.Unstructured{}
	svc.SetGroupVersionKind(APIServiceGVK)
	if err := r.Client.Get(ctx, types.NamespacedName{Name: name}, svc); err != nil {
		return client.IgnoreNotFound(err)
	}
	encoded := base64.StdEncoding.EncodeToString(ca)
	if current, _, _ := unstructured.NestedString(svc.Object, "spec", "caBundle"); current == encoded {
		return nil
	}
	if err := unstructured.SetNestedField(svc.Object, encoded, "spec", "caBundle"); err != nil {
		return err
	}
	return ignoreConflict(r.Client.Update(ctx, svc))
}

func (r *CertificateRotator) patchMutating(ctx context.Context, ca []byte) error {
	if r.MutatingWebhook == "" {
		return nil
	}
	cfg := &admissionregistrationv1.MutatingWebhookConfiguration{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: r.MutatingWebhook}, cfg); err != nil {
		return client.IgnoreNotFound(err)
	}
	changed := false
	for i := range cfg.Webhooks {
		if !bytes.Equal(cfg.Webhooks[i].ClientConfig.CABundle, ca) {
			cfg.Webhooks[i].ClientConfig.CABundle = ca
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return ignoreConflict(r.Client.Update(ctx, cfg))
}

func (r *CertificateRotator) patchValidating(ctx context.Context, ca []byte) error {
	if r.ValidatingWebhook == "" {
		return nil
	}
	cfg := &admissionregistrationv1.ValidatingWebhookConfiguration{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: r.ValidatingWebhook}, cfg); err != nil {
		return client.IgnoreNotFound(err)
	}
	changed := false
	for i := range cfg.Webhooks {
		if !bytes.Equal(cfg.Webhooks[i].ClientConfig.CABundle, ca) {
			cfg.Webhooks[i].ClientConfig.CABundle = ca
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return ignoreConflict(r.Client.Update(ctx, cfg))
}

// ignoreConflict treats a concurrent update, typically by another replica, as
// success; the next sync verifies the result.
func ignoreConflict(err error) error {
	if apierrors.IsConflict(err) {
		return nil
	}
	return err
}

// Start implements manager.Runnable.
func (r *CertificateRotator) Start(ctx context.Context) error {
	log := ctrl.LoggerFrom(ctx).WithName("certificates")
	interval := r.Interval
	if interval <= 0 {
		interval = time.Hour
	}
	for {
		next := interval
		if err := r.Sync(ctx); err != nil {
			log.Error(err, "synchronizing certificates failed")
			next = 10 * time.Second
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(next):
		}
	}
}

// NeedLeaderElection implements manager.LeaderElectionRunnable.
func (r *CertificateRotator) NeedLeaderElection() bool { return false }

// ServiceDNSNames returns the DNS names of a Service.
func ServiceDNSNames(service, namespace string) []string {
	return []string{
		service + "." + namespace + ".svc",
		service + "." + namespace + ".svc.cluster.local",
	}
}

// writeIfChanged atomically replaces a file whose content differs.
func writeIfChanged(path string, data []byte) error {
	if current, err := os.ReadFile(path); err == nil && bytes.Equal(current, data) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}
