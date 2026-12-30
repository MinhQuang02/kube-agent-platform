package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AnomalyType is the kind of deviation an Anomaly reports.
type AnomalyType string

// Anomaly types.
const (
	// AnomalyNewAccess is the first use of a model, tool, agent or host, or the
	// first execution of a program or access to a file, by an agent within
	// the baseline window.
	AnomalyNewAccess AnomalyType = "NewAccess"
	// AnomalyRunOutlier is a run whose total far exceeds those of the
	// agent's recent runs.
	AnomalyRunOutlier AnomalyType = "RunOutlier"
)

// Anomaly is behavior of an agent that deviates from the agent's own recent
// history. The creation timestamp is when it occurred.
type Anomaly struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Agent string `json:"agent"`
	// Run is the run in which the anomaly occurred.
	Run  string      `json:"run,omitempty"`
	Type AnomalyType `json:"type"`
	// Message describes the anomaly for people.
	Message string `json:"message"`
	// Access is what a NewAccess used for the first time.
	Access *AnomalousAccess `json:"access,omitempty"`
	// Metric is the total of a RunOutlier compared with the baseline.
	Metric *AnomalousMetric `json:"metric,omitempty"`
}

// AnomalousAccess is the target of an access.
type AnomalousAccess struct {
	// Kind is Model, Tool, Agent, Host, Program or File.
	Kind string `json:"kind"`
	// Target is provider/model, server/tool, namespace/name, the host name or
	// a path.
	Target string `json:"target"`
}

// AnomalousMetric compares a total of a run with the agent's recent runs.
type AnomalousMetric struct {
	// Name is the total: costMicros, tokens, modelCalls, toolCalls,
	// agentCalls, egressConnections, denials or durationMs.
	Name  string `json:"name"`
	Value int64  `json:"value"`
	// Threshold is the lowest value that is reported.
	Threshold int64 `json:"threshold"`
	// Percentile95 is the 95th percentile of the baseline runs.
	Percentile95 int64 `json:"percentile95"`
	// Runs is the number of runs in the baseline.
	Runs int64 `json:"runs"`
}

// AnomalyList is a page of anomalies, most recent first.
type AnomalyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`

	Items []Anomaly `json:"items"`
}
