package sidecar

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Server is a sidecar's access to the platform server. The clients of a sidecar
// share it, so that each sidecar holds a single HTTP/2 connection.
type Server struct {
	url       string
	tokenFile string
	transport *http.Transport
}

const (
	dialTimeout = 5 * time.Second
	// A connection on which the server was silent for this long is checked. Without
	// the check, requests would use the connection to a lost server until the kernel
	// gives it up, which takes minutes.
	serverPingInterval = 10 * time.Second
	serverPingTimeout  = 5 * time.Second
)

// NewServer returns the access to the server at serverURL. Its certificate is
// verified with the PEM-encoded ca, or the system roots if ca is empty. tokenFile
// holds the pod's projected service account token.
func NewServer(serverURL, tokenFile string, ca []byte) (*Server, error) {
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
	return &Server{
		url:       strings.TrimSuffix(serverURL, "/"),
		tokenFile: tokenFile,
		transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: dialTimeout}).DialContext,
			TLSClientConfig:     tlsConfig,
			TLSHandshakeTimeout: dialTimeout,
			ForceAttemptHTTP2:   true,
			HTTP2:               &http.HTTP2Config{SendPingTimeout: serverPingInterval, PingTimeout: serverPingTimeout},
		},
	}, nil
}

// client returns an HTTP client whose requests end after the timeout.
func (s *Server) client(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: s.transport}
}

const (
	// shutdownTimeout is how long a sidecar tries to deliver its last reports. It
	// suffices to notice a lost server and to reach another one, and is shorter than
	// the default termination grace period of pods.
	shutdownTimeout       = 25 * time.Second
	shutdownRetryInterval = time.Second
)

// statusError is a response of the server other than success.
type statusError struct {
	code            int
	status, message string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("server responded %s: %s", e.status, e.message)
}

// refused returns whether the server will not accept the request at another time
// either.
func (e *statusError) refused() bool {
	return e.code >= 400 && e.code < 500 && e.code != http.StatusTooManyRequests
}

// authorize sets the bearer token of a request. The file is read for every request
// because the kubelet rotates the token.
func (s *Server) authorize(req *http.Request) error {
	token, err := os.ReadFile(s.tokenFile)
	if err != nil {
		return fmt.Errorf("reading service account token: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	return nil
}
