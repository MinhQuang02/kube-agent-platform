// Package llm implements the provider-specific parts of the model proxy: parsing
// requests, extracting token usage from responses, computing costs and
// formatting errors for the OpenAI and Anthropic APIs.
package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/strictjson"
)

// Endpoint identifies a model API operation.
type Endpoint string

// Supported endpoints. Requests to other paths are rejected, so that every call
// that can incur cost is accounted for.
const (
	EndpointChatCompletions Endpoint = "chat.completions"
	EndpointResponses       Endpoint = "responses"
	EndpointEmbeddings      Endpoint = "embeddings"
	EndpointMessages        Endpoint = "messages"
	EndpointCountTokens     Endpoint = "messages.count_tokens"
	EndpointListModels      Endpoint = "models.list"
)

// ErrUnsupportedEndpoint is returned for API paths the proxy does not govern.
var ErrUnsupportedEndpoint = errors.New("endpoint is not supported by the platform")

// Request holds the fields of a model API request that governance decisions
// depend on.
type Request struct {
	Endpoint Endpoint
	// Model is the requested model. It is empty for endpoints that do not
	// target a model, such as listing models.
	Model string
	// Stream reports whether the response is streamed as server-sent events.
	Stream bool
	// MaxOutputTokens is the requested upper bound of output tokens, or 0 if
	// the request does not set one.
	MaxOutputTokens int64
}

// Billable reports whether the endpoint consumes tokens.
func (r *Request) Billable() bool {
	switch r.Endpoint {
	case EndpointChatCompletions, EndpointResponses, EndpointEmbeddings, EndpointMessages:
		return true
	}
	return false
}

// ClassifyEndpoint maps an HTTP method and an API path relative to the
// provider's base URL to an endpoint.
func ClassifyEndpoint(provider kapv1alpha1.ProviderType, method, path string) (Endpoint, error) {
	path = "/" + strings.Trim(path, "/")
	var ep Endpoint
	switch provider {
	case kapv1alpha1.ProviderTypeOpenAI:
		switch path {
		case "/chat/completions":
			ep = EndpointChatCompletions
		case "/responses":
			ep = EndpointResponses
		case "/embeddings":
			ep = EndpointEmbeddings
		case "/models":
			ep = EndpointListModels
		}
	case kapv1alpha1.ProviderTypeAnthropic:
		switch path {
		case "/v1/messages":
			ep = EndpointMessages
		case "/v1/messages/count_tokens":
			ep = EndpointCountTokens
		case "/v1/models":
			ep = EndpointListModels
		}
	}
	if ep == "" {
		return "", fmt.Errorf("%w: %s %s", ErrUnsupportedEndpoint, method, path)
	}
	wantMethod := http.MethodPost
	if ep == EndpointListModels {
		wantMethod = http.MethodGet
	}
	if method != wantMethod {
		return "", fmt.Errorf("%w: %s %s", ErrUnsupportedEndpoint, method, path)
	}
	return ep, nil
}

// requestFields is the subset of request bodies inspected by the proxy. The
// field names cover both APIs.
type requestFields struct {
	Model               string `json:"model"`
	Stream              bool   `json:"stream"`
	MaxTokens           int64  `json:"max_tokens"`
	MaxCompletionTokens int64  `json:"max_completion_tokens"`
	MaxOutputTokens     int64  `json:"max_output_tokens"`
}

// PrepareRequest parses a request body and returns the governance fields
// together with the body to forward. For streamed chat completions it enables
// usage reporting in the final stream chunk, which is otherwise omitted.
func PrepareRequest(provider kapv1alpha1.ProviderType, endpoint Endpoint, body []byte) (Request, []byte, error) {
	req := Request{Endpoint: endpoint}
	if endpoint == EndpointListModels {
		return req, body, nil
	}
	var f requestFields
	if err := strictjson.Unmarshal(body, &f); err != nil {
		return req, nil, fmt.Errorf("invalid request body: %w", err)
	}
	if f.Model == "" {
		return req, nil, errors.New("invalid request body: model is required")
	}
	req.Model = f.Model
	req.Stream = f.Stream
	req.MaxOutputTokens = max(f.MaxTokens, f.MaxCompletionTokens, f.MaxOutputTokens)

	if provider == kapv1alpha1.ProviderTypeOpenAI && endpoint == EndpointChatCompletions && f.Stream {
		rewritten, err := enableStreamUsage(body)
		if err != nil {
			return req, nil, err
		}
		body = rewritten
	}
	return req, body, nil
}

// enableStreamUsage sets stream_options.include_usage to true while preserving
// all other fields of the request.
func enableStreamUsage(body []byte) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("invalid request body: %w", err)
	}
	opts := map[string]json.RawMessage{}
	if raw, ok := doc["stream_options"]; ok && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if err := json.Unmarshal(raw, &opts); err != nil {
			return nil, fmt.Errorf("invalid stream_options: %w", err)
		}
	}
	opts["include_usage"] = json.RawMessage("true")
	encoded, err := json.Marshal(opts)
	if err != nil {
		return nil, err
	}
	doc["stream_options"] = encoded
	return json.Marshal(doc)
}
