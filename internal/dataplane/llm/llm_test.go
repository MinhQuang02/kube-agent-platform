package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
)

const (
	openAI    = kapv1alpha1.ProviderTypeOpenAI
	anthropic = kapv1alpha1.ProviderTypeAnthropic
)

func TestClassifyEndpoint(t *testing.T) {
	tests := []struct {
		provider kapv1alpha1.ProviderType
		method   string
		path     string
		want     Endpoint
		wantErr  bool
	}{
		{openAI, "POST", "/chat/completions", EndpointChatCompletions, false},
		{openAI, "POST", "chat/completions/", EndpointChatCompletions, false},
		{openAI, "POST", "/responses", EndpointResponses, false},
		{openAI, "POST", "/embeddings", EndpointEmbeddings, false},
		{openAI, "GET", "/models", EndpointListModels, false},
		{openAI, "GET", "/chat/completions", "", true},
		{openAI, "POST", "/images/generations", "", true},
		{openAI, "POST", "/v1/messages", "", true},
		{anthropic, "POST", "/v1/messages", EndpointMessages, false},
		{anthropic, "POST", "/v1/messages/count_tokens", EndpointCountTokens, false},
		{anthropic, "GET", "/v1/models", EndpointListModels, false},
		{anthropic, "POST", "/v1/messages/batches", "", true},
	}
	for _, tt := range tests {
		got, err := ClassifyEndpoint(tt.provider, tt.method, tt.path)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("ClassifyEndpoint(%s, %s, %s) = %q, %v; want %q, err=%v", tt.provider, tt.method, tt.path, got, err, tt.want, tt.wantErr)
		}
		if err != nil && !errors.Is(err, ErrUnsupportedEndpoint) {
			t.Errorf("error %v does not wrap ErrUnsupportedEndpoint", err)
		}
	}
}

