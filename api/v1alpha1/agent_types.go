package v1alpha1

import (
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AgentMode describes the lifecycle of an agent workload and how its runs are delimited.
// +kubebuilder:validation:Enum=Service;Task;Scheduled
type AgentMode string

const (
	// AgentModeService is a long-running agent that serves requests. Each inbound
	// request is a run.
	AgentModeService AgentMode = "Service"

	// AgentModeTask is an agent that executes AgentTasks to completion. Each task
	// runs in its own pod, and each pod is a run.
	AgentModeTask AgentMode = "Task"

	// AgentModeScheduled is an agent that runs on a cron schedule. Each scheduled
	// execution is a run.
	AgentModeScheduled AgentMode = "Scheduled"
)

// PayloadCaptureMode controls how much request and response content the flight
// recorder stores for each step of a run.
// +kubebuilder:validation:Enum=Metadata;Full
type PayloadCaptureMode string

const (
	// PayloadCaptureMetadata records step metadata (models, tools, token counts,
	// policy decisions) without prompt, completion or argument content.
	PayloadCaptureMetadata PayloadCaptureMode = "Metadata"

	// PayloadCaptureFull additionally records redacted request and response content.
	PayloadCaptureFull PayloadCaptureMode = "Full"
)

// Agent condition types and reasons.
const (
	// ConditionSuspended indicates that the agent is suspended and its workload scaled to zero.
	ConditionSuspended = "Suspended"

	// ConditionQuarantined indicates that all network traffic of the agent is blocked.
	ConditionQuarantined = "Quarantined"

	// ConditionSLORulesReady indicates whether the Prometheus rules of the
	// agent's service level objectives are applied.
	ConditionSLORulesReady = "SLORulesReady"

	ReasonReconciled        = "Reconciled"
	ReasonReconcileFailed   = "ReconcileFailed"
	ReasonSuspended         = "Suspended"
	ReasonQuarantined       = "Quarantined"
	ReasonActive            = "Active"
	ReasonWaitingForPods    = "WaitingForPods"
	ReasonInvalidReferences = "InvalidReferences"

	// ReasonRulesApplied reports that the SLO rules are applied.
	ReasonRulesApplied = "RulesApplied"
	// ReasonPrometheusOperatorMissing reports that the PrometheusRule API is
	// not available in the cluster.
	ReasonPrometheusOperatorMissing = "PrometheusOperatorNotInstalled"
)

// AgentSpec defines the desired state of an Agent.
// +kubebuilder:validation:XValidation:rule="self.mode != 'Scheduled' || !has(self.workload.template) || has(self.schedule)",message="schedule is required for managed Scheduled agents"
// +kubebuilder:validation:XValidation:rule="!has(self.replicas) || self.mode == 'Service'",message="replicas is only supported for Service agents"
type AgentSpec struct {
	// Mode determines which workload the platform manages and how runs are delimited.
	// +kubebuilder:default=Service
	// +optional
	Mode AgentMode `json:"mode,omitempty"`

	// Owner identifies the team or individual accountable for the agent.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Owner string `json:"owner,omitempty"`

	// Description is a human-readable summary of the agent's purpose.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Description string `json:"description,omitempty"`

	// Workload defines the pods that run the agent, either as a template managed by
	// the platform or as a selector that attaches to existing pods.
	Workload AgentWorkload `json:"workload"`

	// Replicas is the number of pods for managed Service agents.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`

	// Schedule configures managed Scheduled agents.
	// +optional
	Schedule *ScheduleSpec `json:"schedule,omitempty"`

	// Runtime configures workload isolation.
	// +optional
	Runtime *RuntimeSpec `json:"runtime,omitempty"`

	// Models lists the model providers the agent may call and, optionally, which
	// of their models. Model calls that are not granted here are denied.
	// +listType=map
	// +listMapKey=provider
	// +kubebuilder:validation:MaxItems=32
	// +optional
	Models []ModelAccess `json:"models,omitempty"`

	// Tools lists the tool servers the agent may call and, optionally, which of
	// their tools. Tool calls that are not granted here are denied.
	// +listType=map
	// +listMapKey=server
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Tools []ToolAccess `json:"tools,omitempty"`

	// Egress lists the external hosts the agent may connect to directly. All other
	// outbound connections are denied.
	// +optional
	Egress *EgressSpec `json:"egress,omitempty"`

	// Limits bounds the resources a single run may consume.
	// +optional
	Limits *RunLimits `json:"limits,omitempty"`

	// Observability configures what the flight recorder captures for this agent.
	// +optional
	Observability *ObservabilitySpec `json:"observability,omitempty"`

	// Suspend stops the agent: managed workloads are scaled to zero, schedules are
	// paused, new AgentTasks stay pending, and governed pods may not start new runs.
	// +optional
	Suspend bool `json:"suspend,omitempty"`

	// Quarantine blocks all network traffic of the agent's pods while keeping them
	// running for investigation.
	// +optional
	Quarantine *QuarantineSpec `json:"quarantine,omitempty"`

	// SLOs are service level objectives of the agent. When the Prometheus
	// Operator is installed, the controller turns them into recording rules
	// and multi-window, multi-burn-rate alerting rules.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	// +optional
	SLOs []ServiceLevelObjective `json:"slos,omitempty"`
}

// SLIType is the indicator that a service level objective measures.
// +kubebuilder:validation:Enum=Availability;Latency;Denials;ToolErrors;RunCost
type SLIType string

const (
	// SLIAvailability is the proportion of allowed model or tool calls that the
	// upstream served without a server error or a connection failure.
	SLIAvailability SLIType = "Availability"
	// SLILatency is the proportion of allowed model or tool calls that
	// complete within the threshold.
	SLILatency SLIType = "Latency"
	// SLIDenials is the proportion of the agent's requests that are not denied.
	SLIDenials SLIType = "Denials"
	// SLIToolErrors is the proportion of allowed tool calls whose result does
	// not report an error.
	SLIToolErrors SLIType = "ToolErrors"
	// SLIRunCost is the proportion of completed runs that cost at most the
	// threshold.
	SLIRunCost SLIType = "RunCost"
)

// StepKind selects model calls or tool calls.
// +kubebuilder:validation:Enum=ModelCall;ToolCall
type StepKind string

// Step kinds.
const (
	StepKindModelCall StepKind = "ModelCall"
	StepKindToolCall  StepKind = "ToolCall"
)

// ServiceLevelObjective is a target for the proportion of good events of an
// indicator over a rolling window.
// +kubebuilder:validation:XValidation:rule="double(self.target) > 0.0",message="target must be greater than 0"
// +kubebuilder:validation:XValidation:rule="!(self.indicator in ['Latency', 'RunCost']) || has(self.threshold)",message="threshold is required for the Latency and RunCost indicators"
// +kubebuilder:validation:XValidation:rule="self.indicator in ['Latency', 'RunCost'] || !has(self.threshold)",message="threshold applies to the Latency and RunCost indicators only"
// +kubebuilder:validation:XValidation:rule="self.indicator != 'Latency' || self.threshold in ['10ms', '50ms', '100ms', '250ms', '500ms', '1s', '2.5s', '5s', '10s', '30s', '1m', '2m']",message="the latency threshold must be one of 10ms, 50ms, 100ms, 250ms, 500ms, 1s, 2.5s, 5s, 10s, 30s, 1m, 2m"
// +kubebuilder:validation:XValidation:rule="self.indicator != 'RunCost' || self.threshold in ['0.0001', '0.001', '0.01', '0.05', '0.1', '0.25', '0.5', '1', '2.5', '5', '10', '25']",message="the run cost threshold must be one of 0.0001, 0.001, 0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 25 (US dollars)"
// +kubebuilder:validation:XValidation:rule="self.indicator in ['Availability', 'Latency'] || !has(self.operation)",message="operation applies to the Availability and Latency indicators only"
type ServiceLevelObjective struct {
	// Name identifies the objective within the agent.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// Indicator is what the objective measures.
	Indicator SLIType `json:"indicator"`

	// Target is the objective as a percentage of good events, less than 100,
	// for example "99.5".
	// +kubebuilder:validation:Pattern=`^[0-9]{1,2}(\.[0-9]{1,4})?$`
	Target string `json:"target"`

	// WindowDays is the rolling period over which the objective is
	// evaluated.
	// +kubebuilder:default=28
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=90
	// +optional
	WindowDays int32 `json:"windowDays,omitempty"`

	// Threshold is the latency of the Latency indicator, as a duration, or the
	// cost of the RunCost indicator, in US dollars. Thresholds are limited to
	// the bucket boundaries of the platform's histograms.
	// +optional
	Threshold string `json:"threshold,omitempty"`

	// Operation selects model calls or tool calls for the Availability and
	// Latency indicators. It defaults to ModelCall.
	// +optional
	Operation StepKind `json:"operation,omitempty"`
}

// AgentWorkload defines the pods that run an agent. Exactly one of template or
// selector must be set.
// +kubebuilder:validation:XValidation:rule="has(self.template) != has(self.selector)",message="exactly one of template or selector must be set"
type AgentWorkload struct {
	// Template is the pod template for agents managed by the platform. The
	// platform creates a Deployment, Job or CronJob from it depending on the mode.
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	// +kubebuilder:validation:Type=object
	// +optional
	Template *corev1.PodTemplateSpec `json:"template,omitempty"`

	// Selector attaches the agent to existing pods in the same namespace that match
	// the given labels, for example pods created by a Helm chart.
	// +optional
	Selector *metav1.LabelSelector `json:"selector,omitempty"`
}

// ScheduleSpec configures the schedule of a Scheduled agent.
type ScheduleSpec struct {
	// Cron is the schedule in Cron format.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Cron string `json:"cron"`

	// TimeZone is the IANA time zone name used to interpret the schedule.
	// Defaults to the time zone of the kube-controller-manager.
	// +optional
	TimeZone *string `json:"timeZone,omitempty"`

	// ConcurrencyPolicy specifies how to treat concurrent executions.
	// +kubebuilder:validation:Enum=Allow;Forbid;Replace
	// +kubebuilder:default=Forbid
	// +optional
	ConcurrencyPolicy batchv1.ConcurrencyPolicy `json:"concurrencyPolicy,omitempty"`
}

// RuntimeSpec configures workload isolation.
type RuntimeSpec struct {
	// RuntimeClassName selects the RuntimeClass, for example a gVisor or Kata
	// Containers runtime, used for the agent's pods.
	// +optional
	RuntimeClassName *string `json:"runtimeClassName,omitempty"`
}

// ModelAccess grants access to a ModelProvider.
type ModelAccess struct {
	// Provider is the name of a ModelProvider in the agent's namespace.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Provider string `json:"provider"`

	// Allow lists the model names the agent may use. Glob patterns such as
	// "gpt-5*" are supported. When empty, all models of the provider are allowed.
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Allow []string `json:"allow,omitempty"`
}

// ToolAccess grants access to a ToolServer.
type ToolAccess struct {
	// Server is the name of a ToolServer in the agent's namespace.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Server string `json:"server"`

	// Allow lists the tool names the agent may call. Glob patterns are supported.
	// When empty, all tools of the server are allowed.
	// +kubebuilder:validation:MaxItems=256
	// +optional
	Allow []string `json:"allow,omitempty"`
}

// EgressSpec defines direct outbound access for an agent.
type EgressSpec struct {
	// AllowedHosts lists host names the agent may connect to. Entries are exact
	// host names or wildcards with a leading "*." that match any subdomain.
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:Pattern=`^(\*\.)?[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	// +optional
	AllowedHosts []string `json:"allowedHosts,omitempty"`
}

// RunLimits bounds the resources a single run may consume. When a limit is
// reached, further model and tool calls of the run are rejected.
type RunLimits struct {
	// MaxSteps is the maximum number of model and tool calls in a run.
	// +kubebuilder:validation:Minimum=1
	// +optional
	MaxSteps *int32 `json:"maxSteps,omitempty"`

	// MaxToolCalls is the maximum number of tool calls in a run.
	// +kubebuilder:validation:Minimum=1
	// +optional
	MaxToolCalls *int32 `json:"maxToolCalls,omitempty"`

	// MaxTokens is the maximum number of input and output tokens in a run.
	// +kubebuilder:validation:Minimum=1
	// +optional
	MaxTokens *int64 `json:"maxTokens,omitempty"`

	// MaxCost is the maximum model cost of a run in US dollars.
	// +optional
	MaxCost *Money `json:"maxCost,omitempty"`

	// MaxDuration is the maximum wall-clock duration of a run.
	// +optional
	MaxDuration *metav1.Duration `json:"maxDuration,omitempty"`

	// LoopDetection stops runs that repeat the same tool call.
	// +optional
	LoopDetection *LoopDetection `json:"loopDetection,omitempty"`
}

// LoopDetection configures detection of repetitive tool calls.
type LoopDetection struct {
	// MaxIdenticalToolCalls is the number of calls with the same tool and the same
	// arguments allowed in a run. The next identical call is rejected.
	// +kubebuilder:validation:Minimum=2
	MaxIdenticalToolCalls int32 `json:"maxIdenticalToolCalls"`
}

// ObservabilitySpec configures flight recording for an agent.
type ObservabilitySpec struct {
	// PayloadCapture controls how much request and response content is recorded.
	// +kubebuilder:default=Metadata
	// +optional
	PayloadCapture PayloadCaptureMode `json:"payloadCapture,omitempty"`
}

// QuarantineSpec describes an active quarantine.
type QuarantineSpec struct {
	// Reason explains why the agent was quarantined.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Reason string `json:"reason,omitempty"`
}

// WorkloadReference identifies a workload object managed for an agent.
type WorkloadReference struct {
	// Kind of the workload, for example Deployment or CronJob.
	Kind string `json:"kind"`

	// Name of the workload.
	Name string `json:"name"`
}

// AgentStatus defines the observed state of an Agent.
type AgentStatus struct {
	// ObservedGeneration is the most recent generation observed by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions represent the latest observations of the agent's state.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ServiceAccountName is the identity used by managed agent pods.
	// +optional
	ServiceAccountName string `json:"serviceAccountName,omitempty"`

	// Workload references the workload object managed for the agent, if any.
	// +optional
	Workload *WorkloadReference `json:"workload,omitempty"`

	// Pods is the number of running pods governed by the agent.
	// +optional
	Pods int32 `json:"pods"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:categories=kap
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Owner",type=string,JSONPath=`.spec.owner`,priority=1
// +kubebuilder:printcolumn:name="Pods",type=integer,JSONPath=`.status.pods`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Agent declares an AI agent workload together with the capabilities, limits and
// observability settings under which it is governed.
type Agent struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AgentSpec   `json:"spec"`
	Status AgentStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AgentList contains a list of Agent.
type AgentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Agent `json:"items"`
}

func init() {
	registerTypes(&Agent{}, &AgentList{})
}
