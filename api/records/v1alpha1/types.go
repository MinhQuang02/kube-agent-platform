// Package v1alpha1 contains the types of the records.kap.dev v1alpha1 API,
// which the KAP server serves through the Kubernetes API server's aggregation
// layer: the recorded runs of agents, their audit chains and summaries of the
// fleet of agents.
package v1alpha1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// GroupVersion is the group and version of the API.
var GroupVersion = schema.GroupVersion{Group: "records.kap.dev", Version: "v1alpha1"}

// AgentLabel is the label that carries the agent of a run. Lists of runs can
// be filtered by it with a label selector.
const AgentLabel = "kap.dev/agent"

// Run is a recorded execution of an agent. Its name is the run ID.
type Run struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	Agent string `json:"agent"`
	// Mode is the workload mode of the agent: Service, Task or Scheduled.
	Mode string `json:"mode,omitempty"`
	// Revision is the name of the AgentRevision that executed the run, if the
	// agent has revisions.
	Revision   string     `json:"revision,omitempty"`
	StartedAt  time.Time  `json:"startedAt"`
	LastStepAt time.Time  `json:"lastStepAt"`
	EndedAt    *time.Time `json:"endedAt,omitempty"`
	// Origin identifies the call of another agent that started the run, if one
	// did: the run that made the call, the run at the start of the chain of
	// calls and the number of calls in it.
	Origin *event.Origin `json:"origin,omitempty"`
	// User is the user that the run acted for, if the agent authenticates its
	// users and the request that started the run carried a user's token.
	User    *event.User `json:"user,omitempty"`
	Summary RunSummary  `json:"summary"`
	// Scores are the evaluation scores of the run, ordered by name.
	Scores []RunScore `json:"scores,omitempty"`

	// Steps are the recorded steps in the order they happened. They are
	// included only when a run is read through its agent.
	Steps []event.Step `json:"steps,omitempty"`
}

// RunSummary counts the steps of a run and totals their usage. Steps count
// the run's governed requests; runtime events observed in the run's pod are
// counted apart.
type RunSummary struct {
	Steps             int64 `json:"steps"`
	ModelCalls        int64 `json:"modelCalls"`
	ToolCalls         int64 `json:"toolCalls"`
	AgentCalls        int64 `json:"agentCalls"`
	EgressConnections int64 `json:"egressConnections"`
	Denials           int64 `json:"denials"`
	// Errors counts the allowed model, tool and agent calls that failed: the
	// upstream answered with a server error or not at all. ToolErrors counts
	// the tool calls whose result reports an error.
	Errors       int64 `json:"errors"`
	ToolErrors   int64 `json:"toolErrors"`
	InputTokens  int64 `json:"inputTokens"`
	OutputTokens int64 `json:"outputTokens"`
	// CostMicros is the cost of the run's model calls in millionths of a US
	// dollar.
	CostMicros int64 `json:"costMicros"`
	// RuntimeEvents counts the process executions, network connections and
	// file accesses observed in the run's pod.
	RuntimeEvents int64 `json:"runtimeEvents,omitempty"`
}

// RunList is a page of runs, most recently started first.
type RunList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`
	Items           []Run `json:"items"`
}

// AuditChain is a page of an agent's audit chain. Its name is the agent's
// name.
type AuditChain struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	// Records are the chain records in sequence order, each with the
	// recorded step it attests.
	Records []audit.Record `json:"records"`
	// Checkpoints are the signed checkpoints of the chain. They are included
	// in the first page only.
	Checkpoints []audit.Checkpoint `json:"checkpoints,omitempty"`
	// RetainedSince is the time before which step data may have been removed
	// by the retention policy.
	RetainedSince time.Time `json:"retainedSince,omitzero"`
	// Next is the sequence number that the next page starts from, zero on
	// the last page.
	Next int64 `json:"next,omitempty"`
}