func TestPrepareRequest(t *testing.T) {
	req, body, err := PrepareRequest(openAI, EndpointChatCompletions,
		[]byte(`{"model":"gpt-5-mini","stream":true,"max_completion_tokens":256,"stream_options":{"foo":1},"messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if req.Model != "gpt-5-mini" || !req.Stream || req.MaxOutputTokens != 256 || !req.Billable() {
		t.Errorf("request = %+v", req)
	}
	var doc struct {
		StreamOptions map[string]any `json:"stream_options"`
		Messages      []any          `json:"messages"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.StreamOptions["include_usage"] != true || doc.StreamOptions["foo"] != float64(1) || doc.Messages == nil {
		t.Errorf("rewritten body = %s", body)
	}

	original := []byte(`{"model":"claude-x","stream":true,"max_tokens":100}`)
	req, body, err = PrepareRequest(anthropic, EndpointMessages, original)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, original) {
		t.Errorf("anthropic body rewritten: %s", body)
	}
	if req.MaxOutputTokens != 100 {
		t.Errorf("max output tokens = %d", req.MaxOutputTokens)
	}

	if _, _, err := PrepareRequest(openAI, EndpointChatCompletions, []byte(`{"messages":[]}`)); err == nil {
		t.Error("missing model accepted")
	}
	if _, _, err := PrepareRequest(openAI, EndpointChatCompletions, []byte(`not json`)); err == nil {
		t.Error("invalid JSON accepted")
	}
	if req, _, err := PrepareRequest(openAI, EndpointListModels, nil); err != nil || req.Billable() {
		t.Errorf("list models: %+v, %v", req, err)
	}
}

func record(t *testing.T, provider kapv1alpha1.ProviderType, stream bool, chunks ...string) (Usage, bool) {
	t.Helper()
	r := NewUsageRecorder(provider, stream)
	for _, c := range chunks {
		if n, err := r.Write([]byte(c)); err != nil || n != len(c) {
			t.Fatalf("Write() = %d, %v", n, err)
		}
	}
	return r.Finish()
}

func TestUsageOpenAIChat(t *testing.T) {
	u, ok := record(t, openAI, false, `{"id":"x","usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,`,
		`"prompt_tokens_details":{"cached_tokens":30}}}`)
	if !ok || u != (Usage{InputTokens: 70, CachedInputTokens: 30, OutputTokens: 20}) {
		t.Errorf("usage = %+v, %v", u, ok)
	}
}

func TestUsageOpenAIChatStream(t *testing.T) {
	// Lines are split across writes to exercise partial line buffering.
	u, ok := record(t, openAI, true,
		"data: {\"choices\":[{\"delta\":{\"content\":\"po\"}}]}\n\nda",
		"ta: {\"choices\":[{\"delta\":{\"content\":\"ng\"}}]}\r\n\r\n",
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":38,\"completion_tokens\":17,\"completion_tokens_details\":{\"reasoning_tokens\":14}}}\n\n",
		"data: [DONE]\n\n")
	if !ok || u != (Usage{InputTokens: 38, OutputTokens: 17}) {
		t.Errorf("usage = %+v, %v", u, ok)
	}
}

func TestUsageOpenAIResponsesStream(t *testing.T) {
	u, ok := record(t, openAI, true,
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n",
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":50,\"input_tokens_details\":{\"cached_tokens\":10},\"output_tokens\":5}}}\n\n")
	if !ok || u != (Usage{InputTokens: 40, CachedInputTokens: 10, OutputTokens: 5}) {
		t.Errorf("usage = %+v, %v", u, ok)
	}
}

func TestUsageAnthropicMessage(t *testing.T) {
	u, ok := record(t, anthropic, false,
		`{"type":"message","usage":{"input_tokens":12,"cache_read_input_tokens":100,"cache_creation_input_tokens":40,"output_tokens":9}}`)
	if !ok || u != (Usage{InputTokens: 12, CachedInputTokens: 100, CacheWriteTokens: 40, OutputTokens: 9}) {
		t.Errorf("usage = %+v, %v", u, ok)
	}
}

func TestUsageAnthropicStream(t *testing.T) {
	stream := strings.Join([]string{
		"event: message_start",
		`data: {"type":"message_start","message":{"usage":{"input_tokens":25,"output_tokens":1}}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"pong"}}`,
		"",
		"event: message_delta",
		`data: {"type":"message_delta","usage":{"output_tokens":15}}`,
		"",
		"event: message_stop",
		`data: {"type":"message_stop"}`,
		"",
	}, "\n")
	u, ok := record(t, anthropic, true, stream)
	if !ok || u != (Usage{InputTokens: 25, OutputTokens: 15}) {
		t.Errorf("usage = %+v, %v", u, ok)
	}
}

func TestUsageAnthropicStreamWithInputInDelta(t *testing.T) {
	// Some compatible servers report zero input tokens at message start and the
	// real counts in message_delta.
	u, ok := record(t, anthropic, true,
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":0,\"output_tokens\":0}}}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"input_tokens\":19,\"output_tokens\":30}}\n\n")
	if !ok || u != (Usage{InputTokens: 19, OutputTokens: 30}) {
		t.Errorf("usage = %+v, %v", u, ok)
	}
}

func TestUsageWithoutUsage(t *testing.T) {
	if _, ok := record(t, openAI, false, `{"error":{"message":"bad"}}`); ok {
		t.Error("usage reported for an error body")
	}
	if _, ok := record(t, openAI, true, "data: {\"choices\":[]}\n\n", "data: [DONE]"); ok {
		t.Error("usage reported for a stream without usage")
	}
	if _, ok := record(t, openAI, false, "not json"); ok {
		t.Error("usage reported for invalid JSON")
	}
}

func TestUsageStreamWithoutTrailingNewline(t *testing.T) {
	u, ok := record(t, openAI, true, `data: {"usage":{"prompt_tokens":3,"completion_tokens":4}}`)
	if !ok || u.Total() != 7 {
		t.Errorf("usage = %+v, %v", u, ok)
	}
}

func TestPricingCost(t *testing.T) {
	cached := kapv1alpha1.Money("0.30")
	p, err := PricingFrom(&kapv1alpha1.ModelPricing{
		InputPerMillionTokens:       "3.00",
		OutputPerMillionTokens:      "15.00",
		CachedInputPerMillionTokens: &cached,
	})
	if err != nil {
		t.Fatal(err)
	}
	u := Usage{InputTokens: 1_000, CachedInputTokens: 10_000, CacheWriteTokens: 1_000, OutputTokens: 2_000}
	// (1000+1000)*3 + 10000*0.30 + 2000*15 per million = 0.006 + 0.003 + 0.03
	if got, want := p.Cost(u), money.MustParse("0.039"); got != want {
		t.Errorf("Cost() = %s, want %s", got, want)
	}
	if p, err := PricingFrom(nil); err != nil || p.Cost(u) != 0 {
		t.Errorf("nil pricing = %+v, %v", p, err)
	}
	noCache, err := PricingFrom(&kapv1alpha1.ModelPricing{InputPerMillionTokens: "1", OutputPerMillionTokens: "2"})
	if err != nil || noCache.CachedInput != noCache.Input {
		t.Errorf("cached input price does not default to input price: %+v, %v", noCache, err)
	}
}

func TestWriteError(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteError(rec, openAI, ErrorDenied, "model gpt-x is not granted")
	if rec.Code != http.StatusForbidden || rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("status %d, headers %v", rec.Code, rec.Header())
	}
	var oa struct {
		Error struct {
			Message, Type, Code string
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &oa); err != nil || oa.Error.Code != "kap_denied" || oa.Error.Message == "" {
		t.Errorf("openai error body = %s", rec.Body)
	}

	rec = httptest.NewRecorder()
	WriteError(rec, anthropic, ErrorBudgetExhausted, "budget exhausted")
	var an struct {
		Type  string
		Error struct{ Type, Message string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &an); err != nil || rec.Code != http.StatusTooManyRequests ||
		an.Type != "error" || an.Error.Type != "rate_limit_error" {
		t.Errorf("anthropic error: %d %s", rec.Code, rec.Body)
	}
}

func TestFilterModelList(t *testing.T) {
	body := []byte(`{"object":"list","data":[{"id":"gpt-5","x":1},{"id":"gpt-4o"},{"id":"gpt-5-mini"}],"has_more":false}`)
	out, err := FilterModelList(body, func(m string) bool { return strings.HasPrefix(m, "gpt-5") })
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Object  string
		HasMore bool `json:"has_more"`
		Data    []map[string]any
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Object != "list" || len(doc.Data) != 2 || doc.Data[0]["x"] != float64(1) {
		t.Errorf("filtered list = %s", out)
	}
	if _, err := FilterModelList([]byte("nope"), func(string) bool { return true }); err == nil {
		t.Error("invalid body accepted")
	}
}

func TestReplaceModel(t *testing.T) {
	got, err := ReplaceModel([]byte(`{"mo-del":"a","max_tokens":12345678901234567890,"nested":{"model":"a"}}`), "b/c")
	if err != nil || string(got) != `{"max_tokens":12345678901234567890,"model":"b/c","nested":{"model":"a"}}` {
		t.Errorf("body = %s, %v", got, err)
	}
	if _, err := ReplaceModel([]byte(`{"model":"a","MODEL":"b"}`), "c"); err == nil {
		t.Error("a body with two models was accepted")
	}
}

func TestStreamUsageCannotBeDisabled(t *testing.T) {
	_, body, err := PrepareRequest(kapv1alpha1.ProviderTypeOpenAI, EndpointChatCompletions,
		[]byte(`{"model":"a","stream":true,"streamOptions":{"include_usage":false,"x":1}}`))
	if err != nil || string(body) != `{"model":"a","stream":true,"stream_options":{"include_usage":true,"x":1}}` {
		t.Errorf("body = %s, %v", body, err)
	}
	if _, _, err := PrepareRequest(kapv1alpha1.ProviderTypeOpenAI, EndpointChatCompletions,
		[]byte(`{"model":"a","stream":true,"stream_options":{},"Stream_Options":{}}`)); err == nil {
		t.Error("a body with two stream options was accepted")
	}
}
