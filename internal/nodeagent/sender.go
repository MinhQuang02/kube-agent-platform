package nodeagent

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// EventsPath is the path of the server's runtime event endpoint.
const EventsPath = "/v1/node/runtime-events"

// caTTL is how long the server's certificate authority is cached. It is read
// again sooner when the server's certificate cannot be verified.
const caTTL = 5 * time.Minute

// RejectedError reports a batch that the server refused for a reason that
// sending it again does not change.
type RejectedError struct {
	Status  int
	Message string
}

func (e *RejectedError) Error() string {
	return fmt.Sprintf("server responded %d: %s", e.Status, e.Message)
}

// HTTPSender delivers runtime events to the server, authenticated with a
// projected service account token.
type HTTPSender struct {
	// URL is the base URL of the server; it must use https.
	URL string
	// TokenFile holds the projected service account token. It is read for
	// every request because the kubelet rotates it.
	TokenFile string
	// CA returns the PEM-encoded certificate authority of the server. It is
	// called when the cached authority is older than five minutes or the
	// server's certificate could not be verified with it.
	CA      func(ctx context.Context) ([]byte, error)
	Timeout time.Duration

	mu       sync.Mutex
	client   *http.Client
	caPEM    []byte
	loadedAt time.Time
	now      func() time.Time
}

// Send implements Sender.
func (s *HTTPSender) Send(ctx context.Context, events []event.RuntimeEvent) error {
	endpoint, err := s.endpoint()
	if err != nil {
		return &RejectedError{Message: err.Error()}
	}
	body, err := json.Marshal(events)
	if err != nil {
		return &RejectedError{Message: err.Error()}
	}
	client, err := s.httpClient(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return &RejectedError{Message: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	token, err := os.ReadFile(s.TokenFile)
	if err != nil {
		return fmt.Errorf("reading service account token: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	resp, err := client.Do(req)
	if err != nil {
		var verification *tls.CertificateVerificationError
		if errors.As(err, &verification) {
			s.invalidate()
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusRequestEntityTooLarge:
		return &RejectedError{Status: resp.StatusCode, Message: strings.TrimSpace(string(msg))}
	default:
		// Authentication and authorization failures can be transient, such
		// as while a token is renewed or the server's caches sync.
		return fmt.Errorf("server responded %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
}

func (s *HTTPSender) endpoint() (string, error) {
	u, err := url.Parse(s.URL)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid server URL %q", s.URL)
	}
	if u.Scheme != "https" {
		return "", fmt.Errorf("server URL %q must use https", s.URL)
	}
	return strings.TrimSuffix(s.URL, "/") + EventsPath, nil
}

// httpClient returns a client that trusts the current certificate authority.
func (s *HTTPSender) httpClient(ctx context.Context) (*http.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	if s.client != nil && now().Sub(s.loadedAt) < caTTL {
		return s.client, nil
	}
	ca, err := s.CA(ctx)
	if err != nil {
		if s.client != nil {
			// Keep using the known authority while it cannot be read.
			return s.client, nil
		}
		return nil, fmt.Errorf("reading the server certificate authority: %w", err)
	}
	s.loadedAt = now()
	if s.client != nil && bytes.Equal(ca, s.caPEM) {
		return s.client, nil
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("the server certificate authority contains no PEM certificate")
	}
	if s.client != nil {
		s.client.CloseIdleConnections()
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	s.caPEM = ca
	s.client = &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool},
			Proxy:             nil,
			ForceAttemptHTTP2: true,
		},
	}
	return s.client, nil
}

func (s *HTTPSender) invalidate() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadedAt = time.Time{}
}

// ConfigMapGetter reads ConfigMaps.
type ConfigMapGetter interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.ConfigMap, error)
}

// ConfigMapCA returns a function that reads a certificate authority from a key
// of a ConfigMap.
func ConfigMapCA(configMaps ConfigMapGetter, name, key string) func(context.Context) ([]byte, error) {
	return func(ctx context.Context) ([]byte, error) {
		cm, err := configMaps.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		ca := cm.Data[key]
		if ca == "" {
			return nil, fmt.Errorf("ConfigMap %s has no %s", name, key)
		}
		return []byte(ca), nil
	}
}

// FileCA returns a function that reads a certificate authority from a file.
func FileCA(path string) func(context.Context) ([]byte, error) {
	return func(context.Context) ([]byte, error) { return os.ReadFile(path) }
}
