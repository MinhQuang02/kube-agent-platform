// Package console serves the web console: its single-page application, and a
// backend that forwards the application's requests to the Kubernetes API
// server with the signed-in user's credential.
package console

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AuthMode is how users authenticate to the console.
type AuthMode string

const (
	// AuthToken signs users in with a bearer token that the API server
	// accepts, kept in an encrypted session cookie.
	AuthToken AuthMode = "token"
	// AuthHeader takes the user's bearer token from the Authorization header
	// that an authenticating proxy in front of the console sets.
	AuthHeader AuthMode = "header"
)

// csrfHeader must be set on API requests. Browsers send custom headers across
// origins only after a CORS preflight, which the console never approves.
const csrfHeader = "X-KAP-Console"

// Defaults of Options.
const (
	DefaultSessionTTL      = 8 * time.Hour
	DefaultMaxAuditRecords = 200000
)

// Options configures a Server.
type Options struct {
	// APIServer is the URL of the Kubernetes API server.
	APIServer *url.URL
	// Transport reaches the API server. It must not add credentials of its
	// own: the console authenticates every request as its user.
	Transport http.RoundTripper
	Auth      AuthMode
	// SessionKey encrypts session cookies; required in token mode. Replicas
	// must share it.
	SessionKey []byte
	SessionTTL time.Duration
	// InsecureCookies omits the Secure attribute of session cookies, for
	// development over plain HTTP on hosts other than localhost.
	InsecureCookies bool
	// AuditKeys returns the trusted audit public keys, by key ID.
	AuditKeys func(ctx context.Context) (map[string]ed25519.PublicKey, error)
	// MaxAuditRecords is the longest audit chain the console verifies.
	MaxAuditRecords int
	// Assets is the application's build output.
	Assets  fs.FS
	Version string
	Now     func() time.Time
	Logger  *slog.Logger
}

// Server serves the console.
type Server struct {
	o      Options
	codec  *sessionCodec
	proxy  *httputil.ReverseProxy
	client *http.Client
}

// New returns a console server.
func New(o Options) (*Server, error) {
	if o.APIServer == nil || o.Transport == nil {
		return nil, errors.New("the API server and its transport are required")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.SessionTTL <= 0 {
		o.SessionTTL = DefaultSessionTTL
	}
	if o.MaxAuditRecords <= 0 {
		o.MaxAuditRecords = DefaultMaxAuditRecords
	}
	s := &Server{
		o:      o,
		client: &http.Client{Transport: o.Transport, Timeout: 30 * time.Second},
	}
	var ended *http.Cookie
	if o.Auth == AuthToken {
		ended = clearedSessionCookie(!o.InsecureCookies)
	}
	s.proxy = newKubeProxy(o.APIServer, o.Transport, ended)
	switch o.Auth {
	case AuthToken:
		codec, err := newSessionCodec(o.SessionKey, o.Now)
		if err != nil {
			return nil, err
		}
		s.codec = codec
	case AuthHeader:
	default:
		return nil, fmt.Errorf("unknown authentication mode %q", o.Auth)
	}
	return s, nil
}

// Handler returns the console's HTTP handler.
func (s *Server) Handler() http.Handler {
	api := http.NewServeMux()
	api.HandleFunc("GET /api/config", s.config)
	api.HandleFunc("GET /api/session", s.getSession)
	api.HandleFunc("POST /api/session", s.createSession)
	api.HandleFunc("DELETE /api/session", s.deleteSession)
	api.HandleFunc("GET /api/audit/verify", s.verifyAudit)
	api.HandleFunc(kubePrefix+"/", s.forward)
	api.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound, "not found")
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.Handle("/api/", s.guard(api))
	mux.Handle("/", s.assets())
	return securityHeaders(mux)
}

// guard rejects cross-site API requests.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			writeStatus(w, http.StatusForbidden, metav1.StatusReasonForbidden, "cross-site requests are not accepted")
			return
		}
		if r.Header.Get(csrfHeader) == "" {
			writeStatus(w, http.StatusForbidden, metav1.StatusReasonForbidden, "the "+csrfHeader+" header is required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

type configResponse struct {
	Auth    AuthMode `json:"auth"`
	Version string   `json:"version"`
}

func (s *Server) config(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, configResponse{Auth: s.o.Auth, Version: s.o.Version})
}

// User is the signed-in user.
type User struct {
	Username string   `json:"username"`
	Groups   []string `json:"groups,omitempty"`
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	if s.o.Auth == AuthToken {
		sess, err := s.codec.read(r)
		if err != nil {
			writeStatus(w, http.StatusUnauthorized, metav1.StatusReasonUnauthorized, "not signed in")
			return
		}
		writeJSON(w, http.StatusOK, User{Username: sess.User, Groups: sess.Groups})
		return
	}
	token, ok := s.token(w, r)
	if !ok {
		return
	}
	user, err := s.review(r.Context(), token)
	if err != nil {
		s.reviewFailed(w, err)
		return
	}
	writeJSON(w, http.StatusOK, user)
}

type signIn struct {
	Token string `json:"token"`
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	if s.o.Auth != AuthToken {
		writeStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed, "users are signed in by the authenticating proxy")
		return
	}
	var in signIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxForwardedBody)).Decode(&in); err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "the request must be a JSON object with a token")
		return
	}
	token := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(in.Token), "Bearer "))
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "a bearer token is required")
		return
	}
	user, err := s.review(r.Context(), token)
	if err != nil {
		s.o.Logger.Info("sign-in rejected", "error", err)
		s.reviewFailed(w, err)
		return
	}
	expires := s.o.Now().Add(s.o.SessionTTL)
	value, err := s.codec.encode(&session{Token: token, User: user.Username, Groups: user.Groups, Expires: expires})
	if errors.Is(err, errTokenTooLarge) {
		writeStatus(w, http.StatusRequestEntityTooLarge, metav1.StatusReasonRequestEntityTooLarge, err.Error())
		return
	} else if err != nil {
		writeStatus(w, http.StatusInternalServerError, metav1.StatusReasonInternalError, "the session could not be created")
		return
	}
	http.SetCookie(w, sessionCookie(value, expires, !s.o.InsecureCookies))
	s.o.Logger.Info("user signed in", "user", user.Username)
	writeJSON(w, http.StatusOK, user)
}

