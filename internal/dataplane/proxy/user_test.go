package proxy

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/identity"
	"github.com/MinhQuang02/kube-agent-platform/internal/oidc"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

const testIssuer = "https://login.example.com"

// fakeUsers accepts tokens of the form "user:<subject>", and issues tokens of
// the form "<subject>@<audience>".
type fakeUsers struct {
	mu        sync.Mutex
	exchanged []string
	// refused maps audiences to the error with which exchanges fail.
	refused map[string]error
	expires time.Time
}

func (f *fakeUsers) Verify(_ context.Context, p *oidc.Provider, audiences []string, raw string) (*oidc.Token, error) {
	if raw == "unverifiable" {
		return nil, fmt.Errorf("%w: no keys", oidc.ErrUnavailable)
	}
	subject, ok := strings.CutPrefix(raw, "user:")
	if !ok || len(audiences) == 0 {
		return nil, fmt.Errorf("the token has expired")
	}
	return &oidc.Token{User: oidc.User{Issuer: p.Issuer, Subject: subject, Name: subject + "@example.com", Groups: []string{"group-of-" + subject}},
		Raw: raw, Expires: f.expires}, nil
}

func (f *fakeUsers) Exchange(_ context.Context, _ *oidc.Provider, t *oidc.Token, target oidc.Target) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.refused[target.Audience]; err != nil {
		return "", err
	}
	f.exchanged = append(f.exchanged, t.User.Subject+"@"+target.Audience)
	return t.User.Subject + "@" + target.Audience, nil
}

func withUsers(u UserTokens) func(*Options) {
	return func(o *Options) { o.Users = u }
}

// userBundle returns an agent that authenticates users and calls the tickets
// server on their behalf.
func userBundle(mcpURL string) *config.Bundle {
	b := testBundle("http://llm.invalid", mcpURL)
	b.Agent.Spec.Users = &kapv1alpha1.UsersSpec{IdentityProvider: "corp", Audiences: []string{"triage"}}
	b.Agent.Spec.Egress = &kapv1alpha1.EgressSpec{AllowedHosts: []string{"pypi.org"}}
	b.IdentityProvider = &kapv1alpha1.IdentityProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "corp"},
		Spec: kapv1alpha1.IdentityProviderSpec{Issuer: testIssuer,
			TokenExchange: &kapv1alpha1.TokenExchangeSpec{ClientID: "kap", ClientSecretRef: kapv1alpha1.SecretKeyReference{Name: "corp", Key: "secret"}}},
	}
	b.ToolServers[0].Spec.UserToken = &kapv1alpha1.UserTokenSpec{Audience: "tickets", Header: "X-User-Token"}
	return b
}

// inboundAgent serves requests to the agent behind the proxy's inbound handler.
// The agent handles each request with act.
func inboundAgent(t *testing.T, p **Proxy, act http.HandlerFunc) http.Handler {
	t.Helper()
	srv := httptest.NewServer(act)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*p).Inbound(u).ServeHTTP(w, r) })
}

func bearer(token string) http.Header { return http.Header{"Authorization": {"Bearer " + token}} }

