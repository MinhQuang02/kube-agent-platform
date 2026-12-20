package certs

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/MinhQuang02/kube-agent-platform/internal/identity"
)

const (
	// IdentityKeySecretName is the Secret that holds the key that signs agent
	// identity tokens.
	IdentityKeySecretName = "kap-identity-key"
	// IdentityJWKSConfigMapName is the ConfigMap that publishes the public
	// keys of identity tokens as a JSON Web Key Set.
	IdentityJWKSConfigMapName = "kap-identity-jwks"
	// KeyIdentityPrivateKey is the key of the private key in the Secret.
	KeyIdentityPrivateKey = "private.key"
	// KeyJWKS is the key of the key set in the ConfigMap.
	KeyJWKS = "jwks.json"
)

// IdentityKeys provisions the key that signs agent identity tokens and
// publishes its public key. Keys of earlier rotations stay published until
// they are removed from the ConfigMap, so that tokens they signed remain
// verifiable until they expire.
type IdentityKeys struct {
	Client    client.Client
	Namespace string
}

// Ensure creates the signing key if it does not exist and publishes its
// public key. It returns the ID of the current key.
func (k *IdentityKeys) Ensure(ctx context.Context) (string, error) {
	key, err := k.privateKey(ctx)
	if err != nil {
		return "", err
	}
	jwk, err := identity.PublicJWK(&key.PublicKey)
	if err != nil {
		return "", err
	}
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cm := &corev1.ConfigMap{}
		err := k.Client.Get(ctx, types.NamespacedName{Namespace: k.Namespace, Name: IdentityJWKSConfigMapName}, cm)
		if apierrors.IsNotFound(err) {
			data, err := json.MarshalIndent(identity.JWKS{Keys: []identity.JWK{jwk}}, "", "  ")
			if err != nil {
				return err
			}
			cm = &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: IdentityJWKSConfigMapName, Namespace: k.Namespace,
					Labels: map[string]string{"app.kubernetes.io/managed-by": "kap"}},
				Data: map[string]string{KeyJWKS: string(data)},
			}
			err = k.Client.Create(ctx, cm)
			if apierrors.IsAlreadyExists(err) {
				return apierrors.NewConflict(corev1.Resource("configmaps"), cm.Name, err)
			}
			return err
		}
		if err != nil {
			return err
		}
		set, err := ParseJWKS(cm.Data[KeyJWKS])
		if err != nil {
			// A key set that does not parse is replaced, so that the current
			// key is published.
			set = identity.JWKS{}
		}
		if !set.Add(jwk) && err == nil {
			return nil
		}
		data, err := json.MarshalIndent(set, "", "  ")
		if err != nil {
			return err
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[KeyJWKS] = string(data)
		return k.Client.Update(ctx, cm)
	})
	return jwk.KeyID, err
}

func (k *IdentityKeys) privateKey(ctx context.Context) (*ecdsa.PrivateKey, error) {
	name := types.NamespacedName{Namespace: k.Namespace, Name: IdentityKeySecretName}
	secret := &corev1.Secret{}
	err := k.Client.Get(ctx, name, secret)
	if apierrors.IsNotFound(err) {
		key, err := identity.GenerateKey()
		if err != nil {
			return nil, err
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return nil, err
		}
		secret = &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: IdentityKeySecretName, Namespace: k.Namespace,
				Labels: map[string]string{"app.kubernetes.io/managed-by": "kap"}},
			Data: map[string][]byte{KeyIdentityPrivateKey: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})},
		}
		err = k.Client.Create(ctx, secret)
		if apierrors.IsAlreadyExists(err) {
			// Another replica created the key first.
			err = k.Client.Get(ctx, name, secret)
		}
		if err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	return ParseIdentityKey(secret.Data[KeyIdentityPrivateKey])
}

// ParseIdentityKey parses a PEM-encoded P-256 private key.
func ParseIdentityKey(data []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("the identity key is not PEM-encoded")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parsing the identity key: %w", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("the identity key is a %T, not an ECDSA key", parsed)
	}
	return key, nil
}

// ParseJWKS parses a published key set.
func ParseJWKS(data string) (identity.JWKS, error) {
	var set identity.JWKS
	if data == "" {
		return set, nil
	}
	if err := json.Unmarshal([]byte(data), &set); err != nil {
		return identity.JWKS{}, fmt.Errorf("parsing the identity key set: %w", err)
	}
	return set, nil
}