func (s *Server) deleteSession(w http.ResponseWriter, _ *http.Request) {
	if s.o.Auth == AuthToken {
		http.SetCookie(w, clearedSessionCookie(!s.o.InsecureCookies))
	}
	w.WriteHeader(http.StatusNoContent)
}

// token returns the credential of a request's user, or writes an error.
func (s *Server) token(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.o.Auth == AuthToken {
		sess, err := s.codec.read(r)
		if err != nil {
			writeStatus(w, http.StatusUnauthorized, metav1.StatusReasonUnauthorized, "not signed in")
			return "", false
		}
		return sess.Token, true
	}
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
		writeStatus(w, http.StatusUnauthorized, metav1.StatusReasonUnauthorized, "the request has no bearer token")
		return "", false
	}
	return strings.TrimSpace(token), true
}

func (s *Server) forward(w http.ResponseWriter, r *http.Request) {
	kubePath := strings.TrimPrefix(r.URL.Path, kubePrefix)
	if ok, reason := forwarded(r.Method, kubePath, r.Header.Get("Content-Type"), r.URL.Query()); !ok {
		writeStatus(w, http.StatusForbidden, metav1.StatusReasonForbidden, reason)
		return
	}
	token, ok := s.token(w, r)
	if !ok {
		return
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxForwardedBody)
	}
	s.proxy.ServeHTTP(w, r.WithContext(withToken(r.Context(), token)))
}

// errRejected reports a token that the API server does not accept.
var errRejected = errors.New("the token was not accepted by the Kubernetes API server")

// review returns the user that the API server authenticates with a token.
func (s *Server) review(ctx context.Context, token string) (*User, error) {
	body, _ := json.Marshal(authenticationv1.SelfSubjectReview{
		TypeMeta: metav1.TypeMeta{APIVersion: "authentication.k8s.io/v1", Kind: "SelfSubjectReview"},
	})
	var review authenticationv1.SelfSubjectReview
	status, err := s.kube(ctx, token, http.MethodPost, "/apis/authentication.k8s.io/v1/selfsubjectreviews", body, &review)
	switch {
	case status == http.StatusUnauthorized:
		return nil, errRejected
	case err != nil:
		return nil, err
	}
	info := review.Status.UserInfo
	if info.Username == "" {
		return nil, errRejected
	}
	return &User{Username: info.Username, Groups: info.Groups}, nil
}

func (s *Server) reviewFailed(w http.ResponseWriter, err error) {
	if errors.Is(err, errRejected) {
		writeStatus(w, http.StatusUnauthorized, metav1.StatusReasonUnauthorized, err.Error())
		return
	}
	s.o.Logger.Error("reviewing a token failed", "error", err)
	writeStatus(w, http.StatusBadGateway, metav1.StatusReasonServiceUnavailable, "the Kubernetes API server could not review the token")
}

// apiError is an error response of the API server.
type apiError struct {
	status metav1.Status
}

func (e *apiError) Error() string { return e.status.Message }

// kube sends a request to the API server as the token's user and decodes a
// successful response into out. It returns the response status.
func (s *Server) kube(ctx context.Context, token, method, p string, body []byte, out any) (int, error) {
	u := *s.o.APIServer
	p, u.RawQuery, _ = strings.Cut(p, "?")
	u.Path = strings.TrimSuffix(u.Path, "/") + p
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode/100 != 2 {
		st := metav1.Status{Code: int32(resp.StatusCode), Message: http.StatusText(resp.StatusCode)}
		_ = json.Unmarshal(data, &st)
		return resp.StatusCode, &apiError{status: st}
	}
	return resp.StatusCode, json.Unmarshal(data, out)
}

// assets serves the application, and its entry page for the paths of the
// application's routes.
func (s *Server) assets() http.Handler {
	files := s.o.Assets
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name != "" && name != "index.html" && files != nil {
			if info, err := fs.Stat(files, name); err == nil && !info.IsDir() {
				if strings.HasPrefix(name, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				http.ServeFileFS(w, r, files, name)
				return
			}
			if path.Ext(name) != "" {
				http.NotFound(w, r)
				return
			}
		}
		var index []byte
		if files != nil {
			index, _ = fs.ReadFile(files, "index.html")
		}
		if index == nil {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("The console was built without its web application. Build it with `make web` and rebuild the console.\n"))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(index)
	})
}

// contentSecurityPolicy allows the application's own scripts only. Inline
// styles are allowed for the graph library, which positions nodes with them.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'none'; " +
	"frame-ancestors 'none'; form-action 'self'"

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeStatus(w http.ResponseWriter, code int, reason metav1.StatusReason, message string) {
	writeJSON(w, code, metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status:   metav1.StatusFailure,
		Reason:   reason,
		Message:  message,
		Code:     int32(code),
	})
}