func TestToolCallsOnBehalfOfUsers(t *testing.T) {
	srv := fakeMCP(t)
	users := &fakeUsers{}
	var p *Proxy
	var seen http.Header
	var result *httptest.ResponseRecorder
	agent := inboundAgent(t, &p, func(_ http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		h := mcpHeaders(r.Header.Get(HeaderRunID), false)
		// The agent cannot choose the token itself.
		h.Set("X-User-Token", "forged")
		h["X_user_token"] = []string{"forged"}
		result = serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(1, "search_tickets", `{}`), h)
	})
	p, rec := newTestProxy(t, userBundle(srv.URL), withUsers(users))

	h := bearer("user:alice")
	h.Set(HeaderUser, "admin")
	h["X_kap_user"] = []string{"admin"}
	w := serve(agent, http.MethodPost, "/ask", "question", h)
	if w.Code != http.StatusOK || result.Code != http.StatusOK {
		t.Fatalf("agent %d %s, tool %d %s", w.Code, w.Body, result.Code, result.Body)
	}
	if seen.Get(HeaderUser) != "alice" || len(seen["X_kap_user"]) > 0 {
		t.Errorf("the agent learned the user %q, %v", seen.Get(HeaderUser), seen["X_kap_user"])
	}
	if got := seen.Get("Authorization"); got != "" {
		t.Errorf("the agent received the user's token: %q", got)
	}
	got := srv.lastRequest(t)
	if got.Header.Get("X-User-Token") != "alice@tickets" || len(got.Header["X_user_token"]) > 0 || got.Header.Get("Authorization") != "Bearer tickets-token" {
		t.Errorf("the tool server received %v", got.Header)
	}
	want := event.User{Issuer: testIssuer, Subject: "alice", Name: "alice@example.com"}
	steps := rec.all()
	if len(steps) != 2 || steps[0].Kind != event.KindToolCall || steps[1].Kind != event.KindRunEnded {
		t.Fatalf("steps = %+v", steps)
	}
	for _, s := range steps {
		if s.User == nil || *s.User != want {
			t.Errorf("%s step has the user %+v", s.Kind, s.User)
		}
	}
}

func TestInboundUserAuthentication(t *testing.T) {
	users := &fakeUsers{}
	var p *Proxy
	var seen http.Header
	agent := inboundAgent(t, &p, func(_ http.ResponseWriter, r *http.Request) { seen = r.Header.Clone() })

	optional := func(b *config.Bundle) {}
	required := func(b *config.Bundle) { b.Agent.Spec.Users.Required = true }
	forwarded := func(b *config.Bundle) { b.Agent.Spec.Users.ForwardToken = true }
	otherHeader := func(b *config.Bundle) { b.Agent.Spec.Users.Header = "X-Forwarded-Access-Token" }
	noProvider := func(b *config.Bundle) { b.IdentityProvider = nil }
	for name, tc := range map[string]struct {
		configure func(*config.Bundle)
		header    http.Header
		status    int
		challenge string
		// user and authorization are what the agent receives.
		user, authorization string
	}{
		"user":                       {optional, bearer("user:alice"), 200, "", "alice", ""},
		"no user":                    {optional, nil, 200, "", "", ""},
		"credentials of the agent":   {optional, http.Header{"Authorization": {"Basic YTpi"}}, 200, "", "", "Basic YTpi"},
		"invalid token":              {optional, bearer("expired"), 401, `Bearer error="invalid_token"`, "", ""},
		"two tokens":                 {optional, http.Header{"Authorization": {"Bearer user:alice", "Bearer user:bob"}}, 401, `Bearer error="invalid_token"`, "", ""},
		"provider does not answer":   {optional, bearer("unverifiable"), 503, "", "", ""},
		"provider does not exist":    {noProvider, bearer("user:alice"), 503, "", "", ""},
		"required and present":       {required, bearer("user:alice"), 200, "", "alice", ""},
		"required and missing":       {required, nil, 401, "Bearer", "", ""},
		"required, other scheme":     {required, http.Header{"Authorization": {"Basic YTpi"}}, 401, "Bearer", "", ""},
		"agent receives the token":   {forwarded, bearer("user:alice"), 200, "", "alice", "Bearer user:alice"},
		"token in another header":    {otherHeader, http.Header{"X-Forwarded-Access-Token": {"user:alice"}, "Authorization": {"Bearer own"}}, 200, "", "alice", "Bearer own"},
		"bearer in another header":   {otherHeader, http.Header{"X-Forwarded-Access-Token": {"Bearer user:alice"}}, 200, "", "alice", ""},
		"spellings of the header":    {otherHeader, http.Header{"X-Forwarded-Access-Token": {"user:alice"}, "X_forwarded_access_token": {"user:bob"}}, 401, `Bearer error="invalid_token"`, "", ""},
		"claims to be a user itself": {optional, http.Header{HeaderUser: {"admin"}}, 200, "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			b := userBundle("http://mcp.invalid")
			tc.configure(b)
			p, _ = newTestProxy(t, b, withUsers(users))
			seen = nil
			w := serve(agent, http.MethodPost, "/ask", "question", tc.header)
			if w.Code != tc.status || w.Header().Get("WWW-Authenticate") != tc.challenge {
				t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
			}
			if tc.status != http.StatusOK {
				if seen != nil {
					t.Error("the request reached the agent")
				}
				return
			}
			if seen.Get(HeaderUser) != tc.user || seen.Get("Authorization") != tc.authorization || seen.Get("X-Forwarded-Access-Token") != "" {
				t.Errorf("the agent received %v", seen)
			}
		})
	}

	b := userBundle("http://mcp.invalid")
	p, _ = newTestProxy(t, b, withUsers(users))
	if !p.AcceptsUnauthenticated() {
		t.Error("connections other than HTTP are rejected although users are optional")
	}
	required(b)
	p, _ = newTestProxy(t, b, withUsers(users))
	if p.AcceptsUnauthenticated() {
		t.Error("connections other than HTTP are accepted although users are required")
	}
}

