package server

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ExtensionAuthConfigMap is the ConfigMap in which the Kubernetes API server
// publishes how it authenticates to extension API servers.
var ExtensionAuthConfigMap = types.NamespacedName{Namespace: "kube-system", Name: "extension-apiserver-authentication"}

// +kubebuilder:rbac:groups="",resources=configmaps,resourceNames=extension-apiserver-authentication,verbs=get

// RequestHeaderConfig describes how the Kubernetes API server forwards the
// identity of the users whose requests it proxies to aggregated APIs.
type RequestHeaderConfig struct {
	// ClientCAs verify the API server's front proxy client certificate.
	ClientCAs *x509.CertPool
	// AllowedNames are the common names that the client certificate may
	// have; any name is allowed if empty.
	AllowedNames    []string
	UsernameHeaders []string
	UIDHeaders      []string
	GroupHeaders    []string
	ExtraPrefixes   []string
}

// ParseRequestHeaderConfig reads the front proxy settings from the data of
// the extension API server authentication ConfigMap.
func ParseRequestHeaderConfig(data map[string]string) (*RequestHeaderConfig, error) {
	ca := data["requestheader-client-ca-file"]
	if ca == "" {
		return nil, errors.New("the API server does not authenticate to extension API servers with a front proxy certificate")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(ca)) {
		return nil, errors.New("the front proxy client CA is not a PEM certificate")
	}
	c := &RequestHeaderConfig{ClientCAs: pool}
	for key, dst := range map[string]*[]string{
		"requestheader-allowed-names":        &c.AllowedNames,
		"requestheader-username-headers":     &c.UsernameHeaders,
		"requestheader-uid-headers":          &c.UIDHeaders,
		"requestheader-group-headers":        &c.GroupHeaders,
		"requestheader-extra-headers-prefix": &c.ExtraPrefixes,
	} {
		if v := data[key]; v != "" {
			if err := json.Unmarshal([]byte(v), dst); err != nil {
				return nil, fmt.Errorf("parsing %s: %w", key, err)
			}
		}
	}
	if len(c.UsernameHeaders) == 0 {
		return nil, errors.New("the API server does not forward user names to extension API servers")
	}
	return c, nil
}

// Authenticate returns the user of a request proxied by the Kubernetes API
// server, after verifying the API server's client certificate.
func (c *RequestHeaderConfig) Authenticate(r *http.Request) (*User, error) {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return nil, fmt.Errorf("%w: requests must be made through the Kubernetes API server", ErrUnauthenticated)
	}
	leaf := r.TLS.PeerCertificates[0]
	intermediates := x509.NewCertPool()
	for _, cert := range r.TLS.PeerCertificates[1:] {
		intermediates.AddCert(cert)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots:         c.ClientCAs,
		Intermediates: intermediates,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		return nil, fmt.Errorf("%w: the client certificate is not issued by the front proxy CA: %w", ErrUnauthenticated, err)
	}
	if len(c.AllowedNames) > 0 && !slices.Contains(c.AllowedNames, leaf.Subject.CommonName) {
		return nil, fmt.Errorf("%w: client certificate %q is not allowed to proxy requests", ErrUnauthenticated, leaf.Subject.CommonName)
	}
	u := &User{Name: firstHeader(r.Header, c.UsernameHeaders), UID: firstHeader(r.Header, c.UIDHeaders)}
	if u.Name == "" {
		return nil, fmt.Errorf("%w: the proxied request does not name a user", ErrUnauthenticated)
	}
	for _, h := range c.GroupHeaders {
		u.Groups = append(u.Groups, r.Header.Values(h)...)
	}
	for name, values := range r.Header {
		for _, prefix := range c.ExtraPrefixes {
			suffix, ok := cutPrefixFold(name, prefix)
			if !ok || suffix == "" {
				continue
			}
			key, err := url.PathUnescape(suffix)
			if err != nil {
				key = suffix
			}
			if u.Extra == nil {
				u.Extra = map[string]authorizationv1.ExtraValue{}
			}
			key = strings.ToLower(key)
			u.Extra[key] = append(u.Extra[key], values...)
		}
	}
	return u, nil
}

func firstHeader(h http.Header, names []string) string {
	for _, name := range names {
		if v := h.Get(name); v != "" {
			return v
		}
	}
	return ""
}

func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) < len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
		return "", false
	}
	return s[len(prefix):], true
}

// FrontProxyAuthenticator authenticates requests proxied by the Kubernetes API
// server, reading the front proxy settings from the cluster and refreshing
// them periodically.
type FrontProxyAuthenticator struct {
	// Reader reads the extension API server authentication ConfigMap; it
	// should not be backed by a cache.
	Reader  client.Reader
	Refresh time.Duration

	mu      sync.Mutex
	config  *RequestHeaderConfig
	loaded  time.Time
	loadErr error
}

// Authenticate returns the user of a proxied request.
func (a *FrontProxyAuthenticator) Authenticate(r *http.Request) (*User, error) {
	cfg, err := a.current(r.Context())
	if err != nil {
		return nil, err
	}
	return cfg.Authenticate(r)
}

func (a *FrontProxyAuthenticator) current(ctx context.Context) (*RequestHeaderConfig, error) {
	refresh := a.Refresh
	if refresh <= 0 {
		refresh = time.Minute
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.loaded.IsZero() && time.Since(a.loaded) < refresh {
		return a.config, a.loadErr
	}
	cm := &corev1.ConfigMap{}
	err := a.Reader.Get(ctx, ExtensionAuthConfigMap, cm)
	var cfg *RequestHeaderConfig
	if err == nil {
		cfg, err = ParseRequestHeaderConfig(cm.Data)
	}
	if err != nil {
		err = fmt.Errorf("reading the front proxy configuration: %w", err)
		if a.config != nil {
			// Keep the last valid configuration and retry soon.
			a.loaded = time.Now().Add(-refresh + 5*time.Second)
			return a.config, nil
		}
		a.loaded, a.loadErr = time.Now().Add(-refresh+5*time.Second), err
		return nil, err
	}
	a.config, a.loaded, a.loadErr = cfg, time.Now(), nil
	return cfg, nil
}
