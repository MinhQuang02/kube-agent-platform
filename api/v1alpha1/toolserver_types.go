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

	// Tools optionally declares the tools offered by the server. Declared tools
	// are used for inventory and access analysis before the server is first
	// contacted; discovered tools are added automatically.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=512
	// +optional
	Tools []ToolDefinition `json:"tools,omitempty"`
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