func TestToolCallsWithoutUserAreDenied(t *testing.T) {
	srv := fakeMCP(t)
	call := func(p *Proxy, run string) (string, *httptest.ResponseRecorder) {
		t.Helper()
		w := serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(1, "search_tickets", `{}`), mcpHeaders(run, false))
		text, isError := toolResult(t, w.Body.String())
		if !isError || w.Header().Get("X-Kap-Error") != codeUserRequired {
			t.Errorf("response = %v %s", w.Header(), w.Body)
		}
		return text, w
	}
	var p *Proxy
	var run string
	var during func()
	agent := inboundAgent(t, &p, func(_ http.ResponseWriter, r *http.Request) {
		run = r.Header.Get(HeaderRunID)
		if during != nil {
			during()
		}
	})
	p, rec := newTestProxy(t, userBundle(srv.URL), withUsers(&fakeUsers{}))

	// The only request in progress is Alice's, but the agent may still work on
	// an earlier one of another user.
	during = func() {
		if text, _ := call(p, ""); !strings.Contains(text, "does not name its run") {
			t.Errorf("call without a run: %s", text)
		}
	}
	serve(agent, http.MethodPost, "/ask", "question", bearer("user:alice"))
	during = nil

	if text, _ := call(p, run); !strings.Contains(text, "no longer in progress") {
		t.Errorf("call after the run: %s", text)
	}
	if step := rec.last(t); step.Decision.Allowed || step.Decision.Source != policy.SourceUser || step.User == nil || step.User.Subject != "alice" {
		t.Errorf("step = %+v", step)
	}
	call(p, "invented")

	// A run of a request without a user.
	during = func() { call(p, run) }
	serve(agent, http.MethodPost, "/ask", "question", nil)

	for name, configure := range map[string]func(*config.Bundle){
		"agent without users":       func(b *config.Bundle) { b.Agent.Spec.Users = nil },
		"provider does not exist":   func(b *config.Bundle) { b.IdentityProvider = nil },
		"provider without exchange": func(b *config.Bundle) { b.IdentityProvider.Spec.TokenExchange = nil },
	} {
		b := userBundle(srv.URL)
		configure(b)
		p, _ = newTestProxy(t, b, withUsers(&fakeUsers{}))
		if text, _ := call(p, "run-1"); !strings.Contains(text, "on behalf of users") {
			t.Errorf("%s: %s", name, text)
		}
	}
	if n := len(srv.received()); n != 0 {
		t.Errorf("%d calls reached the tool server", n)
	}
}

