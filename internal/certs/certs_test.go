package certs

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/MinhQuang02/kube-agent-platform/internal/identity"
)

var names = []string{"kap-server.kap-system.svc", "kap-server.kap-system.svc.cluster.local"}

func TestIssueAndVerify(t *testing.T) {
	now := time.Now()
	ca, err := NewCA("test", 24*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	serving, err := NewServing(ca, names, 48*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tls.X509KeyPair(serving.Cert, serving.Key); err != nil {
		t.Fatalf("serving key pair: %v", err)
	}
	cert, _ := parse(serving.Cert)
	if cert.NotAfter.After(now.Add(24 * time.Hour)) {
		t.Error("serving certificate outlives its certificate authority")
	}
	if !Valid(serving.Cert, now, time.Hour, names, ca.Cert) {
		t.Error("fresh certificate is not valid")
	}
	if Valid(serving.Cert, now, 25*time.Hour, names, ca.Cert) {
		t.Error("certificate within the renewal period is valid")
	}
	if Valid(serving.Cert, now, time.Hour, append(names, "other.svc"), ca.Cert) {
		t.Error("certificate is valid for a name it does not cover")
	}
	other, _ := NewCA("other", 24*time.Hour, now)
	if Valid(serving.Cert, now, time.Hour, names, other.Cert) {
		t.Error("certificate is valid for a different certificate authority")
	}
	if Valid([]byte("garbage"), now, 0, nil, nil) {
		t.Error("garbage is valid")
	}
	if _, err := NewServing(ca, nil, time.Hour, now); err == nil {
		t.Error("serving certificate without names was issued")
	}

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca.Cert)
	if _, err := cert.Verify(x509.VerifyOptions{Roots: pool, DNSName: names[0]}); err != nil {
		t.Errorf("verifying serving certificate: %v", err)
	}
}

func newManager(c client.Client, now time.Time) *Manager {
	return &Manager{
		Client: c, Namespace: "kap-system", DNSNames: names,
		CAValidity: 10 * 24 * time.Hour, ServingValidity: 3 * 24 * time.Hour, RenewBefore: 24 * time.Hour,
		Now: func() time.Time { return now },
	}
}

func getSecret(t *testing.T, c client.Client, name string) *corev1.Secret {
	t.Helper()
	s := &corev1.Secret{}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "kap-system", Name: name}, s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestManagerLifecycle(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	ctx := context.Background()
	start := time.Now()

	first, err := newManager(c, start).Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tlsSecret := getSecret(t, c, TLSSecretName)
	if tlsSecret.Type != corev1.SecretTypeTLS || !bytes.Equal(tlsSecret.Data[KeyCACert], first.CACert) {
		t.Errorf("tls secret = %+v", tlsSecret)
	}
	if _, ok := tlsSecret.Data[KeyCAKey]; ok {
		t.Error("the serving secret contains the certificate authority's key")
	}

	// A second call reuses the material.
	again, err := newManager(c, start.Add(time.Hour)).Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again.Serving.Cert, first.Serving.Cert) || !bytes.Equal(again.CACert, first.CACert) {
		t.Error("valid material was replaced")
	}

	// Close to expiry the serving certificate is renewed with the same authority.
	renewed, err := newManager(c, start.Add(2*24*time.Hour+time.Hour)).Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(renewed.Serving.Cert, first.Serving.Cert) {
		t.Error("serving certificate was not renewed")
	}
	if !bytes.Equal(renewed.CACert, first.CACert) {
		t.Error("certificate authority was replaced")
	}

	// New names require a new serving certificate.
	m := newManager(c, start.Add(2*24*time.Hour+2*time.Hour))
	m.DNSNames = append(m.DNSNames, "kap-webhook.kap-system.svc")
	withName, err := m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !Valid(withName.Serving.Cert, m.Now(), 0, m.DNSNames, withName.CACert) {
		t.Error("certificate does not cover the new name")
	}

	// An expiring authority is replaced along with the serving certificate.
	late, err := newManager(c, start.Add(9*24*time.Hour+12*time.Hour)).Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(late.CACert, first.CACert) {
		t.Error("expiring certificate authority was kept")
	}
	if !Valid(late.Serving.Cert, start.Add(9*24*time.Hour+12*time.Hour), 0, names, late.CACert) {
		t.Error("serving certificate is not signed by the new authority")
	}
}

