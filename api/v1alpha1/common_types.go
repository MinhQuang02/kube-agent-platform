package v1alpha1

// Money is a non-negative decimal amount in US dollars with at most six
// fractional digits, for example "2.50" or "0.000150".
// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]{1,6})?$`
// +kubebuilder:validation:MaxLength=24
type Money string

// SecretKeyReference selects a key of a Secret in the same namespace.
type SecretKeyReference struct {
	// Name of the Secret.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Key within the Secret's data.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Key string `json:"key"`
}

// Common labels and annotations applied by the platform.
const (
	// LabelAgent identifies the Agent that governs a pod or owned object.
	LabelAgent = "kap.dev/agent"

	// LabelAgentTask identifies the AgentTask that a pod or Job executes.
	LabelAgentTask = "kap.dev/agent-task"

	// LabelRevision identifies the revision of the Agent that a pod runs.
	LabelRevision = "kap.dev/revision"

	// LabelInjection enables sidecar injection for a namespace when set to "enabled".
	LabelInjection = "kap.dev/injection"

	// LabelManagedBy marks objects created by the platform.
	LabelManagedBy = "app.kubernetes.io/managed-by"

	// ManagedByValue is the value of LabelManagedBy for objects created by the platform.
	ManagedByValue = "kap"

	// AnnotationStopRunPrefix prefixes Agent annotations that stop a run of the
	// agent: the annotation stop.kap.dev/<run ID> stops the run, and its value
	// is the reason reported to the agent. Further requests of a stopped run
	// are denied.
	AnnotationStopRunPrefix = "stop.kap.dev/"
)

// Condition types shared across resources.
const (
	// ConditionReady indicates that the resource is fully reconciled and operational.
	ConditionReady = "Ready"
)
