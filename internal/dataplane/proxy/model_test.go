package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"k8s.io/utils/ptr"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// fakeLLM serves the OpenAI and Anthropic endpoints used by the tests.
func fakeLLM(t *testing.T) *upstream {
	return newUpstream(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		var req struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		_ = json.Unmarshal(body, &req)
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"gpt-5-mini","object":"model"},{"id":"gpt-4o","object":"model"}]}`)
		case "/v1/chat/completions":
			if req.Stream {
				w.Header().Set("Content-Type", "text/event-stream")
				for _, chunk := range []string{
					`{"choices":[{"delta":{"content":"Hel"}}]}`,
					`{"choices":[{"delta":{"content":"lo"}}]}`,
					`{"choices":[],"usage":{"prompt_tokens":2000,"completion_tokens":1000}}`,
				} {
					_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
					w.(http.Flusher).Flush()
				}
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"c1","model":"`+req.Model+`","choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1000,"completion_tokens":500}}`)
		case "/v1/messages":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"m1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":10,"output_tokens":5}}`)
		default:
			http.NotFound(w, r)
		}
	})
}

const chatBody = `{"model":"gpt-5-mini","messages":[{"role":"user","content":"hi"}]}`

func agentHeaders(runID string) http.Header {
	h := http.Header{"Authorization": {"Bearer agent-own-key"}, "Content-Type": {"application/json"}}
	if runID != "" {
		h.Set(HeaderRunID, runID)
	}
	return h
}

func TestModelCallForwarded(t *testing.T) {
	llm := fakeLLM(t)
	p, rec := newTestProxy(t, testBundle(llm.URL, "http://mcp.invalid"))

	w := serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", chatBody, agentHeaders("run-1"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok"`) {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}

	got := llm.lastRequest(t)
	if got.Path != "/v1/chat/completions" {
		t.Errorf("upstream path = %s", got.Path)
	}
	if a := got.Header.Get("Authorization"); a != "Bearer sk-platform-openai" {
		t.Errorf("upstream Authorization = %q, want the platform credential", a)
	}
	if got.Header.Get(HeaderRunID) != "" {
		t.Error("run header was forwarded upstream")
	}

	step := rec.last(t)
	if !step.Decision.Allowed || step.RunID != "run-1" || step.Model != "gpt-5-mini" || step.Provider != "openai" || step.StatusCode != http.StatusOK {
		t.Errorf("step = %+v", step)
	}
	// 1000 input tokens at $1/M plus 500 output tokens at $2/M.
	if step.Usage == nil || step.Usage.InputTokens != 1000 || step.Usage.OutputTokens != 500 || step.Usage.CostMicros != 2000 {
		t.Errorf("usage = %+v", step.Usage)
	}
	if step.Request != nil {
		t.Error("payload captured although capture mode is Metadata")
	}

	usage := p.Tracker().Usage(p.Tracker().Run("run-1"))
	if usage.Steps != 1 || usage.Tokens != 1500 || usage.Cost != money.MustParse("0.002") {
		t.Errorf("run usage = %+v", usage)
	}
}

func TestModelCallStreamingUsage(t *testing.T) {
	llm := fakeLLM(t)
	p, rec := newTestProxy(t, testBundle(llm.URL, "http://mcp.invalid"))

	body := `{"model":"gpt-5-mini","stream":true,"messages":[]}`
	w := serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", body, agentHeaders("run-s"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "[DONE]") || !strings.Contains(w.Body.String(), `"lo"`) {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	var sent struct {
		StreamOptions struct {
			IncludeUsage bool `json:"include_usage"`
		} `json:"stream_options"`
	}
	if err := json.Unmarshal(llm.lastRequest(t).Body, &sent); err != nil || !sent.StreamOptions.IncludeUsage {
		t.Errorf("stream usage was not requested upstream: %s", llm.lastRequest(t).Body)
	}
	step := rec.last(t)
	if !step.Stream || step.Usage == nil || step.Usage.InputTokens != 2000 || step.Usage.OutputTokens != 1000 || step.Usage.CostMicros != 4000 {
		t.Errorf("step = %+v, usage = %+v", step, step.Usage)
	}
}

