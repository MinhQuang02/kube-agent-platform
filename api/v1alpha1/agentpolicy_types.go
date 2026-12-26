package v1alpha1

import (
	"time"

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
// +kubebuilder:validation:Enum=Deny;Audit;RequireApproval
type RuleAction string

const (
	// RuleActionDeny rejects the request.
	RuleActionDeny RuleAction = "Deny"

	// RuleActionAudit allows the request and records the match.
	RuleActionAudit RuleAction = "Audit"

	// RuleActionRequireApproval holds a tool call until a reviewer approves
	// it, and denies it if a reviewer denies it or no decision is made in time.
	RuleActionRequireApproval RuleAction = "RequireApproval"
)

// Operation is a kind of request issued by an agent.
// +kubebuilder:validation:Enum=ModelCall;ToolCall;AgentCall;Egress
type Operation string

const (
	// OperationModelCall is a call to a model provider.
	OperationModelCall Operation = "ModelCall"

	// OperationToolCall is a call to a tool on a tool server.
	OperationToolCall Operation = "ToolCall"

	// OperationAgentCall is a message sent to another agent over the A2A
	// protocol.
	OperationAgentCall Operation = "AgentCall"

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
	// denied if any enforced rule with the Deny action matches it, and held
	// for approval if an enforced rule with the RequireApproval action does.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=128
	Rules []PolicyRule `json:"rules"`
}

// PolicyRule matches requests and applies an action to them.
// +kubebuilder:validation:XValidation:rule="self.action == 'RequireApproval' || !has(self.approval)",message="approval is only valid with the RequireApproval action"
// +kubebuilder:validation:XValidation:rule="self.action != 'RequireApproval' || (has(self.match) && ((has(self.match.tools) && size(self.match.tools) > 0) || (has(self.match.operations) && size(self.match.operations) > 0 && self.match.operations.all(o, o == 'ToolCall'))))",message="RequireApproval rules apply to tool calls only: set match.tools, or match.operations to [ToolCall]"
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

	// Message is returned to the agent when the rule denies a request. For
	// RequireApproval rules, it is shown to reviewers.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Message string `json:"message,omitempty"`

	// Approval configures the review of the tool calls that a RequireApproval
	// rule holds.
	// +optional
	Approval *ApprovalSettings `json:"approval,omitempty"`
}

// Bounds and default of ApprovalSettings.Timeout.
const (
	DefaultApprovalTimeout = 10 * time.Minute
	MinApprovalTimeout     = 10 * time.Second
	MaxApprovalTimeout     = 24 * time.Hour
)

// ApprovalSettings configures the review of held tool calls.
type ApprovalSettings struct {
	// Timeout is how long a held tool call waits for a decision. A call that
	// is not decided in time expires and is denied. An approved call must be
	// executed within the same duration after the approval. Defaults to 10m;
	// must be between 10s and 24h.
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('10s') && duration(self) <= duration('24h')",message="timeout must be between 10s and 24h"
	// +optional
	Timeout *metav1.Duration `json:"timeout,omitempty"`

	// Reviewers restricts who may decide. A reviewer must match one of the
	// entries, in addition to being authorized to update approvals/approval
	// in the namespace. Empty allows every authorized user.
	// +kubebuilder:validation:MaxItems=32
	// +optional
	Reviewers []Reviewer `json:"reviewers,omitempty"`

	// Webhooks are notified when the rule holds a tool call and when its
	// approval is decided, expires or is canceled.
	// +kubebuilder:validation:MaxItems=4
	// +optional
	Webhooks []ApprovalWebhook `json:"webhooks,omitempty"`
}

// ApprovalWebhook is an HTTP endpoint that is notified of approvals.
type ApprovalWebhook struct {
	// URLSecretRef names the key of a Secret in the policy's namespace that
	// holds the HTTP or HTTPS URL notifications are posted to, such as the
	// URL of a chat channel's incoming webhook.
	URLSecretRef SecretKeyReference `json:"urlSecretRef"`

	// SigningKeySecretRef names the key of a Secret in the policy's namespace
	// that holds the key notifications are signed with, using HMAC-SHA256.
	// +optional
	SigningKeySecretRef *SecretKeyReference `json:"signingKeySecretRef,omitempty"`

	// IncludeArguments adds the arguments of the held tool call to the
	// notifications. They are omitted by default, since receivers such as
	// chat channels may reach people who may not read approvals.
	// +optional
	IncludeArguments bool `json:"includeArguments,omitempty"`
}

// ReviewerKind is the kind of subject a Reviewer names.
// +kubebuilder:validation:Enum=User;Group
type ReviewerKind string

// Reviewer kinds.
const (
	ReviewerKindUser  ReviewerKind = "User"
	ReviewerKindGroup ReviewerKind = "Group"
)

// Reviewer names a user or group, as authenticated by the Kubernetes API
// server, that may decide held tool calls.
type Reviewer struct {
	// Kind is User or Group.
	Kind ReviewerKind `json:"kind"`

	// Name is the user name or group name. Service accounts are users named
	// system:serviceaccount:<namespace>:<name>.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// RuleMatch selects requests by operation and target. Empty fields match any
// value; non-empty fields must all match.
type RuleMatch struct {
	// Operations restricts the rule to the given request kinds.
	// +kubebuilder:validation:MaxItems=4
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

	// Agents are glob patterns matched against "<namespace>/<agent>" of the
	// called agent.
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Agents []string `json:"agents,omitempty"`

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

// AgentPolicy defines guardrails evaluated for every model call, tool call,
// agent call and egress connection of the selected agents.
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
