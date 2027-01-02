package v1beta1

import (
	"time"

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

	// PayloadCaptureFull additionally records request and response content, without
	// credentials and what redactPatterns match.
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

	// ConditionRolledOut indicates that the agent runs the revision of its spec.
	// It is absent from agents without a rollout.
	ConditionRolledOut = "RolledOut"

	// ConditionWarmPoolReady reports whether the agent's warm pool holds the
	// configured number of sandboxes. It is present on agents with a warm pool.
	ConditionWarmPoolReady = "WarmPoolReady"

	ReasonReconciled        = "Reconciled"
	ReasonReconcileFailed   = "ReconcileFailed"
	ReasonSuspended         = "Suspended"
	ReasonQuarantined       = "Quarantined"
	ReasonActive            = "Active"
	ReasonInvalidReferences = "InvalidReferences"
	// ReasonWaitingForPods reports that the Deployment of a service agent has
	// too few available pods.
	ReasonWaitingForPods = "WaitingForPods"

	// ReasonSandboxesReady means every sandbox of the warm pool can receive a task.
	ReasonSandboxesReady = "SandboxesReady"
	// ReasonWaitingForSandboxes means the warm pool holds fewer ready sandboxes
	// than its size.
	ReasonWaitingForSandboxes = "WaitingForSandboxes"
	// ReasonAgentSandboxMissing means the agent-sandbox API is not installed, so
	// that each task starts a pod of its own.
	ReasonAgentSandboxMissing = "AgentSandboxNotInstalled"

	// ReasonRulesApplied reports that the SLO rules are applied.
	ReasonRulesApplied = "RulesApplied"
	// ReasonPrometheusOperatorMissing reports that the PrometheusRule API is
	// not available in the cluster.
	ReasonPrometheusOperatorMissing = "PrometheusOperatorNotInstalled"
)

// AgentSpec defines the desired state of an Agent.
// +kubebuilder:validation:XValidation:rule="self.mode != 'Scheduled' || !has(self.workload.template) || has(self.schedule)",message="schedule is required for managed Scheduled agents"
// +kubebuilder:validation:XValidation:rule="!has(self.replicas) || self.mode == 'Service'",message="replicas is only supported for Service agents"
// +kubebuilder:validation:XValidation:rule="!has(self.a2a) || self.mode == 'Service'",message="a2a is only supported for Service agents"
// +kubebuilder:validation:XValidation:rule="!has(self.users) || self.mode == 'Service'",message="users is only supported for Service agents"
// +kubebuilder:validation:XValidation:rule="!has(self.concurrency) || self.mode == 'Service'",message="concurrency is only supported for Service agents"
// +kubebuilder:validation:XValidation:rule="!has(self.rollout) || (has(self.workload.template) && self.mode in ['Service', 'Task'])",message="rollout is only supported for managed Service and Task agents"
// +kubebuilder:validation:XValidation:rule="!has(self.runtime) || !has(self.runtime.warmPool) || (has(self.workload.template) && self.mode == 'Task')",message="runtime.warmPool is only supported for managed Task agents"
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

	// Rollout enables revisions: every change to the pod template, runtime,
	// grants or limits of the agent creates an AgentRevision, which can take over
	// the agent's work in steps. Pods are governed by the grants and limits of the
	// revision that they run.
	// +optional
	Rollout *RolloutSpec `json:"rollout,omitempty"`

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

	// Agents lists the agents that the agent may call over the Agent2Agent (A2A)
	// protocol. Calls to agents that are not granted here are denied.
	// +listType=map
	// +listMapKey=agent
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Agents []AgentAccess `json:"agents,omitempty"`

	// A2A declares that the agent serves the Agent2Agent (A2A) protocol and which
	// agents may call it. Agents without it cannot be called through the platform.
	// +optional
	A2A *A2ASpec `json:"a2a,omitempty"`

	// Users declares the identity provider that authenticates the users of the
	// agent. The platform verifies the token of each request, attributes the run
	// to its user, and can call tool servers and other agents on the user's
	// behalf.
	// +optional
	Users *UsersSpec `json:"users,omitempty"`

	// Egress lists the external hosts the agent may connect to directly. All other
	// outbound connections are denied.
	// +optional
	Egress *EgressSpec `json:"egress,omitempty"`

	// Limits bounds the resources a single run may consume.
	// +optional
	Limits *RunLimits `json:"limits,omitempty"`

	// Concurrency bounds the runs that a pod of a Service agent works on at a
	// time. Without it, a pod works on every request at once.
	// +optional
	Concurrency *ConcurrencySpec `json:"concurrency,omitempty"`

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

	// WarmPool keeps pods of a Task agent running before their task exists, so
	// that tasks start without waiting for a pod. It requires agent-sandbox in the
	// cluster; without it, each task starts a pod of its own. The agent reads its
	// task from the URL in the KAP_TASK_URL environment variable, because
	// KAP_TASK_INPUT is not set in these pods.
	// +optional
	WarmPool *WarmPoolSpec `json:"warmPool,omitempty"`
}

