package certs

import (
	"context"
	"crypto/rand"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// ConsoleSessionSecretName is the Secret that holds the key that encrypts
	// the web console's session cookies, shared by its replicas.
	ConsoleSessionSecretName = "kap-console-session"
	// KeyConsoleSession is the key of the session key in the Secret.
	KeyConsoleSession = "session.key"
	// ConsoleSessionKeySize is the size of the session key in bytes.
	ConsoleSessionKeySize = 32
)

// ConsoleSessionKey provisions the key that encrypts the web console's
// session cookies. A key that exists is kept: deleting the Secret rotates the
// key and ends every session once the console restarts.
type ConsoleSessionKey struct {
	Client    client.Client
	Namespace string
}

// Ensure creates the session key if it does not exist.
func (k *ConsoleSessionKey) Ensure(ctx context.Context) error {
	name := types.NamespacedName{Namespace: k.Namespace, Name: ConsoleSessionSecretName}
	err := k.Client.Get(ctx, name, &corev1.Secret{})
	if !apierrors.IsNotFound(err) {
		return err
	}
	key := make([]byte, ConsoleSessionKeySize)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	err = k.Client.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name.Name, Namespace: name.Namespace,
			Labels: map[string]string{"app.kubernetes.io/managed-by": "kap"}},
		Data: map[string][]byte{KeyConsoleSession: key},
	})
	if apierrors.IsAlreadyExists(err) {
		// Another replica created the key first.
		return nil
	}
	return err
}
