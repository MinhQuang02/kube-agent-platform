package certs

import (
	"bytes"
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// Secret names and keys.
const (
	// CASecretName holds the certificate authority. Only the controller reads it.
	CASecretName = "kap-ca"
	// TLSSecretName holds the serving certificate and the certificate authority's
	// certificate. Components that serve TLS mount it.
	TLSSecretName = "kap-tls"

	KeyCACert = "ca.crt"
	KeyCAKey  = "ca.key"
)

// Defaults of Manager.
const (
	DefaultCAValidity      = 10 * 365 * 24 * time.Hour
	DefaultServingValidity = 365 * 24 * time.Hour
	DefaultRenewBefore     = 30 * 24 * time.Hour
)

// Manager keeps the certificate authority and the serving certificate in
// Secrets, creating them when missing and renewing them before they expire.
type Manager struct {
	Client    client.Client
	Namespace string
	// DNSNames are the names the serving certificate must cover.
	DNSNames []string

	CAValidity      time.Duration
	ServingValidity time.Duration
	RenewBefore     time.Duration
	Now             func() time.Time
}

// Material is the current certificate material.
type Material struct {
	CACert  []byte
	Serving KeyPair
}

func (m *Manager) defaults() {
	if m.CAValidity <= 0 {
		m.CAValidity = DefaultCAValidity
	}
	if m.ServingValidity <= 0 {
		m.ServingValidity = DefaultServingValidity
	}
	if m.RenewBefore <= 0 {
		m.RenewBefore = DefaultRenewBefore
	}
	if m.Now == nil {
		m.Now = time.Now
	}
}

// Ensure makes sure valid certificates exist and returns them. Concurrent
// callers, such as several controller replicas, converge on the same material.
func (m *Manager) Ensure(ctx context.Context) (*Material, error) {
	m.defaults()
	var lastErr error
	for range 3 {
		mat, err := m.ensure(ctx)
		if err == nil {
			return mat, nil
		}
		if !apierrors.IsConflict(err) && !apierrors.IsAlreadyExists(err) {
			return nil, err
		}
		lastErr = err
	}
	return nil, lastErr
}

func (m *Manager) ensure(ctx context.Context) (*Material, error) {
	now := m.Now()
	ca, err := m.ensureCA(ctx, now)
	if err != nil {
		return nil, err
	}

	secret := &corev1.Secret{}
	err = m.Client.Get(ctx, types.NamespacedName{Namespace: m.Namespace, Name: TLSSecretName}, secret)
	switch {
	case apierrors.IsNotFound(err):
		secret = nil
	case err != nil:
		return nil, fmt.Errorf("reading secret %s: %w", TLSSecretName, err)
	}
	if secret != nil && bytes.Equal(secret.Data[KeyCACert], ca.Cert) &&
		Valid(secret.Data[corev1.TLSCertKey], now, m.RenewBefore, m.DNSNames, ca.Cert) {
		return &Material{CACert: ca.Cert, Serving: KeyPair{Cert: secret.Data[corev1.TLSCertKey], Key: secret.Data[corev1.TLSPrivateKeyKey]}}, nil
	}

	serving, err := NewServing(ca, m.DNSNames, m.ServingValidity, now)
	if err != nil {
		return nil, fmt.Errorf("issuing serving certificate: %w", err)
	}
	data := map[string][]byte{
		KeyCACert:               ca.Cert,
		corev1.TLSCertKey:       serving.Cert,
		corev1.TLSPrivateKeyKey: serving.Key,
	}
	if secret == nil {
		secret = m.newSecret(TLSSecretName, corev1.SecretTypeTLS, data)
		if err := m.Client.Create(ctx, secret); err != nil {
			return nil, err
		}
	} else {
		secret.Data = data
		if err := m.Client.Update(ctx, secret); err != nil {
			return nil, err
		}
	}
	return &Material{CACert: ca.Cert, Serving: serving}, nil
}

func (m *Manager) ensureCA(ctx context.Context, now time.Time) (KeyPair, error) {
	secret := &corev1.Secret{}
	err := m.Client.Get(ctx, types.NamespacedName{Namespace: m.Namespace, Name: CASecretName}, secret)
	switch {
	case err == nil:
		ca := KeyPair{Cert: secret.Data[KeyCACert], Key: secret.Data[KeyCAKey]}
		if Valid(ca.Cert, now, m.RenewBefore, nil, nil) && len(ca.Key) > 0 {
			return ca, nil
		}
	case apierrors.IsNotFound(err):
		secret = nil
	default:
		return KeyPair{}, fmt.Errorf("reading secret %s: %w", CASecretName, err)
	}

	ca, err := NewCA("kube-agent-platform", m.CAValidity, now)
	if err != nil {
		return KeyPair{}, fmt.Errorf("creating certificate authority: %w", err)
	}
	data := map[string][]byte{KeyCACert: ca.Cert, KeyCAKey: ca.Key}
	if secret == nil {
		return ca, m.Client.Create(ctx, m.newSecret(CASecretName, corev1.SecretTypeOpaque, data))
	}
	secret.Data = data
	return ca, m.Client.Update(ctx, secret)
}

func (m *Manager) newSecret(name string, typ corev1.SecretType, data map[string][]byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: m.Namespace,
			Labels:    map[string]string{kapv1alpha1.LabelManagedBy: kapv1alpha1.ManagedByValue},
		},
		Type: typ,
		Data: data,
	}
}

// CABundleConfigMapName is the ConfigMap that publishes the certificate
// authority's certificate, in KeyCACert, to clients that do not receive it
// at injection, such as node agents.
const CABundleConfigMapName = "kap-server-ca"

// PublishCA writes the certificate authority's certificate to the CA bundle
// ConfigMap.
func (m *Manager) PublishCA(ctx context.Context, caCert []byte) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cm := &corev1.ConfigMap{}
		err := m.Client.Get(ctx, types.NamespacedName{Namespace: m.Namespace, Name: CABundleConfigMapName}, cm)
		if apierrors.IsNotFound(err) {
			cm = &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: CABundleConfigMapName, Namespace: m.Namespace,
					Labels: map[string]string{kapv1alpha1.LabelManagedBy: kapv1alpha1.ManagedByValue}},
				Data: map[string]string{KeyCACert: string(caCert)},
			}
			err = m.Client.Create(ctx, cm)
			if apierrors.IsAlreadyExists(err) {
				return apierrors.NewConflict(corev1.Resource("configmaps"), cm.Name, err)
			}
			return err
		}
		if err != nil {
			return err
		}
		if cm.Data[KeyCACert] == string(caCert) {
			return nil
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[KeyCACert] = string(caCert)
		return m.Client.Update(ctx, cm)
	})
}
