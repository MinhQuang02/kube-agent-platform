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
type RolloutSpec struct {
	// Steps are the stages in which a new revision takes over the agent's work
	// before it becomes the stable revision. Without steps, a new revision
	// replaces the stable one at once.
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=16
	// +optional
	Steps []RolloutStep `json:"steps,omitempty"`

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
