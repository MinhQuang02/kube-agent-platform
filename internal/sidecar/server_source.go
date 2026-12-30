package sidecar

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
)

// ConfigPath is the path of the server's configuration endpoint.
const ConfigPath = "/v1/sidecar/config"

// ServerSource receives configuration bundles from the platform server by long
// polling. It authenticates with the pod's projected service account token,
// which it reads again for every request because the kubelet rotates it.
//
// When the server is unreachable the sidecar keeps enforcing the last bundle
// it received.
type ServerSource struct {
	// URL is the base URL of the server.
	URL string
	// TokenFile holds the projected service account token.
	TokenFile string
	// CA is the PEM-encoded certificate authority of the server.
	CA []byte
	// Wait is the long-polling duration requested from the server.
	Wait   time.Duration
	Logger *slog.Logger

	client *http.Client
}

const (
	minBackoff = time.Second
	maxBackoff = 30 * time.Second
)

// Run implements Source.
func (s *ServerSource) Run(ctx context.Context, apply func(*config.Bundle) error) {
	log := s.Logger
	if log == nil {
		log = slog.Default()
	}
	if s.Wait <= 0 {
		s.Wait = 30 * time.Second
	}
	if err := s.init(); err != nil {
		log.Error("configuring the server connection failed", "error", err)
		return
	}

	version := ""
	backoff := minBackoff
	lastErr := ""
	for ctx.Err() == nil {
		bundle, err := s.fetch(ctx, version)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if err.Error() != lastErr {
				log.Error("fetching configuration failed", "error", err)
				lastErr = err.Error()
			}
			// Jitter spreads reconnections of many sidecars after an outage.
			delay := backoff/2 + rand.N(backoff/2+1)
			backoff = min(backoff*2, maxBackoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			continue
		}
		backoff, lastErr = minBackoff, ""
		if bundle != nil {
			version = bundle.Version
			// A rejected bundle is not requested again; the server sends the
			// next version when the configuration changes.
			_ = apply(bundle)
		}
	}
}

func (s *ServerSource) init() error {
	if s.client != nil {
		return nil
	}
	c, err := newServerClient(s.URL, s.CA, s.Wait+30*time.Second)
	if err != nil {
		return err
	}
	s.client = c
	return nil
}

// newServerClient returns an HTTP client for the server at serverURL that
// trusts the PEM-encoded ca, or the system roots if ca is empty.
func newServerClient(serverURL string, ca []byte, timeout time.Duration) (*http.Client, error) {
	u, err := url.Parse(serverURL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid server URL %q", serverURL)
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("server URL %q must use https", serverURL)
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if len(ca) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(ca) {
			return nil, errors.New("the server certificate authority contains no PEM certificate")
		}
		tlsConfig.RootCAs = pool
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: &http.Transport{TLSClientConfig: tlsConfig, Proxy: nil, ForceAttemptHTTP2: true},
	}, nil
}

// authorize sets the bearer token read from tokenFile. The file is read for
// every request because the kubelet rotates the token.
func authorize(req *http.Request, tokenFile string) error {
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		return fmt.Errorf("reading service account token: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	return nil
}

// fetch requests the configuration. It returns nil without an error if the
// known version is current.
func (s *ServerSource) fetch(ctx context.Context, known string) (*config.Bundle, error) {
	q := url.Values{"wait": {s.Wait.String()}, "features": {config.FeatureApprovals + "," + config.FeatureA2A}}
	if known != "" {
		q.Set("version", known)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(s.URL, "/")+ConfigPath+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	if err := authorize(req, s.TokenFile); err != nil {
		return nil, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("reading configuration: %w", err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return ParseBundle(body)
	case http.StatusNotModified:
		return nil, nil
	default:
		return nil, fmt.Errorf("server responded %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
}
