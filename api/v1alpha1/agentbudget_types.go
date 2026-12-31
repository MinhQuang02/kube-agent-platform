package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// BudgetScope determines whether a budget is shared or applied per agent.
// +kubebuilder:validation:Enum=Shared;PerAgent
type BudgetScope string

const (
	// BudgetScopeShared applies one limit to the combined usage of all selected agents.
	BudgetScopeShared BudgetScope = "Shared"

	// BudgetScopePerAgent applies the limit to each selected agent individually.
	BudgetScopePerAgent BudgetScope = "PerAgent"
)

// BudgetPeriod is the calendar period after which usage resets. Periods are
// aligned to UTC.
// +kubebuilder:validation:Enum=Daily;Weekly;Monthly
type BudgetPeriod string

const (
	// BudgetPeriodDaily resets usage at 00:00 UTC every day.
	BudgetPeriodDaily BudgetPeriod = "Daily"

	// BudgetPeriodWeekly resets usage at 00:00 UTC every Monday.
	BudgetPeriodWeekly BudgetPeriod = "Weekly"

	// BudgetPeriodMonthly resets usage at 00:00 UTC on the first day of every month.
	BudgetPeriodMonthly BudgetPeriod = "Monthly"
)

// ExhaustionAction is the action taken when a budget is exhausted.
// +kubebuilder:validation:Enum=Block;Alert
type ExhaustionAction string

const (
	// ExhaustionActionBlock rejects model calls until the period resets.
	ExhaustionActionBlock ExhaustionAction = "Block"

	// ExhaustionActionAlert only raises an alert.
	ExhaustionActionAlert ExhaustionAction = "Alert"
)

// Budget condition types.
const (
	// ConditionExhausted indicates that usage reached the budget limit in the current period.
	ConditionExhausted = "Exhausted"

	// ConditionFallbackActive indicates that usage reached the percentage from which on
	// models are replaced in the current period.
	ConditionFallbackActive = "FallbackActive"
)

// AgentBudget condition reasons.
const (
	// ReasonReplacementUnavailable means that a replacement model of the budget
	// cannot be used, or that its cost is not known.
	ReasonReplacementUnavailable = "ReplacementUnavailable"
)

// DefaultFallbackPercent is the default of ModelFallback.AtPercent.
const DefaultFallbackPercent = 80

// AgentBudgetSpec limits model spending of selected agents over a period.
type AgentBudgetSpec struct {
	// AgentSelector selects the Agents in the namespace that the budget applies
	// to. An empty selector selects all Agents in the namespace.
	// +optional
	AgentSelector metav1.LabelSelector `json:"agentSelector,omitempty"`

	// Scope determines whether the limit applies to the combined usage of all
	// selected agents or to each agent individually.
	// +kubebuilder:default=Shared
	// +optional
	Scope BudgetScope `json:"scope,omitempty"`

	// Period after which usage resets.
	Period BudgetPeriod `json:"period"`

	// Limit is the maximum usage per period.
	Limit BudgetLimit `json:"limit"`

	// AlertThresholds are percentages of the limit at which alerts are raised.
	// +kubebuilder:default={80}
	// +kubebuilder:validation:MaxItems=10
	// +kubebuilder:validation:items:Minimum=1
	// +kubebuilder:validation:items:Maximum=100
	// +optional
	AlertThresholds []int32 `json:"alertThresholds,omitempty"`

	// OnExhausted is the action taken when the limit is reached.
	// +kubebuilder:default=Block
	// +optional
	OnExhausted ExhaustionAction `json:"onExhausted,omitempty"`

	// ModelFallback replaces models with others, usually cheaper ones, once usage
	// comes close to the limit.
	// +optional
	ModelFallback *ModelFallback `json:"modelFallback,omitempty"`
}

// ModelFallback replaces the models of calls that generate text. Embedding models
// are never replaced.
type ModelFallback struct {
	// AtPercent is the percentage of the limit from which on models are replaced
	// until the period ends.
	// +kubebuilder:default=80
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	AtPercent int32 `json:"atPercent,omitempty"`

	// Models lists the replacements. The first one that matches the requested model
	// applies.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=32
	Models []ModelReplacement `json:"models"`
}

// ModelReplacement replaces models of a provider with another model of the provider.
type ModelReplacement struct {
	// Provider is the name of a ModelProvider in the budget's namespace.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Provider string `json:"provider"`

	// Replace lists the names of the models to replace. Glob patterns such as
	// "gpt-5*" are supported. When empty, all other models of the provider are
	// replaced.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=256
	// +optional
	Replace []string `json:"replace,omitempty"`

	// With is the model that is called instead. Agents need a grant for it.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	With string `json:"with"`
}

// BudgetLimit is a usage limit. At least one field must be set.
// +kubebuilder:validation:XValidation:rule="has(self.cost) || has(self.tokens)",message="at least one of cost or tokens must be set"
type BudgetLimit struct {
	// Cost is the maximum model cost in US dollars.
	// +optional
	Cost *Money `json:"cost,omitempty"`

	// Tokens is the maximum number of input and output tokens.
	// +kubebuilder:validation:Minimum=1
	// +optional
	Tokens *int64 `json:"tokens,omitempty"`
}

// BudgetUsage is the usage accumulated in a budget period.
type BudgetUsage struct {
	// Cost is the accumulated model cost in US dollars.
	// +optional
	Cost Money `json:"cost,omitempty"`

	// Tokens is the accumulated number of input and output tokens.
	// +optional
	Tokens int64 `json:"tokens,omitempty"`
}

// AgentBudgetStatus defines the observed state of an AgentBudget.
type AgentBudgetStatus struct {
	// ObservedGeneration is the most recent generation observed by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions represent the latest observations of the budget's state.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// PeriodStart is the start of the current period.
	// +optional
	PeriodStart *metav1.Time `json:"periodStart,omitempty"`

	// Usage is the combined usage of the selected agents in the current period.
	// +optional
	Usage BudgetUsage `json:"usage,omitempty"`

	// MatchedAgents is the number of Agents selected by the budget.
	// +optional
	MatchedAgents int32 `json:"matchedAgents"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:categories=kap
// +kubebuilder:printcolumn:name="Period",type=string,JSONPath=`.spec.period`
// +kubebuilder:printcolumn:name="Scope",type=string,JSONPath=`.spec.scope`
// +kubebuilder:printcolumn:name="Limit",type=string,JSONPath=`.spec.limit.cost`
// +kubebuilder:printcolumn:name="Spent",type=string,JSONPath=`.status.usage.cost`
// +kubebuilder:printcolumn:name="Exhausted",type=string,JSONPath=`.status.conditions[?(@.type=="Exhausted")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// AgentBudget limits the model spending of selected agents over a calendar period.
type AgentBudget struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AgentBudgetSpec   `json:"spec"`
	Status AgentBudgetStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AgentBudgetList contains a list of AgentBudget.
type AgentBudgetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AgentBudget `json:"items"`
}

func init() {
	registerTypes(&AgentBudget{}, &AgentBudgetList{})
}
