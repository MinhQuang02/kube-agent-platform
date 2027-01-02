package v1beta1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Agent workload sources and states of an AgentSummary.
const (
	WorkloadManaged  = "Managed"
	WorkloadAttached = "Attached"

	StateActive      = "Active"
	StateSuspended   = "Suspended"
	StateQuarantined = "Quarantined"
)

// AgentSummary describes an agent of the fleet: what it is, what it is granted,
// its state and its recent activity. Its name, namespace, labels, generation
// and creation time are the agent's.
type AgentSummary struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	Owner       string `json:"owner,omitempty"`
	Description string `json:"description,omitempty"`
	Mode        string `json:"mode"`
	// Workload is Managed when the platform runs the agent's pods from a
	// template, and Attached when it governs existing pods.
	Workload string `json:"workload"`
	// State is Active, Suspended or Quarantined; a quarantined agent may
	// also be suspended.
	State string `json:"state"`
	// Ready reports the agent's Ready condition.
	Ready bool `json:"ready"`
	// Rollout is the phase of the rollout of the agent's latest revision, if
	// the agent has revisions: Progressing, AwaitingPromotion, Replacing,
	// Complete or Rejected.
	Rollout string `json:"rollout,omitempty"`
	// Pods is the number of running governed pods.
	Pods int32 `json:"pods"`
	// Models lists the granted models as provider/model; model is a glob
	// pattern, * for all models of the provider.
	Models []string `json:"models,omitempty"`
	// Tools lists the granted tools as server/tool; tool is a glob pattern,
	// * for all tools of the server.
	Tools []string `json:"tools,omitempty"`
	// Agents lists the agents the agent may call, as namespace/name.
	Agents []string `json:"agents,omitempty"`
	// Hosts lists the hosts the agent may connect to directly.
	Hosts []string `json:"hosts,omitempty"`
	// SLOs lists the names of the agent's service level objectives.
	SLOs []string `json:"slos,omitempty"`

	// LastActivityTime is the time of the agent's most recent recorded step
	// within the retention period.
	LastActivityTime *time.Time `json:"lastActivityTime,omitempty"`
	// Last24Hours, Last7Days and Last30Days total the agent's recorded steps
	// over the last 24, 168 and 720 hours, in whole hours including the current
	// one and within the retention period. They are absent when run recording is
	// not configured.
	Last24Hours *Activity `json:"last24Hours,omitempty"`
	Last7Days   *Activity `json:"last7Days,omitempty"`
	Last30Days  *Activity `json:"last30Days,omitempty"`
}

// Activity totals the recorded steps of an agent over a period.
type Activity struct {
	// RunsEnded counts the runs that reported their end.
	RunsEnded         int64 `json:"runsEnded"`
	Steps             int64 `json:"steps"`
	ModelCalls        int64 `json:"modelCalls"`
	ToolCalls         int64 `json:"toolCalls"`
	AgentCalls        int64 `json:"agentCalls"`
	EgressConnections int64 `json:"egressConnections"`
	Denials           int64 `json:"denials"`
	InputTokens       int64 `json:"inputTokens"`
	OutputTokens      int64 `json:"outputTokens"`
	// CostMicros is the cost of model calls in millionths of a US dollar.
	CostMicros int64 `json:"costMicros"`
}

// AgentSummaryList is a list of agent summaries, ordered by namespace and
// name.
type AgentSummaryList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`
	Items           []AgentSummary `json:"items"`
}