func TestRunsBelongToOneUser(t *testing.T) {
	users := &fakeUsers{}
	var p *Proxy
	hold, arrived := make(chan struct{}), make(chan struct{}, 1)
	agent := inboundAgent(t, &p, func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			arrived <- struct{}{}
			<-hold
		}
	})
	p, _ = newTestProxy(t, userBundle("http://mcp.invalid"), withUsers(users))
	named := func(token string) http.Header {
		h := http.Header{HeaderRunID: {"conversation-1"}}
		if token != "" {
			h.Set("Authorization", "Bearer "+token)
		}
		return h
	}

	var wg sync.WaitGroup
	wg.Go(func() { serve(agent, http.MethodPost, "/hold", "", named("user:alice")) })
	<-arrived
	check := func(when string) {
		t.Helper()
		for token, status := range map[string]int{"user:bob": http.StatusForbidden, "": http.StatusForbidden, "user:alice": http.StatusOK} {
			if w := serve(agent, http.MethodPost, "/ask", "", named(token)); w.Code != status {
				t.Errorf("%s, request of %q: %d %s", when, token, w.Code, w.Body)
			}
		}
	}
	check("while the run is in progress")
	close(hold)
	wg.Wait()
	check("after the run")

	// The other way round, a user's request must not lend its identity to a run
	// that began without one.
	h := http.Header{HeaderRunID: {"conversation-2"}}
	if w := serve(agent, http.MethodPost, "/ask", "", h); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	h.Set("Authorization", "Bearer user:alice")
	if w := serve(agent, http.MethodPost, "/ask", "", h); w.Code != http.StatusForbidden {
		t.Errorf("user joins a run without one: %d", w.Code)
	}

	// The names become available again once the runs expired.
	p.now = func() time.Time { return time.Now().Add(time.Hour) }
	p.ExpireRuns(time.Minute)
	p.now = time.Now
	if w := serve(agent, http.MethodPost, "/ask", "", named("user:bob")); w.Code != http.StatusOK {
		t.Errorf("after the run expired: %d %s", w.Code, w.Body)
	}
}

func TestUserTokenRefusedOrUnavailable(t *testing.T) {
	srv := fakeMCP(t)
	for name, tc := range map[string]struct {
		err    error
		status int
		code   string
		text   string
	}{
		"refused":     {&oidc.RefusedError{Code: "access_denied", Description: "secret detail"}, http.StatusOK, codeUserRequired, "access_denied"},
		"expired":     {oidc.ErrExpired, http.StatusOK, codeUserRequired, "expired"},
		"unavailable": {fmt.Errorf("%w: secret detail", oidc.ErrUnavailable), http.StatusServiceUnavailable, codeIdentityUnavailable, "could not obtain a token"},
	} {
		t.Run(name, func(t *testing.T) {
			users := &fakeUsers{refused: map[string]error{"tickets": tc.err}}
			var p *Proxy
			var w, list *httptest.ResponseRecorder
			agent := inboundAgent(t, &p, func(_ http.ResponseWriter, r *http.Request) {
				h := mcpHeaders(r.Header.Get(HeaderRunID), false)
				w = serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(1, "search_tickets", `{}`), h)
				list = serve(p.Handler(), http.MethodPost, "/mcp/tickets", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, h)
			})
			p, rec := newTestProxy(t, userBundle(srv.URL), withUsers(users))
			serve(agent, http.MethodPost, "/ask", "question", bearer("user:alice"))
			if w.Code != tc.status || w.Header().Get("X-Kap-Error") != tc.code || !strings.Contains(w.Body.String(), tc.text) ||
				strings.Contains(w.Body.String(), "secret detail") {
				t.Errorf("tool call: %d %v %s", w.Code, w.Header(), w.Body)
			}
			if list.Code == http.StatusOK || list.Header().Get("X-Kap-Error") != tc.code {
				t.Errorf("tools/list: %d %v %s", list.Code, list.Header(), list.Body)
			}
			step := rec.lastCall(t)
			if tc.status == http.StatusOK && (step.Decision.Allowed || step.Decision.Source != policy.SourceUser) ||
				tc.status != http.StatusOK && (step.StatusCode != tc.status || step.Error == "") {
				t.Errorf("step = %+v", step)
			}
		})
	}
	if n := len(srv.received()); n != 0 {
		t.Errorf("%d requests reached the tool server", n)
	}
}

