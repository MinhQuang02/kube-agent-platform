package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AgentTaskPhase is the lifecycle phase of an AgentTask.
// +kubebuilder:validation:Enum=Pending;Running;Succeeded;Failed;Terminated
type AgentTaskPhase string

const (
	// AgentTaskPending means the task is accepted but its pod has not started.
	AgentTaskPending AgentTaskPhase = "Pending"

	// AgentTaskRunning means the task's pod is running.
	AgentTaskRunning AgentTaskPhase = "Running"

	// AgentTaskSucceeded means the task's pod completed successfully.
	AgentTaskSucceeded AgentTaskPhase = "Succeeded"

	// AgentTaskFailed means the task's pod failed.
	AgentTaskFailed AgentTaskPhase = "Failed"

	// AgentTaskTerminated means the task was stopped by the platform, for example
	// because a run limit was exceeded or an operator killed the run.
	AgentTaskTerminated AgentTaskPhase = "Terminated"
)

// AgentTask condition reasons.
const (
	ReasonAgentNotFound   = "AgentNotFound"
	ReasonAgentNotTask    = "AgentNotTaskMode"
	ReasonAgentSuspended  = "AgentSuspended"
	ReasonJobCreated      = "JobCreated"
	ReasonJobSucceeded    = "JobSucceeded"
	ReasonJobFailed       = "JobFailed"
	ReasonRunTerminated   = "RunTerminated"
	ReasonInvalidTemplate = "InvalidTemplate"
	ReasonNoRevision      = "NoRevision"

	// ReasonSandboxClaimed means the task runs in a sandbox of the agent's warm
	// pool, or waits for one.
	ReasonSandboxClaimed   = "SandboxClaimed"
	ReasonSandboxSucceeded = "SandboxSucceeded"
	ReasonSandboxFailed    = "SandboxFailed"
)

const (
	// EnvTaskInput is the environment variable that carries AgentTaskSpec.Input
	// in pods that are created for a task.
	EnvTaskInput = "KAP_TASK_INPUT"

	// EnvTaskURL is the environment variable with the URL of the sidecar at which
	// the pods of Task agents read AgentTaskSpec.Input.
	EnvTaskURL = "KAP_TASK_URL"
)

// AgentTaskSpec defines a unit of work for a Task agent.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable"
type AgentTaskSpec struct {
	// Agent is the name of a Task-mode Agent in the same namespace.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Agent string `json:"agent"`

	// Input is what the agent should do. Agent containers read it from the URL in
	// the KAP_TASK_URL environment variable or, unless the agent has a warm pool,
	// from the KAP_TASK_INPUT environment variable.
	// +kubebuilder:validation:MaxLength=32768
	// +optional
	Input string `json:"input,omitempty"`

	// TTLSecondsAfterFinished limits the lifetime of the task's Job or sandbox
	// after it finishes. The AgentTask itself is retained.
	// +kubebuilder:validation:Minimum=0
	// +optional
	TTLSecondsAfterFinished *int32 `json:"ttlSecondsAfterFinished,omitempty"`
}

// RunUsage summarizes the resources consumed by a run.
type RunUsage struct {
	// Steps is the number of model and tool calls.
	// +optional
	Steps int32 `json:"steps,omitempty"`

	// Tokens is the number of input and output tokens.
	// +optional
	Tokens int64 `json:"tokens,omitempty"`

	// Cost is the model cost in US dollars.
	// +optional
	Cost Money `json:"cost,omitempty"`
}

// AgentTaskStatus defines the observed state of an AgentTask.
type AgentTaskStatus struct {
	// Phase is the lifecycle phase of the task.
	// +optional
	Phase AgentTaskPhase `json:"phase,omitempty"`

	// Conditions represent the latest observations of the task's state.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// RunID identifies the run that executes the task in the flight recorder.
	// +optional
	RunID string `json:"runID,omitempty"`

	// Revision is the name of the AgentRevision that executes the task, if the
	// agent has a rollout.
	// +optional
	Revision string `json:"revision,omitempty"`

	// JobName is the name of the Job that executes the task, unless a sandbox of
	// the agent's warm pool does.
	// +optional
	JobName string `json:"jobName,omitempty"`

	// SandboxClaimName is the name of the SandboxClaim that holds the sandbox of
	// the agent's warm pool that executes the task.
	// +optional
	SandboxClaimName string `json:"sandboxClaimName,omitempty"`

	// PodName is the name of the pod that executes the task.
	// +optional
	PodName string `json:"podName,omitempty"`

	// StartTime is when the task started: when its pod started, or when a waiting
	// sandbox was claimed for it.
	// +optional
	StartTime *metav1.Time `json:"startTime,omitempty"`

	// CompletionTime is when the task finished.
	// +optional
	CompletionTime *metav1.Time `json:"completionTime,omitempty"`

	// Usage summarizes the resources consumed by the run.
	// +optional
	Usage *RunUsage `json:"usage,omitempty"`

	// Message is a human-readable explanation of the current phase.
	// +optional
	Message string `json:"message,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:categories=kap
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=`.spec.agent`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Run",type=string,JSONPath=`.status.runID`,priority=1
// +kubebuilder:printcolumn:name="Cost",type=string,JSONPath=`.status.usage.cost`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// AgentTask is a unit of work executed to completion by a Task-mode Agent. Each
// AgentTask runs in its own pod and is recorded as one run.
type AgentTask struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AgentTaskSpec   `json:"spec"`
	Status AgentTaskStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AgentTaskList contains a list of AgentTask.
type AgentTaskList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AgentTask `json:"items"`
}

// IsFinished reports whether the task reached a terminal phase.
func (t *AgentTask) IsFinished() bool {
	switch t.Status.Phase {
	case AgentTaskSucceeded, AgentTaskFailed, AgentTaskTerminated:
		return true
	}
	return false
}

func init() {
	registerTypes(&AgentTask{}, &AgentTaskList{})
}
