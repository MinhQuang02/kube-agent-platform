package console

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
)

const goodToken = "good-token"

// fakeAPIServer authenticates goodToken as alice and records the requests it
// receives.
type fakeAPIServer struct {
	mu       sync.Mutex
	requests []*http.Request
	chain    []audit.Record
	cps      []audit.Checkpoint
	// revoked makes the server reject goodToken, as it does an expired token.
	revoked bool
}

func (f *fakeAPIServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Clone(context.Background()))
	revoked := f.revoked
	f.mu.Unlock()
	if revoked || r.Header.Get("Authorization") != "Bearer "+goodToken {
		writeStatus(w, http.StatusUnauthorized, metav1.StatusReasonUnauthorized, "Unauthorized")
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/apis/authentication.k8s.io/v1/selfsubjectreviews":
		writeJSON(w, http.StatusCreated, authenticationv1.SelfSubjectReview{
			Status: authenticationv1.SelfSubjectReviewStatus{UserInfo: authenticationv1.UserInfo{
				Username: "alice", Groups: []string{"team-a", "system:authenticated"},
			}},
		})
	case r.URL.Path == "/apis/records.kap.dev/v1beta1/namespaces/team-a/agents/triage/audit":
		page := recordsv1beta1.AuditChain{ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: "team-a"}}
		if from := r.URL.Query().Get("from"); from == "" {
			page.Records, page.Checkpoints, page.Next = f.chain[:2], f.cps, 3
		} else if n, _ := strconv.Atoi(from); n == 3 {
			page.Records = f.chain[2:]
		}
		writeJSON(w, http.StatusOK, page)
	case r.URL.Path == "/apis/records.kap.dev/v1beta1/namespaces/team-b/agents/billing/audit":
		writeStatus(w, http.StatusForbidden, metav1.StatusReasonForbidden, `User "alice" cannot get resource "agents/audit"`)
	default:
		writeJSON(w, http.StatusOK, map[string]string{"path": r.URL.Path, "query": r.URL.RawQuery, "method": r.Method})
	}
}

func (f *fakeAPIServer) last() *http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[len(f.requests)-1]
}

type testConsole struct {
	api     *fakeAPIServer
	handler http.Handler
	now     time.Time
	key     ed25519.PrivateKey
}

