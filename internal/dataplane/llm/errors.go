package llm

import (
	"encoding/json"
	"net/http"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// ErrorKind classifies errors returned by the proxy to agents.
type ErrorKind int

const (
	// ErrorDenied means a capability or guardrail denied the request.
	ErrorDenied ErrorKind = iota
	// ErrorLimitExceeded means the run reached one of its limits.
	ErrorLimitExceeded
	// ErrorBudgetExhausted means a budget of the agent is exhausted.
	ErrorBudgetExhausted
	// ErrorBadRequest means the request could not be parsed or is not supported.
	ErrorBadRequest
	// ErrorUpstream means the provider could not be reached.
	ErrorUpstream
)

type errorSpec struct {
	status        int
	openAIType    string
	openAICode    string
	anthropicType string
}

var errorSpecs = map[ErrorKind]errorSpec{
	// Denials and exceeded run limits are permanent for the request, so they use
	// 403, which SDKs do not retry.
	ErrorDenied:          {http.StatusForbidden, "permission_denied", "kap_denied", "permission_error"},
	ErrorLimitExceeded:   {http.StatusForbidden, "permission_denied", "kap_run_limit_exceeded", "permission_error"},
	ErrorBudgetExhausted: {http.StatusTooManyRequests, "insufficient_quota", "kap_budget_exhausted", "rate_limit_error"},
	ErrorBadRequest:      {http.StatusBadRequest, "invalid_request_error", "kap_bad_request", "invalid_request_error"},
	ErrorUpstream:        {http.StatusBadGateway, "api_error", "kap_upstream_error", "api_error"},
}

// WriteError writes an error response in the format of the provider's API, so
// that agent SDKs surface it as a regular API error.
func WriteError(w http.ResponseWriter, provider kapv1alpha1.ProviderType, kind ErrorKind, message string) {
	spec := errorSpecs[kind]
	var body any
	if provider == kapv1alpha1.ProviderTypeAnthropic {
		body = map[string]any{
			"type":  "error",
			"error": map[string]string{"type": spec.anthropicType, "message": message},
		}
	} else {
		body = map[string]any{
			"error": map[string]any{"message": message, "type": spec.openAIType, "code": spec.openAICode, "param": nil},
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Kap-Error", spec.openAICode)
	w.WriteHeader(spec.status)
	_ = json.NewEncoder(w).Encode(body)
}
