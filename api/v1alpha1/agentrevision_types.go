package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Labels and annotations of revisions.
const (
	// LabelTrack tells the pods of an agent's stable revision from those of the
	// candidate that a rollout evaluates.
	LabelTrack = "kap.dev/track"
	// TrackStable is the value of LabelTrack for pods of the stable revision.
	TrackStable = "stable"
	// TrackCandidate is the value of LabelTrack for pods of a candidate.
	TrackCandidate = "candidate"

	// AnnotationPromoteRevision on an Agent promotes the revision it names
	// without waiting for the remaining steps of the rollout.
	AnnotationPromoteRevision = "rollout.kap.dev/promote"
	// AnnotationRejectRevision on an Agent rejects the candidate it names.
	AnnotationRejectRevision = "rollout.kap.dev/reject"
	// AnnotationRetryRevision on an Agent rolls out the settings of the rejected
	// revision it names again, as a new revision.
	AnnotationRetryRevision = "rollout.kap.dev/retry"
)

// RolloutPromotion is what happens to a candidate that completed the steps of
// its rollout.
// +kubebuilder:validation:Enum=Automatic;Manual
type RolloutPromotion string

const (
	// RolloutPromotionAutomatic makes the candidate the stable revision.
	RolloutPromotionAutomatic RolloutPromotion = "Automatic"
	// RolloutPromotionManual keeps the candidate at the weight of the last step
	// until it is promoted or rejected.
	RolloutPromotionManual RolloutPromotion = "Manual"
)

// RolloutSpec describes how a new revision of an agent replaces the stable one.
//
// A revision consists of the settings that determine what the agent does: its pod
// template, runtime, grants and limits. Changing any of them creates a new
// revision.
// +kubebuilder:validation:XValidation:rule="!has(self.gates) || size(self.gates) == 0 || (has(self.steps) && size(self.steps) > 0)",message="gates require steps"
type RolloutSpec struct {
	// Steps are the stages in which a new revision takes over the agent's work
	// before it becomes the stable revision. Without steps, a new revision
	// replaces the stable one at once.
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=16
	// +optional
	Steps []RolloutStep `json:"steps,omitempty"`

	// Gates are conditions on the runs of the candidate. A step only ends when all
	// gates pass, and the candidate is rejected as soon as one fails.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	// +optional
	Gates []RolloutGate `json:"gates,omitempty"`

	// Promotion determines whether a revision that completed all steps becomes
	// the stable revision by itself or waits for an operator to promote it.
	// +kubebuilder:default=Automatic
	// +optional
	Promotion RolloutPromotion `json:"promotion,omitempty"`

	// HistoryLimit is the number of earlier revisions that are kept.
	// +kubebuilder:default=10
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	// +optional
	HistoryLimit *int32 `json:"historyLimit,omitempty"`
}

// RolloutStep is a stage of a rollout.
type RolloutStep struct {
	// Weight is the percentage of the agent's work that the candidate performs.
	// For Service agents it is the share of the pods, rounded up to whole pods,
	// among which Services balance connections; for Task agents the share of new
	// AgentTasks.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	Weight int32 `json:"weight"`

	// MinDuration is the time that the step lasts at least.
	// +optional
	MinDuration *metav1.Duration `json:"minDuration,omitempty"`

	// MinRuns is the number of runs of the candidate that must end during the
	// step.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1000
	// +optional
	MinRuns *int32 `json:"minRuns,omitempty"`
}

// RolloutMeasure is a property of the runs of a revision.
// +kubebuilder:validation:Enum=ErrorRate;ToolErrorRate;DenialRate;CostPerRun;TokensPerRun;StepsPerRun;DurationPerRun;Score
type RolloutMeasure string

const (
	// MeasureErrorRate is the percentage of model, tool and agent calls that
	// failed.
	MeasureErrorRate RolloutMeasure = "ErrorRate"
	// MeasureToolErrorRate is the percentage of tool calls whose result reports an
	// error.
	MeasureToolErrorRate RolloutMeasure = "ToolErrorRate"
	// MeasureDenialRate is the percentage of requests that were denied.
	MeasureDenialRate RolloutMeasure = "DenialRate"
	// MeasureCostPerRun is the mean model cost of a run in US dollars.
	MeasureCostPerRun RolloutMeasure = "CostPerRun"
	// MeasureTokensPerRun is the mean number of input and output tokens of a run.
	MeasureTokensPerRun RolloutMeasure = "TokensPerRun"
	// MeasureStepsPerRun is the mean number of governed requests of a run.
	MeasureStepsPerRun RolloutMeasure = "StepsPerRun"
	// MeasureDurationPerRun is the mean duration of a run in seconds.
	MeasureDurationPerRun RolloutMeasure = "DurationPerRun"
	// MeasureScore is the mean of an evaluation score. Unlike the other measures,
	// higher values are better.
	MeasureScore RolloutMeasure = "Score"
)