func newTestConsole(t *testing.T, mode AuthMode, mutate ...func(*Options)) *testConsole {
	t.Helper()
	tc := &testConsole{api: &fakeAPIServer{}, now: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tc.key = key
	var prev audit.Hash
	for i := int64(1); i <= 3; i++ {
		data := json.RawMessage(fmt.Sprintf(`{"id":"s%d","kind":"ModelCall"}`, i))
		hash, err := audit.RecordHash(prev, i, data)
		if err != nil {
			t.Fatal(err)
		}
		tc.api.chain = append(tc.api.chain, audit.Record{Seq: i, PrevHash: prev, Hash: hash, StepTime: tc.now, Data: data})
		prev = hash
	}
	cp := audit.Checkpoint{Namespace: "team-a", Agent: "triage", Seq: 3, Hash: prev, Time: tc.now.Add(time.Minute)}
	cp.Sign(key)
	tc.api.cps = []audit.Checkpoint{cp}

	upstream := httptest.NewServer(tc.api)
	t.Cleanup(upstream.Close)
	u, _ := url.Parse(upstream.URL)
	o := Options{
		APIServer:  u,
		Transport:  http.DefaultTransport,
		Auth:       mode,
		SessionKey: make([]byte, SessionKeySize),
		AuditKeys: func(context.Context) (map[string]ed25519.PublicKey, error) {
			return map[string]ed25519.PublicKey{audit.KeyID(pub): pub}, nil
		},
		Assets: fstest.MapFS{
			"index.html":    {Data: []byte("<!doctype html><title>console</title>")},
			"assets/app.js": {Data: []byte("console.log(1)")},
			"favicon.svg":   {Data: []byte("<svg/>")},
		},
		Version: "test",
		Now:     func() time.Time { return tc.now },
	}
	for _, m := range mutate {
		m(&o)
	}
	srv, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	tc.handler = srv.Handler()
	return tc
}

func (tc *testConsole) do(method, path, body string, header ...string) *httptest.ResponseRecorder {
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Add(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	tc.handler.ServeHTTP(w, req)
	return w
}

// signIn signs in with goodToken and returns the session cookie header.
func (tc *testConsole) signIn(t *testing.T) string {
	t.Helper()
	w := tc.do(http.MethodPost, "/api/session", `{"token":"`+goodToken+`"}`, csrfHeader, "1", "Content-Type", "application/json")
	if w.Code != http.StatusOK {
		t.Fatalf("sign-in: %d %s", w.Code, w.Body)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %v", cookies)
	}
	return cookies[0].Name + "=" + cookies[0].Value
}

func TestSignInAndForward(t *testing.T) {
	tc := newTestConsole(t, AuthToken)

	if w := tc.do(http.MethodGet, "/api/config", "", csrfHeader, "1"); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"auth":"token"`) {
		t.Errorf("config: %d %s", w.Code, w.Body)
	}
	if w := tc.do(http.MethodGet, "/api/session", "", csrfHeader, "1"); w.Code != http.StatusUnauthorized {
		t.Errorf("session before sign-in: %d", w.Code)
	}
	for _, body := range []string{`{"token":"wrong"}`, `{"token":""}`, `not json`, `{"token":"a b"}`} {
		w := tc.do(http.MethodPost, "/api/session", body, csrfHeader, "1")
		if w.Code != http.StatusUnauthorized && w.Code != http.StatusBadRequest {
			t.Errorf("sign-in with %s: %d", body, w.Code)
		}
		if len(w.Result().Cookies()) != 0 {
			t.Errorf("sign-in with %s set a cookie", body)
		}
	}

	w := tc.do(http.MethodPost, "/api/session", `{"token":"Bearer `+goodToken+`"}`, csrfHeader, "1")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"username":"alice"`) {
		t.Fatalf("sign-in: %d %s", w.Code, w.Body)
	}
	c := w.Result().Cookies()[0]
	if c.Name != SessionCookieName || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode ||
		c.Path != "/" || !c.Expires.Equal(tc.now.Add(DefaultSessionTTL).Truncate(time.Second)) {
		t.Errorf("cookie = %+v", c)
	}
	if strings.Contains(c.Value, goodToken) {
		t.Error("the cookie holds the token in clear")
	}
	cookie := c.Name + "=" + c.Value

	if w := tc.do(http.MethodGet, "/api/session", "", csrfHeader, "1", "Cookie", cookie); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"groups":["team-a","system:authenticated"]`) {
		t.Errorf("session: %d %s", w.Code, w.Body)
	}

	w = tc.do(http.MethodGet, "/api/k8s/apis/kap.dev/v1beta1/namespaces/team-a/agents?limit=10", "",
		csrfHeader, "1", "Cookie", cookie, "Impersonate-User", "admin", "Impersonate-Group", "system:masters",
		"X-Remote-User", "admin", "Authorization", "Bearer stolen")
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("forward: %d %s", w.Code, w.Body)
	}
	got := tc.api.last()
	if got.URL.Path != "/apis/kap.dev/v1beta1/namespaces/team-a/agents" || got.URL.RawQuery != "limit=10" {
		t.Errorf("forwarded %s?%s", got.URL.Path, got.URL.RawQuery)
	}
	if got.Header.Get("Authorization") != "Bearer "+goodToken {
		t.Errorf("forwarded authorization %q", got.Header.Get("Authorization"))
	}
	for _, h := range []string{"Cookie", "Impersonate-User", "Impersonate-Group", "X-Remote-User", csrfHeader} {
		if got.Header.Get(h) != "" {
			t.Errorf("the %s header was forwarded", h)
		}
	}

	w = tc.do(http.MethodDelete, "/api/session", "", csrfHeader, "1", "Cookie", cookie)
	if w.Code != http.StatusNoContent || len(w.Result().Cookies()) != 1 || w.Result().Cookies()[0].MaxAge >= 0 {
		t.Errorf("sign-out: %d %v", w.Code, w.Result().Cookies())
	}
}

func TestForwardedRequests(t *testing.T) {
	tc := newTestConsole(t, AuthToken)
	cookie := tc.signIn(t)
	for _, tt := range []struct {
		method, path, contentType string
		want                      int
	}{
		{"GET", "/api/v1/namespaces", "", http.StatusOK},
		{"GET", "/api/v1/namespaces/team-a/pods", "", http.StatusOK},
		{"GET", "/api/v1/namespaces/team-a/pods/triage-abc", "", http.StatusOK},
		{"GET", "/api/v1/events", "", http.StatusOK},
		{"GET", "/apis/records.kap.dev/v1beta1/namespaces/team-a/agents/triage/runs/run-1", "", http.StatusOK},
		{"GET", "/apis/kap.dev/v1beta1/agentpolicies", "", http.StatusOK},
		{"PATCH", "/apis/kap.dev/v1beta1/namespaces/team-a/agents/triage", "application/merge-patch+json", http.StatusOK},
		{"POST", "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", "application/json", http.StatusOK},
		{"PUT", "/apis/records.kap.dev/v1beta1/namespaces/team-a/approvals/3f9c2a7b/approval", "application/json", http.StatusOK},
		{"POST", "/apis/records.kap.dev/v1beta1/namespaces/team-a/policysimulations", "application/json", http.StatusOK},
		{"POST", "/apis/records.kap.dev/v1beta1/namespaces/team-a/policysimulations", "text/plain", http.StatusForbidden},
		{"POST", "/apis/kap.dev/v1beta1/namespaces/team-a/agentpolicies", "application/json", http.StatusForbidden},
		{"PUT", "/apis/records.kap.dev/v1beta1/namespaces/team-a/approvals/3f9c2a7b", "application/json", http.StatusForbidden},
		{"PUT", "/apis/records.kap.dev/v1beta1/namespaces/team-a/approvals/3f9c2a7b/approval", "text/plain", http.StatusForbidden},
		{"GET", "/api/v1/namespaces/team-a/secrets", "", http.StatusForbidden},
		{"GET", "/api/v1/namespaces/team-a/secrets/key", "", http.StatusForbidden},
		{"GET", "/api/v1/namespaces/team-a/pods/triage-abc/log", "", http.StatusForbidden},
		{"POST", "/api/v1/namespaces/team-a/pods/triage-abc/exec", "application/json", http.StatusForbidden},
		{"GET", "/api/v1/namespaces/team-a/configmaps", "", http.StatusForbidden},
		{"PATCH", "/apis/kap.dev/v1beta1/namespaces/team-a/agents/triage", "application/json-patch+json", http.StatusForbidden},
		{"PATCH", "/apis/kap.dev/v1beta1/namespaces/team-a/agentpolicies/p", "application/merge-patch+json", http.StatusForbidden},
		{"DELETE", "/apis/kap.dev/v1beta1/namespaces/team-a/agents/triage", "", http.StatusForbidden},
		{"PUT", "/apis/kap.dev/v1beta1/namespaces/team-a/agents/triage", "application/json", http.StatusForbidden},
		{"POST", "/apis/authorization.k8s.io/v1/subjectaccessreviews", "application/json", http.StatusForbidden},
		{"GET", "/apis/kap.dev/v1beta1/namespaces/team-a/agents?watch=true", "", http.StatusForbidden},
		// The path is cleaned by a redirect to a path that is not forwarded.
		{"GET", "/apis/kap.dev/v1beta1/../../api/v1/secrets", "", http.StatusTemporaryRedirect},
		{"GET", "/apis/api/v1/secrets", "", http.StatusForbidden},
		{"GET", "/apis/apps/v1/deployments", "", http.StatusForbidden},
	} {
		w := tc.do(tt.method, "/api/k8s"+tt.path, `{}`, csrfHeader, "1", "Cookie", cookie, "Content-Type", tt.contentType)
		if w.Code != tt.want {
			t.Errorf("%s %s (%s): %d, want %d: %s", tt.method, tt.path, tt.contentType, w.Code, tt.want, w.Body)
		}
	}
	if w := tc.do("GET", "/api/k8s/api/v1/namespaces", "", csrfHeader, "1"); w.Code != http.StatusUnauthorized {
		t.Errorf("forward without a session: %d", w.Code)
	}
}

func TestCrossSiteRequests(t *testing.T) {
	tc := newTestConsole(t, AuthToken)
	cookie := tc.signIn(t)
	if w := tc.do("GET", "/api/k8s/api/v1/namespaces", "", "Cookie", cookie); w.Code != http.StatusForbidden {
		t.Errorf("without the console header: %d", w.Code)
	}
	if w := tc.do("PATCH", "/api/k8s/apis/kap.dev/v1beta1/namespaces/team-a/agents/triage", `{}`, "Cookie", cookie,
		csrfHeader, "1", "Sec-Fetch-Site", "cross-site", "Content-Type", "application/merge-patch+json"); w.Code != http.StatusForbidden {
		t.Errorf("cross-site request: %d", w.Code)
	}
	if w := tc.do("GET", "/api/k8s/api/v1/namespaces", "", "Cookie", cookie, csrfHeader, "1", "Sec-Fetch-Site", "same-origin"); w.Code != http.StatusOK {
		t.Errorf("same-origin request: %d", w.Code)
	}
}

func TestSessionCookies(t *testing.T) {
	tc := newTestConsole(t, AuthToken)
	cookie := tc.signIn(t)
	name, value, _ := strings.Cut(cookie, "=")
	tampered := []byte(value)
	tampered[len(tampered)/2] ^= 1
	for _, c := range []string{name + "=" + string(tampered), name + "=", name + "=!!!"} {
		if w := tc.do("GET", "/api/session", "", csrfHeader, "1", "Cookie", c); w.Code != http.StatusUnauthorized {
			t.Errorf("cookie %q: %d", c, w.Code)
		}
	}
	tc.now = tc.now.Add(DefaultSessionTTL)
	if w := tc.do("GET", "/api/k8s/api/v1/namespaces", "", csrfHeader, "1", "Cookie", cookie); w.Code != http.StatusUnauthorized {
		t.Errorf("expired session: %d", w.Code)
	}

	other := newTestConsole(t, AuthToken, func(o *Options) { o.SessionKey = []byte(strings.Repeat("k", SessionKeySize)) })
	if w := other.do("GET", "/api/session", "", csrfHeader, "1", "Cookie", cookie); w.Code != http.StatusUnauthorized {
		t.Errorf("session of another key: %d", w.Code)
	}

	large := `{"token":"` + strings.Repeat("x", 4000) + `"}`
	tc.now = tc.now.Add(-DefaultSessionTTL)
	if w := tc.do(http.MethodPost, "/api/session", large, csrfHeader, "1"); w.Code != http.StatusUnauthorized {
		t.Errorf("large unknown token: %d", w.Code)
	}

	insecure := newTestConsole(t, AuthToken, func(o *Options) { o.InsecureCookies = true })
	w := insecure.do(http.MethodPost, "/api/session", `{"token":"`+goodToken+`"}`, csrfHeader, "1")
	if c := w.Result().Cookies(); len(c) != 1 || c[0].Secure {
		t.Errorf("insecure cookies = %v", c)
	}
}

func TestHeaderMode(t *testing.T) {
	tc := newTestConsole(t, AuthHeader, func(o *Options) { o.SessionKey = nil })
	if w := tc.do("GET", "/api/session", "", csrfHeader, "1"); w.Code != http.StatusUnauthorized {
		t.Errorf("session without a token: %d", w.Code)
	}
	if w := tc.do("GET", "/api/session", "", csrfHeader, "1", "Authorization", "Bearer wrong"); w.Code != http.StatusUnauthorized {
		t.Errorf("session with a rejected token: %d", w.Code)
	}
	w := tc.do("GET", "/api/session", "", csrfHeader, "1", "Authorization", "Bearer "+goodToken)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "alice") {
		t.Errorf("session: %d %s", w.Code, w.Body)
	}
	if w := tc.do("POST", "/api/session", `{"token":"x"}`, csrfHeader, "1"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("sign-in in header mode: %d", w.Code)
	}
	if w := tc.do("GET", "/api/k8s/api/v1/namespaces", "", csrfHeader, "1", "Authorization", "Bearer "+goodToken); w.Code != http.StatusOK {
		t.Errorf("forward: %d %s", w.Code, w.Body)
	}
	if got := tc.api.last().Header.Get("Authorization"); got != "Bearer "+goodToken {
		t.Errorf("forwarded authorization %q", got)
	}
}

func TestNew(t *testing.T) {
	u, _ := url.Parse("https://kubernetes.default.svc")
	for _, o := range []Options{
		{Auth: AuthToken, SessionKey: make([]byte, SessionKeySize)},
		{APIServer: u, Transport: http.DefaultTransport, Auth: AuthToken, SessionKey: make([]byte, 16)},
		{APIServer: u, Transport: http.DefaultTransport, Auth: "oauth"},
	} {
		if _, err := New(o); err == nil {
			t.Errorf("New(%+v) succeeded", o)
		}
	}
}

func TestVerifyAudit(t *testing.T) {
	tc := newTestConsole(t, AuthToken)
	cookie := tc.signIn(t)
	w := tc.do("GET", "/api/audit/verify?namespace=team-a&agent=triage", "", csrfHeader, "1", "Cookie", cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("verify: %d %s", w.Code, w.Body)
	}
	var report audit.Report
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if !report.OK() || report.Records != 3 || report.Checkpoints != 1 || report.AttestedSeq != 3 {
		t.Errorf("report = %+v", report)
	}

	tc.api.chain[1].Data = json.RawMessage(`{"id":"s2","kind":"ToolCall"}`)
	w = tc.do("GET", "/api/audit/verify?namespace=team-a&agent=triage", "", csrfHeader, "1", "Cookie", cookie)
	report = audit.Report{}
	_ = json.Unmarshal(w.Body.Bytes(), &report)
	if w.Code != http.StatusOK || report.OK() {
		t.Errorf("tampered chain: %d %+v", w.Code, report)
	}

	for _, tt := range []struct {
		query string
		want  int
	}{
		{"namespace=team-a", http.StatusBadRequest},
		{"namespace=../x&agent=triage", http.StatusBadRequest},
		{"namespace=team-b&agent=billing", http.StatusForbidden},
	} {
		if w := tc.do("GET", "/api/audit/verify?"+tt.query, "", csrfHeader, "1", "Cookie", cookie); w.Code != tt.want {
			t.Errorf("%s: %d, want %d: %s", tt.query, w.Code, tt.want, w.Body)
		}
	}

	short := newTestConsole(t, AuthToken, func(o *Options) { o.MaxAuditRecords = 2 })
	if w := short.do("GET", "/api/audit/verify?namespace=team-a&agent=triage", "", csrfHeader, "1", "Cookie", short.signIn(t)); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("long chain: %d", w.Code)
	}
}

func TestAssets(t *testing.T) {
	tc := newTestConsole(t, AuthToken)
	for _, tt := range []struct {
		path, wantBody, wantCache string
		want                      int
	}{
		{"/", "<title>console</title>", "no-cache", http.StatusOK},
		{"/agents/team-a/triage", "<title>console</title>", "no-cache", http.StatusOK},
		{"/index.html", "<title>console</title>", "no-cache", http.StatusOK},
		{"/assets/app.js", "console.log(1)", "public, max-age=31536000, immutable", http.StatusOK},
		{"/favicon.svg", "<svg/>", "", http.StatusOK},
		{"/assets/missing.js", "", "", http.StatusNotFound},
		{"/api/unknown", "", "no-store", http.StatusForbidden},
	} {
		w := tc.do("GET", tt.path, "")
		if w.Code != tt.want || !strings.Contains(w.Body.String(), tt.wantBody) || w.Header().Get("Cache-Control") != tt.wantCache {
			t.Errorf("%s: %d %q (cache %q)", tt.path, w.Code, w.Body, w.Header().Get("Cache-Control"))
		}
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") ||
			w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: security headers missing: %v", tt.path, w.Header())
		}
	}
	if w := tc.do("GET", "/api/unknown", "", csrfHeader, "1"); w.Code != http.StatusNotFound {
		t.Errorf("unknown API path: %d", w.Code)
	}
	if w := tc.do("POST", "/", ""); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /: %d", w.Code)
	}
	if w := tc.do("GET", "/healthz", ""); w.Code != http.StatusOK {
		t.Errorf("healthz: %d", w.Code)
	}

	empty := newTestConsole(t, AuthToken, func(o *Options) { o.Assets = fstest.MapFS{} })
	if w := empty.do("GET", "/", ""); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "make web") {
		t.Errorf("without a build: %d %s", w.Code, w.Body)
	}
}

func TestRejectedTokenEndsSession(t *testing.T) {
	ended := func(w *httptest.ResponseRecorder) bool {
		for _, c := range w.Result().Cookies() {
			if c.Name == SessionCookieName && c.MaxAge < 0 {
				return true
			}
		}
		return false
	}

	tc := newTestConsole(t, AuthToken)
	cookie := tc.signIn(t)
	w := tc.do(http.MethodGet, "/api/k8s/api/v1/namespaces", "", csrfHeader, "1", "Cookie", cookie)
	if w.Code != http.StatusOK || ended(w) {
		t.Fatalf("forward with a valid token: %d, session ended: %v", w.Code, ended(w))
	}
	tc.api.mu.Lock()
	tc.api.revoked = true
	tc.api.mu.Unlock()
	w = tc.do(http.MethodGet, "/api/k8s/api/v1/namespaces", "", csrfHeader, "1", "Cookie", cookie)
	if w.Code != http.StatusUnauthorized || !ended(w) {
		t.Errorf("forward with a rejected token: %d, session ended: %v", w.Code, ended(w))
	}
	w = tc.do(http.MethodGet, "/api/audit/verify?namespace=team-a&agent=triage", "", csrfHeader, "1", "Cookie", cookie)
	if w.Code != http.StatusUnauthorized || !ended(w) {
		t.Errorf("audit verification with a rejected token: %d, session ended: %v", w.Code, ended(w))
	}

	// Without sessions, nothing is cleared.
	hc := newTestConsole(t, AuthHeader)
	w = hc.do(http.MethodGet, "/api/k8s/api/v1/namespaces", "", csrfHeader, "1", "Authorization", "Bearer expired")
	if w.Code != http.StatusUnauthorized || len(w.Result().Cookies()) != 0 {
		t.Errorf("header mode: %d, cookies %v", w.Code, w.Result().Cookies())
	}
}