// WarmPoolSpec configures the pre-warmed sandboxes of a Task agent.
type WarmPoolSpec struct {
	// Size is the number of sandboxes that wait for a task. A sandbox that
	// receives a task is replaced.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=500
	Size int32 `json:"size"`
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

// AgentAccess grants calls to another agent.
type AgentAccess struct {
	// Agent is the name of the Agent that may be called.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Agent string `json:"agent"`

	// Namespace of the called agent. Defaults to the namespace of the calling
	// agent. An agent in another namespace must admit the caller in
	// spec.a2a.callers.
	// +kubebuilder:validation:MaxLength=63
	// +optional
	Namespace string `json:"namespace,omitempty"`
}

// NamespaceOr returns the namespace of the called agent, or own, the namespace
// of the calling agent, if none is set.
func (a *AgentAccess) NamespaceOr(own string) string {
	if a.Namespace != "" {
		return a.Namespace
	}
	return own
}

// A2ASpec describes how other agents reach the agent over the A2A protocol.
type A2ASpec struct {
	// URL is the base URL of the agent's A2A server within the cluster, usually
	// that of a Service. The agent card is read from
	// .well-known/agent-card.json below it, and the paths of the JSON-RPC and
	// HTTP+JSON interfaces in the card are relative to its host.
	// +kubebuilder:validation:Pattern=`^https?://[^/?#]+(/[^?#]*)?$`
	// +kubebuilder:validation:MaxLength=2048
	URL string `json:"url"`

	// Callers lists the agents that may call the agent. Empty admits every agent
	// of the agent's own namespace, and no agent of other namespaces.
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Callers []A2ACaller `json:"callers,omitempty"`

	// AgentsOnly rejects every inbound request that does not carry the identity
	// of an admitted calling agent, including requests of users and of workloads
	// that the platform does not govern. The HTTP probes declared by the pod's
	// containers remain available.
	// +optional
	AgentsOnly bool `json:"agentsOnly,omitempty"`
}

// A2ACaller admits calling agents.
type A2ACaller struct {
	// Namespace of the calling agents. Defaults to the agent's own namespace.
	// +kubebuilder:validation:MaxLength=63
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// Agent is the name of a calling agent. Empty admits every agent of the
	// namespace.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Agent string `json:"agent,omitempty"`
}

// Admits reports whether an agent may call the agent with this spec, whose
// namespace is own.
func (s *A2ASpec) Admits(own, callerNamespace, callerAgent string) bool {
	if s == nil {
		return false
	}
	if len(s.Callers) == 0 {
		return callerNamespace == own
	}
	for _, c := range s.Callers {
		namespace := c.Namespace
		if namespace == "" {
			namespace = own
		}
		if namespace == callerNamespace && (c.Agent == "" || c.Agent == callerAgent) {
			return true
		}
	}
	return false
}

// UsersSpec describes how the users of an agent are authenticated.
type UsersSpec struct {
	// IdentityProvider is the name of the IdentityProvider, in the agent's
	// namespace, that issues the tokens of the users.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	IdentityProvider string `json:"identityProvider"`

	// Audiences lists the audiences that identify the agent. A token must be
	// issued for at least one of them. Other agents that call the agent on behalf
	// of a user request tokens for the first.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=2048
	Audiences []string `json:"audiences"`

	// Header carries the token of a request, in the Authorization header with
	// the Bearer scheme.
	// +kubebuilder:default=Authorization
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9-]+$`
	// +kubebuilder:validation:MaxLength=128
	// +optional
	Header string `json:"header,omitempty"`

	// Required rejects every inbound request without the token of a user. The
	// HTTP probes declared by the pod's containers remain available. Requests
	// with an invalid token are rejected in any case.
	// +optional
	Required bool `json:"required,omitempty"`

	// ForwardToken passes the token on to the agent, for agents that verify it
	// themselves. By default, the platform removes it, and agents learn only the
	// user's subject from the X-Kap-User header.
	// +optional
	ForwardToken bool `json:"forwardToken,omitempty"`
}

// HeaderOrDefault returns the header that carries the token of a request.
func (s *UsersSpec) HeaderOrDefault() string {
	if s.Header == "" {
		return "Authorization"
	}
	return s.Header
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
// reached, further model, tool and agent calls of the run are rejected.
type RunLimits struct {
	// MaxSteps is the maximum number of model, tool and agent calls in a run.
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

	// MaxDelegationDepth is the maximum number of agent calls in a chain of
	// delegation that a call of this agent may extend. A run started by a user, a
	// task or a schedule has depth 0, and the run that an agent call starts is one
	// deeper than the caller's. Defaults to 8.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=64
	// +optional
	MaxDelegationDepth *int32 `json:"maxDelegationDepth,omitempty"`

	// LoopDetection stops runs that repeat the same tool call or send the same
	// message to an agent.
	// +optional
	LoopDetection *LoopDetection `json:"loopDetection,omitempty"`
}

// ConcurrencySpec bounds the runs that a pod works on at a time.
type ConcurrencySpec struct {
	// MaxRunsPerPod is the maximum number of runs that a pod works on at a time.
	// With 1, every model, tool and agent call of the pod during a run counts
	// toward the limits of that run, even if the agent does not pass the run on or
	// names another one.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1000
	MaxRunsPerPod int32 `json:"maxRunsPerPod"`

	// MaxWait is how long a request waits for the pod to finish a run before it is
	// rejected with status 503. With 0s, it is rejected at once. Defaults to 30s.
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('0s') && duration(self) <= duration('1h')",message="maxWait must be between 0s and 1h"
	// +optional
	MaxWait *metav1.Duration `json:"maxWait,omitempty"`
}

// DefaultMaxWait is how long requests wait for a pod that works on as many runs as
// it may, unless spec.concurrency.maxWait declares another duration.
const DefaultMaxWait = 30 * time.Second

// MaxWaitOrDefault returns how long requests wait for the pod.
func (c *ConcurrencySpec) MaxWaitOrDefault() time.Duration {
	if c.MaxWait == nil {
		return DefaultMaxWait
	}
	return c.MaxWait.Duration
}

// DefaultMaxDelegationDepth is the maximum depth of delegation between agents
// that do not declare spec.limits.maxDelegationDepth.
const DefaultMaxDelegationDepth = 8

// LoopDetection configures detection of repetitive calls.
type LoopDetection struct {
	// MaxIdenticalToolCalls is the number of calls with the same tool and the same
	// arguments, or to the same agent with the same message content, allowed in a
	// run. The next identical call is rejected.
	// +kubebuilder:validation:Minimum=2
	MaxIdenticalToolCalls int32 `json:"maxIdenticalToolCalls"`
}

// ObservabilitySpec configures flight recording for an agent.
type ObservabilitySpec struct {
	// PayloadCapture controls how much request and response content is recorded.
	// +kubebuilder:default=Metadata
	// +optional
	PayloadCapture PayloadCaptureMode `json:"payloadCapture,omitempty"`

	// RedactPatterns are RE2 regular expressions of content that is not recorded, such
	// as personal data. Their matches are replaced in recorded payloads, command lines
	// and error messages, in addition to credentials and the patterns of the platform.
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=256
	// +kubebuilder:validation:items:XValidation:rule="''.matches(self) in [true, false]",message="must be an RE2 regular expression"
	// +listType=atomic
	// +optional
	RedactPatterns []string `json:"redactPatterns,omitempty"`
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

	// Selector is the label selector of the pods of a managed Service agent, which
	// autoscalers read through the scale subresource.
	// +optional
	Selector string `json:"selector,omitempty"`

	// StableRevision is the name of the AgentRevision that the agent runs, if the
	// agent has a rollout.
	// +optional
	StableRevision string `json:"stableRevision,omitempty"`

	// CandidateRevision is the name of the AgentRevision that a rollout
	// evaluates.
	// +optional
	CandidateRevision string `json:"candidateRevision,omitempty"`

	// LatestRevision is the number of the revision that was created last. The
	// numbers of deleted revisions are not used again.
	// +optional
	LatestRevision int64 `json:"latestRevision,omitempty"`

	// Rollout is the state of the agent's rollout.
	// +optional
	Rollout *RolloutStatus `json:"rollout,omitempty"`

	// WarmPool is the state of the agent's pre-warmed sandboxes.
	// +optional
	WarmPool *WarmPoolStatus `json:"warmPool,omitempty"`
}

// WarmPoolStatus describes the pre-warmed sandboxes of an agent.
type WarmPoolStatus struct {
	// Name of the SandboxWarmPool that matches the agent's current settings.
	Name string `json:"name"`

	// Size is the number of sandboxes that the pool should hold.
	Size int32 `json:"size"`

	// Ready is the number of sandboxes that can receive a task.
	Ready int32 `json:"ready"`

	// Revision is the name of the AgentRevision that the sandboxes run, if the
	// agent has a rollout. Tasks of a candidate do not use the pool.
	// +optional
	Revision string `json:"revision,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:subresource:scale:specpath=.spec.replicas,statuspath=.status.pods,selectorpath=.status.selector
// +kubebuilder:resource:categories=kap
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Owner",type=string,JSONPath=`.spec.owner`,priority=1
// +kubebuilder:printcolumn:name="Pods",type=integer,JSONPath=`.status.pods`
// +kubebuilder:printcolumn:name="Revision",type=string,JSONPath=`.status.stableRevision`,priority=1
// +kubebuilder:printcolumn:name="Rollout",type=string,JSONPath=`.status.rollout.phase`,priority=1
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
