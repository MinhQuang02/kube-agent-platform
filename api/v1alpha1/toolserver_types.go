package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ToolProtocol identifies the protocol spoken by a tool server.
// +kubebuilder:validation:Enum=MCP
type ToolProtocol string

const (
	// ToolProtocolMCP is the Model Context Protocol over Streamable HTTP.
	ToolProtocolMCP ToolProtocol = "MCP"
)

// ToolServerSpec defines a tool server endpoint and its credentials.
// +kubebuilder:validation:XValidation:rule="!has(self.credentialsRef) || !has(self.identityToken) || self.identityToken.header.lowerAscii() != 'authorization'",message="identityToken.header must name another header than Authorization when credentialsRef is set"
// +kubebuilder:validation:XValidation:rule="!has(self.credentialsRef) || !has(self.userToken) || self.userToken.header.lowerAscii() != 'authorization'",message="userToken.header must name another header than Authorization when credentialsRef is set"
// +kubebuilder:validation:XValidation:rule="!has(self.identityToken) || !has(self.userToken) || self.identityToken.header.lowerAscii() != self.userToken.header.lowerAscii()",message="identityToken and userToken must use different headers"
type ToolServerSpec struct {
	// Protocol spoken by the server.
	// +kubebuilder:default=MCP
	// +optional
	Protocol ToolProtocol `json:"protocol,omitempty"`

	// URL is the endpoint of the server, for example
	// https://mcp.example.com/mcp or http://tools.default.svc:8080/mcp.
	// +kubebuilder:validation:Pattern=`^https?://[^\s]+$`
	// +kubebuilder:validation:MaxLength=2048
	URL string `json:"url"`

	// CredentialsRef references the Secret key holding a bearer token that the
	// platform presents to the server. The token is never exposed to agents.
	// +optional
	CredentialsRef *SecretKeyReference `json:"credentialsRef,omitempty"`

	// IdentityToken makes the platform present a short-lived token that
	// identifies the calling agent, its pod and the run of each request,
	// signed by the platform, so that the server can authorize and audit
	// requests per agent.
	// +optional
	IdentityToken *IdentityTokenSpec `json:"identityToken,omitempty"`

	// UserToken makes the platform call the server on behalf of the user of each
	// run, with a token of the user that is limited to the server. The platform
	// obtains it from the IdentityProvider of the agent's users in exchange for
	// the token of the request that started the run. Tool calls outside a run of
	// a user are denied.
	// +optional
	UserToken *UserTokenSpec `json:"userToken,omitempty"`

	// Tools optionally declares the tools offered by the server. Declared tools
	// are used for inventory and access analysis before the server is first
	// contacted; discovered tools are added automatically.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=512
	// +optional
	Tools []ToolDefinition `json:"tools,omitempty"`
}

// IdentityTokenSpec configures the identity tokens presented to a tool server.
type IdentityTokenSpec struct {
	// Header carries the token. Tokens in the Authorization header use the
	// Bearer scheme; other headers carry the bare token.
	// +kubebuilder:default=Authorization
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9-]+$`
	// +kubebuilder:validation:MaxLength=128
	// +optional
	Header string `json:"header,omitempty"`

	// Audience of the tokens, which the server verifies. Defaults to the
	// server's URL.
	// +kubebuilder:validation:MaxLength=2048
	// +optional
	Audience string `json:"audience,omitempty"`
}

// UserTokenSpec describes the tokens with which agents call a tool server on
// behalf of their users. At least one of audience, resource and scopes is
// required, so that the tokens are limited to what the server needs.
// +kubebuilder:validation:XValidation:rule="has(self.audience) || has(self.resource) || (has(self.scopes) && size(self.scopes) > 0)",message="at least one of audience, resource and scopes is required"
type UserTokenSpec struct {
	// Audience is the name under which the identity provider knows the server,
	// such as the ID of its OAuth client.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	// +optional
	Audience string `json:"audience,omitempty"`

	// Resource is the URI of the server, for identity providers that support
	// resource indicators.
	// +kubebuilder:validation:Pattern=`^[A-Za-z][A-Za-z0-9+.-]*:[^\s#]+$`
	// +kubebuilder:validation:MaxLength=2048
	// +optional
	Resource string `json:"resource,omitempty"`

	// Scopes to request for the token.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:Pattern=`^[\x21\x23-\x5B\x5D-\x7E]+$`
	// +kubebuilder:validation:items:MaxLength=256
	// +optional
	Scopes []string `json:"scopes,omitempty"`

	// Header carries the token. Tokens in the Authorization header use the
	// Bearer scheme; other headers carry the bare token.
	// +kubebuilder:default=Authorization
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9-]+$`
	// +kubebuilder:validation:MaxLength=128
	// +optional
	Header string `json:"header,omitempty"`
}

// HeaderOrDefault returns the header that carries the token.
func (s *UserTokenSpec) HeaderOrDefault() string {
	if s.Header == "" {
		return "Authorization"
	}
	return s.Header
}

// IdentityTokenHeader returns the header that carries identity tokens, or an
// empty string if the server does not receive them.
func (s *ToolServerSpec) IdentityTokenHeader() string {
	switch {
	case s.IdentityToken == nil:
		return ""
	case s.IdentityToken.Header == "":
		return "Authorization"
	default:
		return s.IdentityToken.Header
	}
}

// IdentityTokenAudience returns the audience of identity tokens.
func (s *ToolServerSpec) IdentityTokenAudience() string {
	if s.IdentityToken != nil && s.IdentityToken.Audience != "" {
		return s.IdentityToken.Audience
	}
	return s.URL
}

// ToolDefinition describes a tool offered by a tool server.
type ToolDefinition struct {
	// Name of the tool.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Name string `json:"name"`

	// Description of the tool.
	// +kubebuilder:validation:MaxLength=2048
	// +optional
	Description string `json:"description,omitempty"`

	// ReadOnly indicates that the tool does not modify external state.
	// +optional
	ReadOnly bool `json:"readOnly,omitempty"`
}

// ToolServerStatus defines the observed state of a ToolServer.
type ToolServerStatus struct {
	// ObservedGeneration is the most recent generation observed by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions represent the latest observations of the server's state.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:categories=kap
// +kubebuilder:printcolumn:name="Protocol",type=string,JSONPath=`.spec.protocol`
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.spec.url`,priority=1
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ToolServer is a tool endpoint, such as an MCP server, that agents call through
// the platform.
type ToolServer struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ToolServerSpec   `json:"spec"`
	Status ToolServerStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ToolServerList contains a list of ToolServer.
type ToolServerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ToolServer `json:"items"`
}

func init() {
	registerTypes(&ToolServer{}, &ToolServerList{})
}
