package certs

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
)

const (
	// AuditKeySecretName is the Secret that holds the key that signs audit
	// checkpoints.
	AuditKeySecretName = "kap-audit-key"
	// AuditPublicKeysConfigMapName is the ConfigMap that publishes the public
	// keys of audit checkpoints, one entry "<key ID>.pem" per key.
	AuditPublicKeysConfigMapName = "kap-audit-public-keys"
	// KeyAuditPrivateKey is the key of the private key in the Secret.
	KeyAuditPrivateKey = "private.key"
)

// AuditKeys provisions the key that signs audit checkpoints and publishes its
// public key. Keys of earlier rotations stay published, so that their
// checkpoints remain verifiable.
type AuditKeys struct {
	Client    client.Client
	Namespace string
}

// Ensure creates the signing key if it does not exist and publishes its
// public key. It returns the ID of the current key.
func (a *AuditKeys) Ensure(ctx context.Context) (string, error) {
	key, err := a.privateKey(ctx)
	if err != nil {
		return "", err
	}
	pub := key.Public().(ed25519.PublicKey)
	id := audit.KeyID(pub)
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", err
	}
	entry := id + ".pem"
	pemPub := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cm := &corev1.ConfigMap{}
		err := a.Client.Get(ctx, types.NamespacedName{Namespace: a.Namespace, Name: AuditPublicKeysConfigMapName}, cm)
		if apierrors.IsNotFound(err) {
			cm = &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: AuditPublicKeysConfigMapName, Namespace: a.Namespace,
					Labels: map[string]string{"app.kubernetes.io/managed-by": "kap"}},
				Data: map[string]string{entry: pemPub},
			}
			err = a.Client.Create(ctx, cm)
			if apierrors.IsAlreadyExists(err) {
				return apierrors.NewConflict(corev1.Resource("configmaps"), cm.Name, err)
			}
			return err
		}
		if err != nil {
			return err
		}
		if cm.Data[entry] == pemPub {
			return nil
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[entry] = pemPub
		return a.Client.Update(ctx, cm)
	})
	return id, err
}

func (a *AuditKeys) privateKey(ctx context.Context) (ed25519.PrivateKey, error) {
	key := types.NamespacedName{Namespace: a.Namespace, Name: AuditKeySecretName}
	secret := &corev1.Secret{}
	err := a.Client.Get(ctx, key, secret)
	if apierrors.IsNotFound(err) {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		der, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			return nil, err
		}
		secret = &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: AuditKeySecretName, Namespace: a.Namespace,
				Labels: map[string]string{"app.kubernetes.io/managed-by": "kap"}},
			Data: map[string][]byte{KeyAuditPrivateKey: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})},
		}
		err = a.Client.Create(ctx, secret)
		if apierrors.IsAlreadyExists(err) {
			// Another replica created the key first.
			err = a.Client.Get(ctx, key, secret)
		}
		if err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	return ParseAuditKey(secret.Data[KeyAuditPrivateKey])
}

// ParseAuditKey parses a PEM-encoded Ed25519 private key.
func ParseAuditKey(data []byte) (ed25519.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("the audit key is not PEM-encoded")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parsing the audit key: %w", err)
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("the audit key is a %T, not an Ed25519 key", parsed)
	}
	return key, nil
}

// ParseAuditPublicKeys parses the published public keys, by key ID.
func ParseAuditPublicKeys(data map[string]string) (map[string]ed25519.PublicKey, error) {
	keys := map[string]ed25519.PublicKey{}
	for name, value := range data {
		block, _ := pem.Decode([]byte(value))
		if block == nil {
			return nil, fmt.Errorf("public key %s is not PEM-encoded", name)
		}
		parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parsing public key %s: %w", name, err)
		}
		pub, ok := parsed.(ed25519.PublicKey)
		if !ok {
			return nil, fmt.Errorf("public key %s is not an Ed25519 key", name)
		}
		keys[audit.KeyID(pub)] = pub
	}
	return keys, nil
}