// Agents open sessions and list tools outside of runs too.
func TestToolSessionsOfUsers(t *testing.T) {
	srv := fakeMCP(t)
	var p *Proxy
	agent := inboundAgent(t, &p, func(_ http.ResponseWriter, r *http.Request) {
		serve(p.Handler(), http.MethodPost, "/mcp/tickets", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, mcpHeaders(r.Header.Get(HeaderRunID), false))
	})
	p, _ = newTestProxy(t, userBundle(srv.URL), withUsers(&fakeUsers{}))

	h := mcpHeaders("", false)
	h.Set("X-User-Token", "forged")
	if w := serve(p.Handler(), http.MethodPost, "/mcp/tickets", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, h); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := srv.lastRequest(t).Header.Get("X-User-Token"); got != "" {
		t.Errorf("session outside a run carries the token %q", got)
	}
	serve(agent, http.MethodPost, "/ask", "question", bearer("user:alice"))
	if got := srv.lastRequest(t).Header.Get("X-User-Token"); got != "alice@tickets" {
		t.Errorf("tools/list in a run of a user carries the token %q", got)
	}
}

func TestPoliciesOnUsers(t *testing.T) {
	srv := fakeMCP(t)
	b := userBundle(srv.URL)
	b.Policies = []kapv1alpha1.AgentPolicy{denyPolicy(kapv1alpha1.PolicyRule{Name: "alice-only", Action: kapv1alpha1.RuleActionDeny,
		Match: kapv1alpha1.RuleMatch{Tools: []string{"tickets/*"}},
		When:  `!("group-of-alice" in run.user.groups) || run.user.id != "alice" || run.user.name != "alice@example.com" || run.user.issuer != "` + testIssuer + `"`})}
	var p *Proxy
	var code string
	agent := inboundAgent(t, &p, func(_ http.ResponseWriter, r *http.Request) {
		w := serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(1, "search_tickets", `{}`), mcpHeaders(r.Header.Get(HeaderRunID), false))
		code = w.Header().Get("X-Kap-Error")
	})
	p, _ = newTestProxy(t, b, withUsers(&fakeUsers{}))
	for token, want := range map[string]string{"user:alice": "", "user:bob": codeDenied} {
		serve(agent, http.MethodPost, "/ask", "question", bearer(token))
		if code != want {
			t.Errorf("%s: error %q, want %q", token, code, want)
		}
	}
	// Conditions on the user hold no values outside a run of a user.
	serve(agent, http.MethodPost, "/ask", "question", nil)
	if code != codeDenied {
		t.Errorf("without a user: error %q", code)
	}
}

