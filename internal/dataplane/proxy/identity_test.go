package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/identity"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// fakeTokens issues tokens named after their tool server and run.
type fakeTokens struct {
	mu       sync.Mutex
	requests []string
	err      error
}

func (f *fakeTokens) Token(_ context.Context, server, run string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, server+"/"+run)
	if f.err != nil {
		return "", f.err
	}
	return "token-" + server + "-" + run, nil
}

func (f *fakeTokens) AgentToken(_ context.Context, peer policy.AgentRef, run string, d identity.Delegation) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	root := ""
	if d.Root != nil {
		root = d.Root.Namespace + "/" + d.Root.Agent + "/" + d.Root.Run
	}
	f.requests = append(f.requests, fmt.Sprintf("%s run=%s depth=%d root=%s", peer, run, d.Depth, root))
	return "token-" + peer.String(), nil
}

func withTokens(tokens IdentityTokens) func(*Options) {
	return func(o *Options) { o.IdentityTokens = tokens }
}

func TestToolCallsCarryIdentityTokens(t *testing.T) {
	srv := fakeMCP(t)
	tokens := &fakeTokens{}

	// With the platform's credential, the token goes in its own header.
	b := testBundle("http://llm.invalid", srv.URL)
	b.ToolServers[0].Spec.IdentityToken = &kapv1alpha1.IdentityTokenSpec{Header: "X-Agent-Identity"}
	p, rec := newTestProxy(t, b, withTokens(tokens))
	w := serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(1, "search_tickets", `{}`), mcpHeaders("run-1", false))
	if w.Code != http.StatusOK {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	got := srv.lastRequest(t)
	if got.Header.Get("X-Agent-Identity") != "token-tickets-run-1" || got.Header.Get("Authorization") != "Bearer tickets-token" {
		t.Errorf("upstream headers = %v", got.Header)
	}
	if step := rec.last(t); !step.Decision.Allowed || step.Error != "" {
		t.Errorf("step = %+v", step)
	}

	// Without a credential, the token is the bearer token. Requests that are
	// not tool calls carry the token of their run, or no run outside one.
	b = testBundle("http://llm.invalid", srv.URL)
	b.ToolServers[0].Spec.CredentialsRef = nil
	b.ToolServers[0].Spec.IdentityToken = &kapv1alpha1.IdentityTokenSpec{}
	p, _ = newTestProxy(t, b, withTokens(tokens))
	serve(p.Handler(), http.MethodPost, "/mcp/tickets", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, mcpHeaders("", false))
	if got := srv.lastRequest(t); got.Header.Get("Authorization") != "Bearer token-tickets-" {
		t.Errorf("initialize outside a run: Authorization = %q", got.Header.Get("Authorization"))
	}
	serve(p.Handler(), http.MethodPost, "/mcp/tickets", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, mcpHeaders("run-2", false))
	if got := srv.lastRequest(t); got.Header.Get("Authorization") != "Bearer token-tickets-run-2" {
		t.Errorf("tools/list in a run: Authorization = %q", got.Header.Get("Authorization"))
	}
	serve(p.Handler(), http.MethodGet, "/mcp/tickets", "", mcpHeaders("run-2", false))
	if got := srv.lastRequest(t); got.Header.Get("Authorization") != "Bearer token-tickets-run-2" {
		t.Errorf("event stream in a run: Authorization = %q", got.Header.Get("Authorization"))
	}
	// A tool call outside any run is a run of its own.
	serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(3, "search_tickets", `{}`), mcpHeaders("", false))
	if got := srv.lastRequest(t); !strings.HasPrefix(got.Header.Get("Authorization"), "Bearer token-tickets-req-") {
		t.Errorf("tool call outside a run: Authorization = %q", got.Header.Get("Authorization"))
	}
}

func TestToolCallsFailWithoutIdentityTokens(t *testing.T) {
	srv := fakeMCP(t)
	b := testBundle("http://llm.invalid", srv.URL)
	b.ToolServers[0].Spec.IdentityToken = &kapv1alpha1.IdentityTokenSpec{Header: "X-Agent-Identity"}

	for name, tokens := range map[string]IdentityTokens{
		"server refuses":  &fakeTokens{err: errors.New("server responded 503")},
		"no token source": nil,
	} {
		t.Run(name, func(t *testing.T) {
			before := len(srv.received())
			p, rec := newTestProxy(t, b, withTokens(tokens))
			w := serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(1, "search_tickets", `{}`), mcpHeaders("run-1", false))
			if w.Code != http.StatusServiceUnavailable || w.Header().Get("X-Kap-Error") != codeIdentityUnavailable {
				t.Errorf("response = %d %v %s", w.Code, w.Header(), w.Body)
			}
			if len(srv.received()) != before {
				t.Error("the request reached the tool server without a token")
			}
			if step := rec.last(t); step.StatusCode != http.StatusServiceUnavailable || !strings.Contains(step.Error, "identity token unavailable") {
				t.Errorf("step = %+v", step)
			}
		})
	}
}
