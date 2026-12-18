package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// PolicyMode controls whether a policy is enforced or only evaluated.
// +kubebuilder:validation:Enum=Enforce;DryRun
type PolicyMode string

const (
	// PolicyModeEnforce applies rule actions.
	PolicyModeEnforce PolicyMode = "Enforce"

	// PolicyModeDryRun evaluates rules and records the decisions they would have
	// produced without affecting requests.
	PolicyModeDryRun PolicyMode = "DryRun"
)

// RuleAction is the action taken when a rule matches.
// +kubebuilder:validation:Enum=Deny;Audit
type RuleAction string

const (
	// RuleActionDeny rejects the request.
	RuleActionDeny RuleAction = "Deny"

	// RuleActionAudit allows the request and records the match.
	RuleActionAudit RuleAction = "Audit"
)

// Operation is a kind of request issued by an agent.
// +kubebuilder:validation:Enum=ModelCall;ToolCall;Egress
type Operation string

const (
	// OperationModelCall is a call to a model provider.
	OperationModelCall Operation = "ModelCall"

	// OperationToolCall is a call to a tool on a tool server.
	OperationToolCall Operation = "ToolCall"

	// OperationEgress is a direct outbound connection to an external host.
	OperationEgress Operation = "Egress"
)

// Policy condition reasons.
const (
	ReasonPolicyAccepted = "Accepted"
	ReasonPolicyInvalid  = "InvalidRule"
)

// AgentPolicySpec defines guardrails that restrict what selected agents may do
// within the capabilities granted by their Agent specs.
type AgentPolicySpec struct {
	// AgentSelector selects the Agents in the namespace that the policy applies
	// to. An empty selector selects all Agents in the namespace.
	// +optional
	AgentSelector metav1.LabelSelector `json:"agentSelector,omitempty"`

	// Mode controls whether rule actions are applied or only recorded.
	// +kubebuilder:default=Enforce
	// +optional
	Mode PolicyMode `json:"mode,omitempty"`

	// Rules are evaluated for every request of a selected agent. A request is
	// denied if any enforced rule with the Deny action matches it.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=128
	Rules []PolicyRule `json:"rules"`
}

// PolicyRule matches requests and applies an action to them.
type PolicyRule struct {
	// Name identifies the rule within the policy.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// Action taken when the rule matches.
	Action RuleAction `json:"action"`

	// Match selects the requests the rule applies to.
	// +optional
	Match RuleMatch `json:"match,omitempty"`

	// When is an optional CEL expression that must evaluate to true for the rule
	// to match. The expression can reference the variables agent, run and request.
	// +kubebuilder:validation:MaxLength=4096
	// +optional
	When string `json:"when,omitempty"`

	// Message is returned to the agent when the rule denies a request.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Message string `json:"message,omitempty"`
}

// RuleMatch selects requests by operation and target. Empty fields match any
// value; non-empty fields must all match.
type RuleMatch struct {
	// Operations restricts the rule to the given request kinds.
	// +kubebuilder:validation:MaxItems=3
	// +optional
	Operations []Operation `json:"operations,omitempty"`

	// Models are glob patterns matched against "<provider>/<model>".
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Models []string `json:"models,omitempty"`

	// Tools are glob patterns matched against "<server>/<tool>".
	// +kubebuilder:validation:MaxItems=128
	// +optional
	Tools []string `json:"tools,omitempty"`

	// Hosts are host name patterns for egress requests. A leading "*." matches
	// any subdomain.
	// +kubebuilder:validation:MaxItems=128
	// +optional
	Hosts []string `json:"hosts,omitempty"`
}

// AgentPolicyStatus defines the observed state of an AgentPolicy.
type AgentPolicyStatus struct {
	// ObservedGeneration is the most recent generation observed by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions represent the latest observations of the policy's state.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// MatchedAgents is the number of Agents selected by the policy.
	// +optional
	MatchedAgents int32 `json:"matchedAgents"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:categories=kap
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Agents",type=integer,JSONPath=`.status.matchedAgents`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// AgentPolicy defines guardrails evaluated for every model call, tool call and
// egress connection of the selected agents.
type AgentPolicy struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AgentPolicySpec   `json:"spec"`
	Status AgentPolicyStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AgentPolicyList contains a list of AgentPolicy.
type AgentPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AgentPolicy `json:"items"`
}

func init() {
	registerTypes(&AgentPolicy{}, &AgentPolicyList{})
}