// A reviewer is not asked about a call without a user, and an approval is not
// used up by a call that fails for lack of a token.
func TestApprovalsOnBehalfOfUsers(t *testing.T) {
	srv := fakeMCP(t)
	b := approvalBundle(srv.URL)
	u := userBundle(srv.URL)
	b.Agent.Spec.Users, b.IdentityProvider = u.Agent.Spec.Users, u.IdentityProvider
	b.ToolServers[0].Spec.UserToken = u.ToolServers[0].Spec.UserToken

	approvals := newFakeApprovals(recordsv1alpha1.ApprovalApproved)
	users := &fakeUsers{}
	var p *Proxy
	var w *httptest.ResponseRecorder
	agent := inboundAgent(t, &p, func(_ http.ResponseWriter, r *http.Request) {
		w = serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(1, "search_tickets", `{}`), jsonOnly(r.Header.Get(HeaderRunID)))
	})
	p, _ = newTestProxy(t, b, withUsers(users), func(o *Options) { o.Approvals = approvals })

	serve(agent, http.MethodPost, "/ask", "question", nil)
	if requests, _, _ := approvals.snapshot(); w.Header().Get("X-Kap-Error") != codeUserRequired || len(requests) != 0 {
		t.Errorf("without a user: %v, %d approvals requested", w.Header(), len(requests))
	}
	users.refused = map[string]error{"tickets": oidc.ErrUnavailable}
	serve(agent, http.MethodPost, "/ask", "question", bearer("user:alice"))
	requests, used, _ := approvals.snapshot()
	if w.Code != http.StatusServiceUnavailable || len(requests) != 1 || len(used) != 0 {
		t.Fatalf("without a token: %d %s, %d requested, %d used", w.Code, w.Body, len(requests), len(used))
	}
	if u := requests[0].User; u == nil || *u != (event.User{Issuer: testIssuer, Subject: "alice", Name: "alice@example.com"}) {
		t.Errorf("the reviewer sees the user %+v", u)
	}
	users.refused = nil
	serve(agent, http.MethodPost, "/ask", "question", bearer("user:alice"))
	if _, used, _ := approvals.snapshot(); w.Code != http.StatusOK || len(used) != 1 || srv.lastRequest(t).Header.Get("X-User-Token") != "alice@tickets" {
		t.Errorf("approved call: %d %s, %d used", w.Code, w.Body, len(used))
	}
}