func TestModelCallAnthropicCredential(t *testing.T) {
	llm := fakeLLM(t)
	p, rec := newTestProxy(t, testBundle(llm.URL, "http://mcp.invalid"))

	h := http.Header{"X-Api-Key": {"agent-own-key"}, "Anthropic-Version": {"2023-06-01"}}
	w := serve(p.Handler(), http.MethodPost, "/llm/anthropic/v1/messages", `{"model":"claude-x","max_tokens":10,"messages":[]}`, h)
	if w.Code != http.StatusOK {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	got := llm.lastRequest(t)
	if got.Header.Get("X-Api-Key") != "sk-platform-anthropic" || got.Header.Get("Authorization") != "" {
		t.Errorf("upstream credentials: X-Api-Key=%q Authorization=%q", got.Header.Get("X-Api-Key"), got.Header.Get("Authorization"))
	}
	if got.Header.Get("Anthropic-Version") != "2023-06-01" {
		t.Error("provider headers were not forwarded")
	}
	if step := rec.lastCall(t); step.Usage == nil || step.Usage.InputTokens != 10 || step.Usage.OutputTokens != 5 || step.Usage.CostMicros != 0 {
		t.Errorf("usage = %+v", step.Usage)
	}
}

func TestModelCallDenials(t *testing.T) {
	llm := fakeLLM(t)
	tests := []struct {
		name       string
		mutate     func(b *config.Bundle)
		target     string
		body       string
		status     int
		code       string
		source     policy.Source
		reasonPart string
	}{
		{
			name:   "model not granted",
			target: "/llm/openai/chat/completions", body: `{"model":"gpt-4o","messages":[]}`,
			status: http.StatusForbidden, code: "kap_denied", source: policy.SourceCapability, reasonPart: "gpt-4o",
		},
		{
			name:   "provider not granted",
			target: "/llm/gemini/chat/completions", body: chatBody,
			status: http.StatusForbidden, code: "kap_denied", source: policy.SourceCapability, reasonPart: "gemini",
		},
		{
			name:   "unsupported endpoint",
			target: "/llm/openai/images/generations", body: chatBody,
			status: http.StatusBadRequest, code: "kap_bad_request", source: policy.SourceCapability,
		},
		{
			name: "guardrail",
			mutate: func(b *config.Bundle) {
				b.Policies = append(b.Policies, denyPolicy(kapv1alpha1.PolicyRule{
					Name: "no-mini", Action: kapv1alpha1.RuleActionDeny,
					Match:   kapv1alpha1.RuleMatch{Models: []string{"openai/gpt-5-mini"}},
					Message: "mini models are not allowed in production",
				}))
			},
			target: "/llm/openai/chat/completions", body: chatBody,
			status: http.StatusForbidden, code: "kap_denied", source: policy.SourcePolicy, reasonPart: "not allowed in production",
		},
		{
			name: "quarantined agent",
			mutate: func(b *config.Bundle) {
				b.Agent.Spec.Quarantine = &kapv1alpha1.QuarantineSpec{Reason: "incident"}
			},
			target: "/llm/openai/chat/completions", body: chatBody,
			status: http.StatusForbidden, code: "kap_denied", source: policy.SourceAgentState, reasonPart: "quarantined",
		},
		{
			name: "suspended agent",
			mutate: func(b *config.Bundle) {
				b.Agent.Spec.Suspend = true
			},
			target: "/llm/openai/chat/completions", body: chatBody,
			status: http.StatusForbidden, code: "kap_denied", source: policy.SourceAgentState, reasonPart: "suspended",
		},
		{
			name: "stopped run",
			mutate: func(b *config.Bundle) {
				b.StoppedRuns = map[string]string{"run-d": "stopped by operator"}
			},
			target: "/llm/openai/chat/completions", body: chatBody,
			status: http.StatusForbidden, code: "kap_run_limit_exceeded", source: policy.SourceLimit, reasonPart: "stopped by operator",
		},
		{
			name:   "invalid body",
			target: "/llm/openai/chat/completions", body: `{"model":`,
			status: http.StatusBadRequest, code: "kap_bad_request",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := len(llm.received())
			b := testBundle(llm.URL, "http://mcp.invalid")
			if tt.mutate != nil {
				tt.mutate(b)
			}
			p, rec := newTestProxy(t, b)
			w := serve(p.Handler(), http.MethodPost, tt.target, tt.body, agentHeaders("run-d"))
			if w.Code != tt.status || w.Header().Get("X-Kap-Error") != tt.code {
				t.Fatalf("response = %d %q %s", w.Code, w.Header().Get("X-Kap-Error"), w.Body)
			}
			if len(llm.received()) != before {
				t.Error("denied request reached the provider")
			}
			step := rec.last(t)
			if step.Decision.Allowed || step.Decision.Source != tt.source || !strings.Contains(step.Decision.Reason, tt.reasonPart) {
				t.Errorf("decision = %+v", step.Decision)
			}
			if tt.reasonPart != "" && !strings.Contains(w.Body.String(), tt.reasonPart) {
				t.Errorf("response does not explain the denial: %s", w.Body)
			}
		})
	}
}