func TestAuditKeys(t *testing.T) {
	c := fake.NewClientBuilder().Build()
	a := &AuditKeys{Client: c, Namespace: "kap-system"}
	ctx := context.Background()
	id, err := a.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Ensuring again keeps the key.
	again, err := a.Ensure(ctx)
	if err != nil || again != id {
		t.Fatalf("key changed: %s, %s, %v", id, again, err)
	}

	secret := &corev1.Secret{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "kap-system", Name: AuditKeySecretName}, secret); err != nil {
		t.Fatal(err)
	}
	key, err := ParseAuditKey(secret.Data[KeyAuditPrivateKey])
	if err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "kap-system", Name: AuditPublicKeysConfigMapName}, cm); err != nil {
		t.Fatal(err)
	}
	keys, err := ParseAuditPublicKeys(cm.Data)
	if err != nil {
		t.Fatal(err)
	}
	if pub := keys[id]; !pub.Equal(key.Public()) {
		t.Errorf("published keys %v do not contain the signing key %s", keys, id)
	}

	// After a rotation, the earlier public key stays published.
	if err := c.Delete(ctx, secret); err != nil {
		t.Fatal(err)
	}
	rotated, err := a.Ensure(ctx)
	if err != nil || rotated == id {
		t.Fatalf("rotation: %s, %v", rotated, err)
	}
	_ = c.Get(ctx, types.NamespacedName{Namespace: "kap-system", Name: AuditPublicKeysConfigMapName}, cm)
	if keys, _ := ParseAuditPublicKeys(cm.Data); len(keys) != 2 {
		t.Errorf("published keys after rotation = %d", len(keys))
	}

	if _, err := ParseAuditKey([]byte("not pem")); err == nil {
		t.Error("invalid key accepted")
	}
}

func TestIdentityKeys(t *testing.T) {
	c := fake.NewClientBuilder().Build()
	k := &IdentityKeys{Client: c, Namespace: "kap-system"}
	ctx := context.Background()
	id, err := k.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := k.Ensure(ctx); err != nil || again != id {
		t.Fatalf("key changed: %s, %s, %v", id, again, err)
	}
	secret := &corev1.Secret{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "kap-system", Name: IdentityKeySecretName}, secret); err != nil {
		t.Fatal(err)
	}
	key, err := ParseIdentityKey(secret.Data[KeyIdentityPrivateKey])
	if err != nil {
		t.Fatal(err)
	}
	if kid, _ := identity.KeyID(&key.PublicKey); kid != id {
		t.Errorf("key ID = %s, want %s", id, kid)
	}
	published := func() identity.JWKS {
		t.Helper()
		cm := &corev1.ConfigMap{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: "kap-system", Name: IdentityJWKSConfigMapName}, cm); err != nil {
			t.Fatal(err)
		}
		set, err := ParseJWKS(cm.Data[KeyJWKS])
		if err != nil {
			t.Fatal(err)
		}
		return set
	}
	if set := published(); len(set.Keys) != 1 || set.Keys[0].KeyID != id {
		t.Errorf("published keys = %+v", set.Keys)
	}

	// After a rotation, the earlier public key stays published.
	if err := c.Delete(ctx, secret); err != nil {
		t.Fatal(err)
	}
	rotated, err := k.Ensure(ctx)
	if err != nil || rotated == id {
		t.Fatalf("rotation: %s, %v", rotated, err)
	}
	if set := published(); len(set.Keys) != 2 {
		t.Errorf("published keys after rotation = %+v", set.Keys)
	}

	// A key set that does not parse is replaced by one with the current key.
	cm := &corev1.ConfigMap{}
	_ = c.Get(ctx, types.NamespacedName{Namespace: "kap-system", Name: IdentityJWKSConfigMapName}, cm)
	cm.Data[KeyJWKS] = "not json"
	if err := c.Update(ctx, cm); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if set := published(); len(set.Keys) != 1 || set.Keys[0].KeyID != rotated {
		t.Errorf("published keys after repair = %+v", set.Keys)
	}
}

func TestConsoleSessionKey(t *testing.T) {
	c := fake.NewClientBuilder().Build()
	k := &ConsoleSessionKey{Client: c, Namespace: "kap-system"}
	ctx := context.Background()
	if err := k.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{}
	name := types.NamespacedName{Namespace: "kap-system", Name: ConsoleSessionSecretName}
	if err := c.Get(ctx, name, secret); err != nil {
		t.Fatal(err)
	}
	key := secret.Data[KeyConsoleSession]
	if len(key) != ConsoleSessionKeySize {
		t.Fatalf("session key has %d bytes", len(key))
	}
	// Ensuring again keeps the key.
	if err := k.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	_ = c.Get(ctx, name, secret)
	if !bytes.Equal(secret.Data[KeyConsoleSession], key) {
		t.Error("session key changed")
	}
}

func TestPublishCA(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	ctx := context.Background()
	m := newManager(c, time.Now())
	read := func() string {
		t.Helper()
		cm := &corev1.ConfigMap{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: "kap-system", Name: CABundleConfigMapName}, cm); err != nil {
			t.Fatal(err)
		}
		return cm.Data[KeyCACert]
	}
	if err := m.PublishCA(ctx, []byte("first")); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "first" {
		t.Errorf("published %q", got)
	}
	if err := m.PublishCA(ctx, []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := m.PublishCA(ctx, []byte("rotated")); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "rotated" {
		t.Errorf("published %q after rotation", got)
	}
}