// RolloutGate is a condition on the runs of a candidate that ended since its
// rollout started.
// +kubebuilder:validation:XValidation:rule="has(self.threshold) || has(self.maxRegression)",message="a gate needs a threshold or maxRegression"
// +kubebuilder:validation:XValidation:rule="(self.measure == 'Score') == has(self.score)",message="score is required for, and only valid with, the measure Score"
// +kubebuilder:validation:XValidation:rule="self.measure != 'Score' || !has(self.threshold) || double(self.threshold) <= 1.0",message="the threshold of a score must not exceed 1"
type RolloutGate struct {
	// Name identifies the gate within the rollout.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// Measure is the property of the runs that the gate checks.
	Measure RolloutMeasure `json:"measure"`

	// Score is the name of the evaluation score that the measure Score averages.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$`
	// +kubebuilder:validation:MaxLength=63
	// +optional
	Score string `json:"score,omitempty"`

	// Threshold is the worst value that passes: the highest one, or the lowest one
	// for scores. It is a decimal number in the unit of the measure.
	// +kubebuilder:validation:Pattern=`^[0-9]{1,12}(\.[0-9]{1,6})?$`
	// +optional
	Threshold string `json:"threshold,omitempty"`

	// MaxRegression is how much worse than the stable revision the candidate may
	// be: in percentage points for rates, and in percent of the stable revision's
	// value for other measures. The stable revision is measured by the runs that
	// ended since one day before the rollout started.
	// +kubebuilder:validation:Pattern=`^[0-9]{1,6}(\.[0-9]{1,6})?$`
	// +optional
	MaxRegression string `json:"maxRegression,omitempty"`

	// MinRuns is the number of runs that the gate needs to decide, of the candidate
	// and, for maxRegression, of the stable revision. For scores, only runs with
	// the score count. It defaults to the minRuns of the first step, or 1.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1000
	// +optional
	MinRuns *int32 `json:"minRuns,omitempty"`
}

// RolloutPhase is the state of an agent's rollout.
type RolloutPhase string

const (
	// RolloutProgressing means that a candidate goes through the steps.
	RolloutProgressing RolloutPhase = "Progressing"
	// RolloutAwaitingPromotion means that the candidate completed the steps and
	// waits for an operator.
	RolloutAwaitingPromotion RolloutPhase = "AwaitingPromotion"
	// RolloutReplacing means that the revision was promoted and pods of the one
	// before still run.
	RolloutReplacing RolloutPhase = "Replacing"
	// RolloutComplete means that the agent runs the revision of its spec.
	RolloutComplete RolloutPhase = "Complete"
	// RolloutRejected means that the revision of the agent's spec was rejected
	// and the agent runs the stable one.
	RolloutRejected RolloutPhase = "Rejected"
)

// RolloutStatus is the state of an agent's rollout.
type RolloutStatus struct {
	// Phase is the state of the rollout.
	Phase RolloutPhase `json:"phase"`

	// Revision is the name of the AgentRevision with the settings of the agent's
	// spec, which the phase refers to. It is the candidate while a rollout is in
	// progress, and the stable revision once it is complete.
	// +optional
	Revision string `json:"revision,omitempty"`

	// Step is the number of the current step, starting at 1.
	// +optional
	Step int32 `json:"step,omitempty"`

	// Weight is the percentage of the agent's work that the candidate should
	// perform at present.
	// +optional
	Weight int32 `json:"weight,omitempty"`

	// StartedAt is when the rollout of the candidate started.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`

	// StepStartedAt is when the current step started.
	// +optional
	StepStartedAt *metav1.Time `json:"stepStartedAt,omitempty"`

	// ReplacedRevision is the revision that was stable before, while pods of it
	// still run. They keep its grants and limits until they end.
	// +optional
	ReplacedRevision string `json:"replacedRevision,omitempty"`

	// Message describes what the rollout waits for, or why the revision was
	// rejected.
	// +optional
	Message string `json:"message,omitempty"`
}

