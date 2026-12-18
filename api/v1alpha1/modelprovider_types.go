package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ProviderType identifies the wire protocol of a model provider.
// +kubebuilder:validation:Enum=OpenAI;Anthropic
type ProviderType string

const (
	// ProviderTypeOpenAI is the OpenAI API, including OpenAI-compatible servers.
	ProviderTypeOpenAI ProviderType = "OpenAI"

	// ProviderTypeAnthropic is the Anthropic Messages API.
	ProviderTypeAnthropic ProviderType = "Anthropic"
)

// Default endpoints used when ModelProviderSpec.BaseURL is empty.
const (
	DefaultOpenAIBaseURL    = "https://api.openai.com/v1"
	DefaultAnthropicBaseURL = "https://api.anthropic.com"
)

// ModelProvider condition reasons.
const (
	ReasonCredentialsFound   = "CredentialsFound"
	ReasonCredentialsMissing = "CredentialsMissing"
)

// ModelProviderSpec defines a model API endpoint, its credentials and pricing.
type ModelProviderSpec struct {
	// Type is the wire protocol of the provider.
	Type ProviderType `json:"type"`

	// BaseURL is the endpoint prefix to which client API paths are appended.
	// Defaults to https://api.openai.com/v1 for OpenAI and
	// https://api.anthropic.com for Anthropic.
	// +kubebuilder:validation:Pattern=`^https?://[^\s]+$`
	// +kubebuilder:validation:MaxLength=2048
	// +optional
	BaseURL string `json:"baseURL,omitempty"`

	// CredentialsRef references the Secret key that holds the provider API key.
	// The key is only read by the platform and is never exposed to agents.
	// +optional
	CredentialsRef *SecretKeyReference `json:"credentialsRef,omitempty"`

	// Models lists the models served by the provider with the pricing used for
	// cost accounting. Calls to models that are not listed are accounted with
	// zero cost.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=256
	// +optional
	Models []ModelDefinition `json:"models,omitempty"`
}

// ModelDefinition describes a model served by a provider.
type ModelDefinition struct {
	// Name is the model identifier used in API requests.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Name string `json:"name"`

	// Pricing is the price of the model in US dollars.
	// +optional
	Pricing *ModelPricing `json:"pricing,omitempty"`
}

// ModelPricing is the price of a model in US dollars per one million tokens.
type ModelPricing struct {
	// InputPerMillionTokens is the price of one million uncached input tokens.
	InputPerMillionTokens Money `json:"inputPerMillionTokens"`

	// OutputPerMillionTokens is the price of one million output tokens.
	OutputPerMillionTokens Money `json:"outputPerMillionTokens"`

	// CachedInputPerMillionTokens is the price of one million cached input tokens.
	// Defaults to the uncached input price.
	// +optional
	CachedInputPerMillionTokens *Money `json:"cachedInputPerMillionTokens,omitempty"`
}

// ModelProviderStatus defines the observed state of a ModelProvider.
type ModelProviderStatus struct {
	// ObservedGeneration is the most recent generation observed by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions represent the latest observations of the provider's state.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:categories=kap
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="Base URL",type=string,JSONPath=`.spec.baseURL`,priority=1
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ModelProvider is a model API endpoint that agents call through the platform.
// The platform injects the provider credentials, so agents never hold API keys.
type ModelProvider struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ModelProviderSpec   `json:"spec"`
	Status ModelProviderStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ModelProviderList contains a list of ModelProvider.
type ModelProviderList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ModelProvider `json:"items"`
}

// EffectiveBaseURL returns the configured base URL or the default for the provider type.
func (s *ModelProviderSpec) EffectiveBaseURL() string {
	if s.BaseURL != "" {
		return s.BaseURL
	}
	switch s.Type {
	case ProviderTypeAnthropic:
		return DefaultAnthropicBaseURL
	default:
		return DefaultOpenAIBaseURL
	}
}

func init() {
	registerTypes(&ModelProvider{}, &ModelProviderList{})
}