func TestModelCallRunLimits(t *testing.T) {
	llm := fakeLLM(t)
	b := testBundle(llm.URL, "http://mcp.invalid")
	b.Agent.Spec.Limits = &kapv1alpha1.RunLimits{MaxSteps: ptr.To[int32](2)}
	p, rec := newTestProxy(t, b)

	for i := range 2 {
		if w := serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", chatBody, agentHeaders("run-l")); w.Code != http.StatusOK {
			t.Fatalf("call %d: status = %d", i+1, w.Code)
		}
	}
	w := serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", chatBody, agentHeaders("run-l"))
	if w.Code != http.StatusForbidden || w.Header().Get("X-Kap-Error") != "kap_run_limit_exceeded" {
		t.Fatalf("third call: %d %s", w.Code, w.Body)
	}
	if d := rec.last(t).Decision; d.Source != policy.SourceLimit || d.Limit != "maxSteps" {
		t.Errorf("decision = %+v", d)
	}
	// Other runs are not affected.
	if w := serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", chatBody, agentHeaders("run-other")); w.Code != http.StatusOK {
		t.Errorf("other run: status = %d", w.Code)
	}
}

func TestListModelsFiltered(t *testing.T) {
	llm := fakeLLM(t)
	p, rec := newTestProxy(t, testBundle(llm.URL, "http://mcp.invalid"))

	w := serve(p.Handler(), http.MethodGet, "/llm/openai/models", "", agentHeaders(""))
	if w.Code != http.StatusOK {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), "gpt-5-mini") || strings.Contains(w.Body.String(), "gpt-4o") {
		t.Errorf("model list = %s", w.Body)
	}
	steps := rec.all()
	if len(steps) != 2 {
		t.Fatalf("steps = %+v", steps)
	}
	if step := steps[0]; !step.Decision.Allowed || step.Usage != nil {
		t.Errorf("step = %+v", step)
	}
	// A call outside any run is a run of its own, which ends with the call.
	if ended := steps[1]; ended.Kind != event.KindRunEnded || ended.RunID != steps[0].RunID || !strings.HasPrefix(ended.RunID, "req-") {
		t.Errorf("run end = %+v", ended)
	}
	if p.Tracker().Len() != 0 {
		t.Error("ephemeral run was not ended")
	}
}

func TestModelCallUpstreamUnreachable(t *testing.T) {
	llm := fakeLLM(t)
	llm.Close()
	p, rec := newTestProxy(t, testBundle(llm.URL, "http://mcp.invalid"))

	w := serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", chatBody, agentHeaders("run-u"))
	if w.Code != http.StatusBadGateway || w.Header().Get("X-Kap-Error") != "kap_upstream_error" {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	if step := rec.last(t); step.Error == "" || !step.Decision.Allowed {
		t.Errorf("step = %+v", step)
	}
}

func TestModelCallFullCapture(t *testing.T) {
	llm := fakeLLM(t)
	b := testBundle(llm.URL, "http://mcp.invalid")
	b.Agent.Spec.Observability = &kapv1alpha1.ObservabilitySpec{PayloadCapture: kapv1alpha1.PayloadCaptureFull}
	p, rec := newTestProxy(t, b)

	serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", chatBody, agentHeaders("run-c"))
	if step := rec.last(t); !strings.Contains(string(step.Request), `"hi"`) {
		t.Errorf("captured request = %s", step.Request)
	}
}

// A provider could read these requests as a call of gpt-4o, which is not
// granted, or stream the response of a call that is not accounted as a stream.
func TestModelCallAmbiguousRequests(t *testing.T) {
	llm := fakeLLM(t)
	p, rec := newTestProxy(t, testBundle(llm.URL, "http://tools.invalid"))
	for name, body := range map[string]string{
		"second model":        `{"model":"gpt-4o","MODEL":"gpt-5-mini","messages":[]}`,
		"repeated model":      `{"model":"gpt-4o","model":"gpt-5-mini","messages":[]}`,
		"second stream field": `{"model":"gpt-5-mini","stream":true,"Stream":false,"messages":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			w := serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", body, agentHeaders("run-1"))
			if w.Code != http.StatusBadRequest || w.Header().Get("X-Kap-Error") != "kap_bad_request" {
				t.Errorf("response = %d %s", w.Code, w.Body)
			}
			if step := rec.last(t); step.Decision.Allowed {
				t.Errorf("step = %+v", step)
			}
		})
	}
	if len(llm.received()) != 0 {
		t.Error("an ambiguous request reached the provider")
	}
}
