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
	u, err := url.Parse(s.URL)
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid server URL %q", s.URL)
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if u.Scheme != "https" {
		return fmt.Errorf("server URL %q must use https", s.URL)
	}
	if len(s.CA) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(s.CA) {
			return errors.New("the server certificate authority contains no PEM certificate")
		}
		tlsConfig.RootCAs = pool
	}
	s.client = &http.Client{
		Timeout:   s.Wait + 30*time.Second,
		Transport: &http.Transport{TLSClientConfig: tlsConfig, Proxy: nil, ForceAttemptHTTP2: true},
	}
	return nil
}

// fetch requests the configuration. It returns nil without an error if the
// known version is current.
func (s *ServerSource) fetch(ctx context.Context, known string) (*config.Bundle, error) {
	token, err := os.ReadFile(s.TokenFile)
	if err != nil {
		return nil, fmt.Errorf("reading service account token: %w", err)
	}
	q := url.Values{"wait": {s.Wait.String()}}
	if known != "" {
		q.Set("version", known)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(s.URL, "/")+ConfigPath+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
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
