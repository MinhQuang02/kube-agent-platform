package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// stepRecorder collects emitted steps.
type stepRecorder struct {
	mu    sync.Mutex
	steps []event.Step
}

func (r *stepRecorder) Emit(s event.Step) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps = append(r.steps, s)
}

func (r *stepRecorder) all() []event.Step {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]event.Step(nil), r.steps...)
}

func (r *stepRecorder) last(t *testing.T) event.Step {
	t.Helper()
	steps := r.all()
	if len(steps) == 0 {
		t.Fatal("no step was emitted")
	}
	return steps[len(steps)-1]
}

// lastCall returns the last step that is not the end of a run: calls outside
// a run are runs of their own, which end right after the call.
func (r *stepRecorder) lastCall(t *testing.T) event.Step {
	t.Helper()
	steps := r.all()
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].Kind != event.KindRunEnded {
			return steps[i]
		}
	}
	t.Fatal("no call was recorded")
	return event.Step{}
}

// upstream is a fake model provider or tool server that records the requests
// it receives.
type upstream struct {
	*httptest.Server
	mu       sync.Mutex
	requests []recordedRequest
}

type recordedRequest struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

func newUpstream(t *testing.T, h func(w http.ResponseWriter, r *http.Request, body []byte)) *upstream {
	t.Helper()
	u := &upstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.requests = append(u.requests, recordedRequest{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: body})
		u.mu.Unlock()
		h(w, r, body)
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *upstream) received() []recordedRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]recordedRequest(nil), u.requests...)
}

func (u *upstream) lastRequest(t *testing.T) recordedRequest {
	t.Helper()
	reqs := u.received()
	if len(reqs) == 0 {
		t.Fatal("upstream received no request")
	}
	return reqs[len(reqs)-1]
}

func testBundle(llmURL, mcpURL string) *config.Bundle {
	return &config.Bundle{
		Version: "1",
		Agent: kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: "team-a", Labels: map[string]string{"tier": "prod"}},
			Spec: kapv1alpha1.AgentSpec{
				Mode: kapv1alpha1.AgentModeService,
				Models: []kapv1alpha1.ModelAccess{
					{Provider: "openai", Allow: []string{"gpt-5*"}},
					{Provider: "anthropic"},
				},
				Tools: []kapv1alpha1.ToolAccess{{Server: "tickets", Allow: []string{"search_*", "create_ticket"}}},
			},
		},
		Providers: []kapv1alpha1.ModelProvider{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "openai"},
				Spec: kapv1alpha1.ModelProviderSpec{
					Type:           kapv1alpha1.ProviderTypeOpenAI,
					BaseURL:        llmURL + "/v1",
					CredentialsRef: &kapv1alpha1.SecretKeyReference{Name: "openai", Key: "api-key"},
					Models: []kapv1alpha1.ModelDefinition{{
						Name:    "gpt-5-mini",
						Pricing: &kapv1alpha1.ModelPricing{InputPerMillionTokens: "1.00", OutputPerMillionTokens: "2.00"},
					}},
				},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "anthropic"},
				Spec: kapv1alpha1.ModelProviderSpec{
					Type:           kapv1alpha1.ProviderTypeAnthropic,
					BaseURL:        llmURL,
					CredentialsRef: &kapv1alpha1.SecretKeyReference{Name: "anthropic", Key: "api-key"},
				},
			},
		},
		ToolServers: []kapv1alpha1.ToolServer{{
			ObjectMeta: metav1.ObjectMeta{Name: "tickets"},
			Spec: kapv1alpha1.ToolServerSpec{
				URL:            mcpURL + "/mcp",
				CredentialsRef: &kapv1alpha1.SecretKeyReference{Name: "tickets", Key: "token"},
			},
		}},
		Credentials: map[string]string{
			"openai/api-key":    "sk-platform-openai",
			"anthropic/api-key": "sk-platform-anthropic",
			"tickets/token":     "tickets-token",
		},
	}
}

func newTestProxy(t *testing.T, b *config.Bundle, opts ...func(*Options)) (*Proxy, *stepRecorder) {
	t.Helper()
	rec := &stepRecorder{}
	o := Options{Identity: Identity{Namespace: "team-a", Pod: "triage-0", PodUID: "pod-uid"}, Sink: rec}
	for _, f := range opts {
		f(&o)
	}
	p := New(o)
	p.Update(buildSnapshot(t, b))
	return p, rec
}

func buildSnapshot(t *testing.T, b *config.Bundle) *config.Snapshot {
	t.Helper()
	c, err := policy.NewCompiler()
	if err != nil {
		t.Fatal(err)
	}
	s, err := config.Build(c, b)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func denyPolicy(rule kapv1alpha1.PolicyRule) kapv1alpha1.AgentPolicy {
	return kapv1alpha1.AgentPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "guardrails", Namespace: "team-a"},
		Spec: kapv1alpha1.AgentPolicySpec{
			AgentSelector: metav1.LabelSelector{MatchLabels: map[string]string{"tier": "prod"}},
			Rules:         []kapv1alpha1.PolicyRule{rule},
		},
	}
}

func serve(h http.Handler, method, target, body string, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestNotConfigured(t *testing.T) {
	p := New(Options{})
	for _, target := range []string{"/llm/openai/chat/completions", "/mcp/tickets"} {
		if w := serve(p.Handler(), http.MethodPost, target, "{}", nil); w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: status = %d, want 503", target, w.Code)
		}
	}
}

func TestBaggageValue(t *testing.T) {
	got := baggageValue([]string{"a=1", " kap.run.id = run-9 ;prop=x, b=2"}, BaggageRunID)
	if got != "run-9" {
		t.Errorf("baggageValue() = %q", got)
	}
	if got := baggageValue([]string{"a=1"}, BaggageRunID); got != "" {
		t.Errorf("baggageValue() = %q, want empty", got)
	}
}

func TestResolveRun(t *testing.T) {
	b := testBundle("http://llm.invalid", "http://mcp.invalid")
	p, _ := newTestProxy(t, b)
	s := p.Config()

	if ref := p.resolveRun(http.Header{HeaderRunID: {"run-1"}}, s); ref.id != "run-1" || ref.ephemeral {
		t.Errorf("header: %+v", ref)
	}
	if ref := p.resolveRun(http.Header{"Baggage": {"kap.run.id=run-2"}}, s); ref.id != "run-2" {
		t.Errorf("baggage: %+v", ref)
	}
	if ref := p.resolveRun(http.Header{}, s); !ref.ephemeral || !strings.HasPrefix(ref.id, "req-") {
		t.Errorf("service without run: %+v", ref)
	}

	p.activeRun = func() string { return "inbound-1" }
	if ref := p.resolveRun(http.Header{}, s); ref.id != "inbound-1" {
		t.Errorf("active inbound request: %+v", ref)
	}
	p.activeRun = nil

	b.Agent.Spec.Mode = kapv1alpha1.AgentModeTask
	p.Update(buildSnapshot(t, b))
	if ref := p.resolveRun(http.Header{}, p.Config()); ref.id != "pod-uid" || ref.ephemeral {
		t.Errorf("task: %+v", ref)
	}
}