func TestAgentCallsOnBehalfOfUsers(t *testing.T) {
	peer := fakePeer(t)
	accepts := &config.PeerUsers{Issuer: testIssuer, Audience: "researcher", Header: "Authorization"}
	for name, tc := range map[string]struct {
		users *config.PeerUsers
		token string
		named bool
		// own is the credential that the agent sends itself.
		own, want string
	}{
		"same provider":           {accepts, "user:alice", true, "", "Bearer alice@researcher"},
		"replaces the agent's":    {accepts, "user:alice", true, "Bearer own", "Bearer alice@researcher"},
		"no user":                 {accepts, "", true, "Bearer own", "Bearer own"},
		"run not named":           {accepts, "user:alice", false, "", ""},
		"peer without users":      {nil, "user:alice", true, "", ""},
		"peer's other provider":   {&config.PeerUsers{Issuer: "https://other.example.com", Audience: "researcher", Header: "Authorization"}, "user:alice", true, "", ""},
		"token in another header": {&config.PeerUsers{Issuer: testIssuer, Audience: "researcher", Header: "X-User"}, "user:alice", true, "Bearer own", "Bearer own"},
	} {
		t.Run(name, func(t *testing.T) {
			b := agentBundle(peer.URL)
			u := userBundle("http://mcp.invalid")
			b.Agent.Spec.Users, b.IdentityProvider = u.Agent.Spec.Users, u.IdentityProvider
			b.Peers[0].Users = tc.users
			var p *Proxy
			var w *httptest.ResponseRecorder
			agent := inboundAgent(t, &p, func(_ http.ResponseWriter, r *http.Request) {
				h := jsonHeader.Clone()
				if tc.named {
					h.Set(HeaderRunID, r.Header.Get(HeaderRunID))
				}
				if tc.own != "" {
					h.Set("Authorization", tc.own)
				}
				w = serve(p.Handler(), http.MethodPost, "/a2a/"+b.Peers[0].Name, send("message/send", "hi"), h)
			})
			p, _ = newTestProxy(t, b, withUsers(&fakeUsers{}), withTokens(&fakeTokens{}))
			var h http.Header
			if tc.token != "" {
				h = bearer(tc.token)
			}
			serve(agent, http.MethodPost, "/ask", "question", h)
			if w.Code != http.StatusOK {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			got := peer.lastRequest(t).Header
			if got.Get("Authorization") != tc.want {
				t.Errorf("Authorization = %q, want %q", got.Get("Authorization"), tc.want)
			}
			if tc.users != nil && tc.users.Header == "X-User" && got.Get("X-User") != "alice@researcher" {
				t.Errorf("X-User = %q", got.Get("X-User"))
			}
		})
	}
}

// A call of another agent on behalf of a user starts a run with both an origin
// and a user.
func TestInboundAgentCallsOnBehalfOfUsers(t *testing.T) {
	callers := fakeCallers{"planner": {Namespace: "team-a", Agent: "planner", Run: "p1", Delegation: &identity.Delegation{Depth: 1}}}
	var p *Proxy
	state := "working"
	agent := servingAgent(t, &p, func(h http.Header) string {
		p.AuthorizeEgress(h, "pypi.org", 443)
		return state
	})
	b := servingBundle(&kapv1alpha1.A2ASpec{URL: "http://triage", AgentsOnly: true})
	u := userBundle("http://mcp.invalid")
	b.Agent.Spec.Users, b.IdentityProvider = u.Agent.Spec.Users, u.IdentityProvider
	b.Agent.Spec.Users.Required = true
	p, rec := newTestProxy(t, b, withCallers(callers), withUsers(&fakeUsers{}))

	h := withToken("planner")
	if w := serve(agent, http.MethodPost, "/", send("message/send", "hi"), h); w.Code != http.StatusUnauthorized {
		t.Errorf("call without a user: %d", w.Code)
	}
	h.Set("Authorization", "Bearer user:alice")
	w := serve(agent, http.MethodPost, "/", send("message/send", "hi"), h)
	id := w.Header().Get(HeaderRunID)
	if w.Code != http.StatusOK || id == "" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	step := rec.last(t)
	if step.Origin == nil || step.Origin.Parent.Agent != "planner" || step.User == nil || step.User.Subject != "alice" {
		t.Errorf("step = %+v", step)
	}
	// The run, and the user's identity with it, lasts until the task is finished.
	if p.inbound.userToken(id) == nil {
		t.Error("the agent cannot act for the user while it works on the task")
	}
	state = "completed"
	message := strings.Replace(send("message/send", "more"), `"message":{`, `"message":{"taskId":"t1",`, 1)
	h.Set("Authorization", "Bearer user:bob")
	if w := serve(agent, http.MethodPost, "/", message, h); w.Code != http.StatusForbidden {
		t.Errorf("another user continues the task: %d %s", w.Code, w.Body)
	}
	h.Set("Authorization", "Bearer user:alice")
	if w := serve(agent, http.MethodPost, "/", message, h); w.Code != http.StatusOK || w.Header().Get(HeaderRunID) != id {
		t.Errorf("the user continues the task: %d in run %s", w.Code, w.Header().Get(HeaderRunID))
	}
	if p.inbound.userToken(id) != nil {
		t.Error("the agent can act for the user after the task")
	}
	if got := p.inbound.user(id); got == nil || got.Subject != "alice" {
		t.Errorf("user of the ended run = %+v", got)
	}
}

func TestUserTokenIsRenewed(t *testing.T) {
	var f inboundRuns
	now := time.Now()
	token := func(subject string, lifetime time.Duration) *oidc.Token {
		return &oidc.Token{User: oidc.User{Issuer: testIssuer, Subject: subject}, Raw: lifetime.String(), Expires: now.Add(lifetime)}
	}
	begin(&f, "a", nil, token("alice", time.Hour), false)
	begin(&f, "a", nil, token("alice", 2*time.Hour), false)
	begin(&f, "a", nil, token("alice", time.Minute), false)
	if got := f.userToken("a"); got.Raw != "2h0m0s" {
		t.Errorf("token = %s, want the one that expires last", got.Raw)
	}
	for range 3 {
		f.done("a", false, now)
	}
	if f.userToken("a") != nil {
		t.Error("the token outlives the run")
	}
	if o, known := f.origin("a"); o != nil || known {
		t.Errorf("origin of an ended run of a user = %v, %t", o, known)
	}
}
