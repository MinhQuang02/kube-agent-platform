package nodeagent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

func serverCA(srv *httptest.Server) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
}

func tokenFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("node-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHTTPSenderDeliversEvents(t *testing.T) {
	var received []event.RuntimeEvent
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != EventsPath {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer node-token" {
			t.Errorf("Authorization = %q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	var loads atomic.Int32
	s := &HTTPSender{URL: srv.URL + "/", TokenFile: tokenFile(t), CA: func(context.Context) ([]byte, error) {
		loads.Add(1)
		return serverCA(srv), nil
	}}
	events := []event.RuntimeEvent{{ID: "rt-1", Kind: event.KindProcessExec, Namespace: "team-a", Pod: "p"}}
	for range 3 {
		if err := s.Send(context.Background(), events); err != nil {
			t.Fatal(err)
		}
	}
	if len(received) != 1 || received[0].ID != "rt-1" {
		t.Errorf("received %+v", received)
	}
	if n := loads.Load(); n != 1 {
		t.Errorf("certificate authority read %d times", n)
	}
}

func TestHTTPSenderReloadsTheCertificateAuthority(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	// httptest servers share one certificate, so another authority is made.
	other, err := certs.NewCA("other", time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	current := other.Cert
	now := time.Now()
	s := &HTTPSender{URL: srv.URL, TokenFile: tokenFile(t), now: func() time.Time { return now },
		CA: func(context.Context) ([]byte, error) { return current, nil }}
	err = s.Send(context.Background(), nil)
	var verification *tls.CertificateVerificationError
	if err == nil || !errors.As(err, &verification) {
		t.Fatalf("Send with the wrong authority = %v", err)
	}
	// After a verification failure the authority is read again at once.
	current = serverCA(srv)
	if err := s.Send(context.Background(), nil); err != nil {
		t.Fatalf("Send after the authority changed: %v", err)
	}

	// An authority that cannot be read keeps the known one in use.
	s.CA = func(context.Context) ([]byte, error) { return nil, errors.New("forbidden") }
	now = now.Add(2 * caTTL)
	if err := s.Send(context.Background(), nil); err != nil {
		t.Errorf("Send while the authority cannot be read: %v", err)
	}
}

func TestHTTPSenderErrors(t *testing.T) {
	status := http.StatusBadRequest
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", status)
	}))
	defer srv.Close()
	ca := func(context.Context) ([]byte, error) { return serverCA(srv), nil }
	s := &HTTPSender{URL: srv.URL, TokenFile: tokenFile(t), CA: ca}

	var rejected *RejectedError
	if err := s.Send(context.Background(), nil); !errors.As(err, &rejected) || rejected.Status != 400 {
		t.Errorf("400: %v", err)
	}
	status = http.StatusServiceUnavailable
	if err := s.Send(context.Background(), nil); err == nil || errors.As(err, &rejected) {
		t.Errorf("503 should be retried: %v", err)
	}
	status = http.StatusForbidden
	if err := s.Send(context.Background(), nil); err == nil || errors.As(err, &rejected) {
		t.Errorf("403 should be retried: %v", err)
	}

	plain := &HTTPSender{URL: "http://kap-server", TokenFile: tokenFile(t), CA: ca}
	if err := plain.Send(context.Background(), nil); !errors.As(err, &rejected) {
		t.Errorf("http URL: %v", err)
	}
	missing := &HTTPSender{URL: srv.URL, TokenFile: filepath.Join(t.TempDir(), "missing"), CA: ca}
	if err := missing.Send(context.Background(), nil); err == nil {
		t.Error("Send without a token succeeded")
	}
	noCA := &HTTPSender{URL: srv.URL, TokenFile: tokenFile(t), CA: func(context.Context) ([]byte, error) {
		return []byte("not a certificate"), nil
	}}
	if err := noCA.Send(context.Background(), nil); err == nil {
		t.Error("Send without a valid authority succeeded")
	}
}

func TestConfigMapCA(t *testing.T) {
	clientset := fake.NewClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "kap-server-ca", Namespace: "kap-system"},
		Data:       map[string]string{"ca.crt": "PEM"},
	}, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "empty", Namespace: "kap-system"}})
	cms := clientset.CoreV1().ConfigMaps("kap-system")
	if ca, err := ConfigMapCA(cms, "kap-server-ca", "ca.crt")(context.Background()); err != nil || string(ca) != "PEM" {
		t.Errorf("CA = %q, %v", ca, err)
	}
	if _, err := ConfigMapCA(cms, "empty", "ca.crt")(context.Background()); err == nil {
		t.Error("empty ConfigMap returned no error")
	}
	if _, err := ConfigMapCA(cms, "missing", "ca.crt")(context.Background()); err == nil {
		t.Error("missing ConfigMap returned no error")
	}
}
