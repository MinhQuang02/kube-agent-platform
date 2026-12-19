package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  string
}

func newTestCA(t *testing.T, name string) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return &testCA{cert: cert, key: key, pem: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
}

func (ca *testCA) issue(t *testing.T, cn string, usage x509.ExtKeyUsage) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return cert
}

func extensionAuthData(ca *testCA) map[string]string {
	return map[string]string{
		"requestheader-client-ca-file":       ca.pem,
		"requestheader-allowed-names":        `["front-proxy-client"]`,
		"requestheader-username-headers":     `["X-Remote-User"]`,
		"requestheader-uid-headers":          `["X-Remote-Uid"]`,
		"requestheader-group-headers":        `["X-Remote-Group"]`,
		"requestheader-extra-headers-prefix": `["X-Remote-Extra-"]`,
	}
}

func proxied(cert *x509.Certificate) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/apis/records.kap.dev/v1alpha1", nil)
	if cert != nil {
		r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
	}
	r.Header.Set("X-Remote-User", "alice")
	r.Header.Set("X-Remote-Uid", "uid-1")
	r.Header.Add("X-Remote-Group", "team-a")
	r.Header.Add("X-Remote-Group", "system:authenticated")
	r.Header.Add("X-Remote-Extra-Scopes", "openid")
	r.Header.Add("X-Remote-Extra-Example.com%2fteam", "blue")
	return r
}

func TestRequestHeaderAuthentication(t *testing.T) {
	ca := newTestCA(t, "front-proxy-ca")
	cfg, err := ParseRequestHeaderConfig(extensionAuthData(ca))
	if err != nil {
		t.Fatal(err)
	}
	u, err := cfg.Authenticate(proxied(ca.issue(t, "front-proxy-client", x509.ExtKeyUsageClientAuth)))
	if err != nil {
		t.Fatal(err)
	}
	if u.Name != "alice" || u.UID != "uid-1" || strings.Join(u.Groups, ",") != "team-a,system:authenticated" ||
		u.Extra["scopes"][0] != "openid" || u.Extra["example.com/team"][0] != "blue" {
		t.Errorf("user = %+v", u)
	}

	other := newTestCA(t, "other-ca")
	for name, r := range map[string]*http.Request{
		"no client certificate":     proxied(nil),
		"certificate of another CA": proxied(other.issue(t, "front-proxy-client", x509.ExtKeyUsageClientAuth)),
		"name not allowed":          proxied(ca.issue(t, "someone-else", x509.ExtKeyUsageClientAuth)),
		"server certificate":        proxied(ca.issue(t, "front-proxy-client", x509.ExtKeyUsageServerAuth)),
	} {
		if _, err := cfg.Authenticate(r); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("%s: %v", name, err)
		}
	}
	anonymous := proxied(ca.issue(t, "front-proxy-client", x509.ExtKeyUsageClientAuth))
	anonymous.Header.Del("X-Remote-User")
	if _, err := cfg.Authenticate(anonymous); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("without a user name: %v", err)
	}

	// Without allowed names, any certificate of the CA may proxy requests.
	data := extensionAuthData(ca)
	delete(data, "requestheader-allowed-names")
	open, _ := ParseRequestHeaderConfig(data)
	if _, err := open.Authenticate(proxied(ca.issue(t, "someone-else", x509.ExtKeyUsageClientAuth))); err != nil {
		t.Errorf("any name: %v", err)
	}

	for name, data := range map[string]map[string]string{
		"no CA":        {"requestheader-username-headers": `["X-Remote-User"]`},
		"invalid CA":   {"requestheader-client-ca-file": "garbage", "requestheader-username-headers": `["X-Remote-User"]`},
		"no user name": {"requestheader-client-ca-file": ca.pem},
		"invalid JSON": {"requestheader-client-ca-file": ca.pem, "requestheader-username-headers": `X-Remote-User`},
	} {
		if _, err := ParseRequestHeaderConfig(data); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestFrontProxyAuthenticatorReloads(t *testing.T) {
	first, second := newTestCA(t, "first"), newTestCA(t, "second")
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "extension-apiserver-authentication"},
		Data:       extensionAuthData(first),
	}
	c := fake.NewClientBuilder().WithObjects(cm).Build()
	a := &FrontProxyAuthenticator{Reader: c, Refresh: time.Nanosecond}
	ctx := context.Background()
	if _, err := a.Authenticate(proxied(first.issue(t, "front-proxy-client", x509.ExtKeyUsageClientAuth))); err != nil {
		t.Fatal(err)
	}

	// The CA rotates.
	cm.Data = extensionAuthData(second)
	if err := c.Update(ctx, cm); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	if _, err := a.Authenticate(proxied(second.issue(t, "front-proxy-client", x509.ExtKeyUsageClientAuth))); err != nil {
		t.Errorf("after rotation: %v", err)
	}

	// An invalid update keeps the last valid configuration.
	cm.Data = map[string]string{"requestheader-client-ca-file": "garbage"}
	if err := c.Update(ctx, cm); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	if _, err := a.Authenticate(proxied(second.issue(t, "front-proxy-client", x509.ExtKeyUsageClientAuth))); err != nil {
		t.Errorf("after an invalid update: %v", err)
	}

	missing := &FrontProxyAuthenticator{Reader: fake.NewClientBuilder().Build()}
	_, err := missing.Authenticate(proxied(first.issue(t, "front-proxy-client", x509.ExtKeyUsageClientAuth)))
	if err == nil || errors.Is(err, ErrUnauthenticated) {
		t.Errorf("without configuration: %v", err)
	}
}