// AgentRevisionSpec is the snapshot of an agent's settings that a revision
// consists of.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="revisions are immutable"
type AgentRevisionSpec struct {
	// Agent is the name of the Agent in the same namespace.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Agent string `json:"agent"`

	// Revision is the number of the revision, starting at 1.
	// +kubebuilder:validation:Minimum=1
	Revision int64 `json:"revision"`

	// Template is the agent's pod template.
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	// +kubebuilder:validation:Type=object
	// +optional
	Template *corev1.PodTemplateSpec `json:"template,omitempty"`

	// Runtime is the workload isolation of the agent.
	// +optional
	Runtime *RuntimeSpec `json:"runtime,omitempty"`

	// Models are the model providers and models granted to the agent.
	// +kubebuilder:validation:MaxItems=32
	// +optional
	Models []ModelAccess `json:"models,omitempty"`

	// Tools are the tool servers and tools granted to the agent.
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Tools []ToolAccess `json:"tools,omitempty"`

	// Agents are the agents that the agent may call.
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Agents []AgentAccess `json:"agents,omitempty"`

	// Egress lists the hosts the agent may connect to directly.
	// +optional
	Egress *EgressSpec `json:"egress,omitempty"`

	// Limits are the limits of a run.
	// +optional
	Limits *RunLimits `json:"limits,omitempty"`

	// Concurrency bounds the runs that a pod works on at a time.
	// +optional
	Concurrency *ConcurrencySpec `json:"concurrency,omitempty"`
}

// RevisionPhase is the role of a revision.
// +kubebuilder:validation:Enum=Candidate;Stable;Superseded;Rejected
type RevisionPhase string

const (
	// RevisionCandidate is a revision that a rollout evaluates.
	RevisionCandidate RevisionPhase = "Candidate"
	// RevisionStable is the revision that the agent runs.
	RevisionStable RevisionPhase = "Stable"
	// RevisionSuperseded is a revision that a later one replaced.
	RevisionSuperseded RevisionPhase = "Superseded"
	// RevisionRejected is a revision that failed its rollout or was rejected by
	// an operator.
	RevisionRejected RevisionPhase = "Rejected"
)

// AgentRevisionStatus is the observed state of a revision.
type AgentRevisionStatus struct {
	// Phase is the role of the revision.
	// +optional
	Phase RevisionPhase `json:"phase,omitempty"`

	// PromotedAt is when the revision first became the stable one.
	// +optional
	PromotedAt *metav1.Time `json:"promotedAt,omitempty"`

	// RejectedAt is when the revision was rejected.
	// +optional
	RejectedAt *metav1.Time `json:"rejectedAt,omitempty"`

	// Message explains why the revision was rejected.
	// +optional
	Message string `json:"message,omitempty"`

	// Analysis compares the runs of a candidate with those of the stable revision.
	// +optional
	Analysis *RevisionAnalysis `json:"analysis,omitempty"`
}

// GateResult is the outcome of a gate.
// +kubebuilder:validation:Enum=Pending;Passed;Failed
type GateResult string

const (
	// GatePending means that there are too few runs to decide.
	GatePending GateResult = "Pending"
	// GatePassed means that the candidate meets the condition.
	GatePassed GateResult = "Passed"
	// GateFailed means that the candidate does not meet the condition.
	GateFailed GateResult = "Failed"
)

// RevisionAnalysis is the analysis of a candidate's runs.
type RevisionAnalysis struct {
	// ObservedAt is when the runs were analyzed.
	ObservedAt metav1.Time `json:"observedAt"`

	// Step is the step of the rollout during which they were analyzed.
	Step int32 `json:"step"`

	// Runs is the number of runs of the candidate that ended since the rollout
	// started, and StepRuns of those that ended since the step started.
	Runs     int64 `json:"runs"`
	StepRuns int64 `json:"stepRuns"`

	// StableRuns is the number of runs of the stable revision that ended since one
	// day before the rollout. It is only counted if the rollout has gates.
	StableRuns int64 `json:"stableRuns"`

	// Gates are the outcomes of the rollout's gates.
	// +listType=map
	// +listMapKey=name
	// +optional
	Gates []GateStatus `json:"gates,omitempty"`
}

// GateStatus is the outcome of a gate for a candidate.
type GateStatus struct {
	// Name is the name of the gate.
	Name string `json:"name"`

	// Result is the outcome.
	Result GateResult `json:"result"`

	// Value is the measured value of the candidate.
	// +optional
	Value string `json:"value,omitempty"`

	// StableValue is the measured value of the stable revision, if it has runs to
	// measure.
	// +optional
	StableValue string `json:"stableValue,omitempty"`

	// Limit is the worst value that passes. Until the stable revision has enough
	// runs to compare with, it is the threshold of the gate.
	// +optional
	Limit string `json:"limit,omitempty"`

	// Message describes the outcome.
	// +optional
	Message string `json:"message,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:categories=kap
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=`.spec.agent`
// +kubebuilder:printcolumn:name="Revision",type=integer,JSONPath=`.spec.revision`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// AgentRevision is an immutable snapshot of the settings that determine what an
// agent does. The platform creates one whenever these settings of an Agent with a
// rollout change, and records which revision executed each run.
type AgentRevision struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AgentRevisionSpec   `json:"spec"`
	Status AgentRevisionStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AgentRevisionList contains a list of AgentRevision.
type AgentRevisionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AgentRevision `json:"items"`
}

func init() {
	registerTypes(&AgentRevision{}, &AgentRevisionList{})
}
