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
)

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
