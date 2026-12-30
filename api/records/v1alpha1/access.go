package v1alpha1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Kinds of accessed targets and of findings.
const (
	AccessKindModel  = "Model"
	AccessKindTool   = "Tool"
	AccessKindAgent  = "Agent"
	AccessKindHost   = "Host"
	AccessKindSecret = "Secret"
)

// Types of access findings.
const (
	// FindingUnusedGrant reports a model, tool, agent or host grant that the agent
	// did not use during the observation period.
	FindingUnusedGrant = "UnusedGrant"
	// FindingDeniedAccess reports requests that capabilities or policies
	// denied during the observation period.
	FindingDeniedAccess = "DeniedAccess"
	// FindingBroadGrant reports a grant of all models of a provider, all
	// tools of a server, or all secrets of a namespace or the cluster.
	FindingBroadGrant = "BroadGrant"
)

// AgentAccess is the access graph of an agent: what it may reach, according to
// its declaration and the cluster's RBAC rules, and what it was observed to
// use. Its name, namespace, labels and creation time are the agent's.
type AgentAccess struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	// ObservedSince is the start of the observation period over which use
	// and denials are reported. It is absent when run recording is not
	// configured.
	ObservedSince *time.Time `json:"observedSince,omitempty"`

	// Models, Tools, Agents and Hosts are the agent's grants with their use.
	Models []Grant `json:"models,omitempty"`
	Tools  []Grant `json:"tools,omitempty"`
	Agents []Grant `json:"agents,omitempty"`
	Hosts  []Grant `json:"hosts,omitempty"`
	// Credentials are the secrets the platform uses on the agent's behalf to
	// call its model providers and tool servers. The agent cannot read them.
	Credentials []Credential `json:"credentials,omitempty"`

	// ServiceAccounts are the service accounts of the agent's pods.
	ServiceAccounts []string `json:"serviceAccounts,omitempty"`
	// Secrets are the secrets the agent's pods can read: mounted into their
	// containers, or readable through the Kubernetes API with the RBAC
	// permissions of their service accounts.
	Secrets []SecretAccess `json:"secrets,omitempty"`
	// Permissions are the RBAC rules that apply to the service accounts of
	// the agent's pods, excluding the cluster's default bindings.
	Permissions []Permission `json:"permissions,omitempty"`

	// Observed lists every model, tool, agent and host the agent requested during
	// the observation period, with the grant that covers it.
	Observed []ObservedAccess `json:"observed,omitempty"`
	// Findings report unused and overly broad grants and denied requests.
	Findings []Finding `json:"findings,omitempty"`
}

// Grant is a model, tool, agent or host grant of an agent and its use during the
// observation period.
type Grant struct {
	// Grant is provider/model for models, server/tool for tools,
	// namespace/name for agents, and a host name for hosts. Models and tools
	// are glob patterns; hosts are exact or "*." wildcards.
	Grant string `json:"grant"`
	// Endpoint is the URL of the model provider, tool server or agent. It is
	// absent for an agent that does not admit calls of this agent.
	Endpoint string `json:"endpoint,omitempty"`
	// Allowed counts the allowed requests the grant covered.
	Allowed     int64      `json:"allowed"`
	LastAllowed *time.Time `json:"lastAllowed,omitempty"`
}

// Credential is a secret key that the platform uses on an agent's behalf.
type Credential struct {
	Secret string `json:"secret"`
	Key    string `json:"key"`
	// Via is the ModelProvider or ToolServer that uses it, as Kind/name.
	Via string `json:"via"`
}

// SecretAccess is a way for an agent's pods to read secrets.
type SecretAccess struct {
	// Namespace of the secrets; * for all namespaces.
	Namespace string `json:"namespace"`
	// Name of the secret; * for all secrets of the namespace.
	Name string `json:"name"`
	// Verbs are the Kubernetes API verbs that read the secret, or "mount"
	// for secrets mounted into the pods.
	Verbs []string `json:"verbs"`
	// Via describes the volume, environment variable or role binding that
	// grants the access.
	Via string `json:"via"`
}

// Permission is an RBAC rule that applies to an agent's service accounts.
type Permission struct {
	// Namespace where the rule applies; empty for cluster-wide rules.
	Namespace       string   `json:"namespace,omitempty"`
	APIGroups       []string `json:"apiGroups,omitempty"`
	Resources       []string `json:"resources,omitempty"`
	ResourceNames   []string `json:"resourceNames,omitempty"`
	NonResourceURLs []string `json:"nonResourceURLs,omitempty"`
	Verbs           []string `json:"verbs"`
	// Via is the binding and role that grant the rule, as
	// Kind/[namespace/]name → Kind/name.
	Via string `json:"via"`
}

// ObservedAccess is the use of a model, tool, host or other agent by an agent
// during the observation period.
type ObservedAccess struct {
	// Kind is Model, Tool, Agent or Host.
	Kind string `json:"kind"`
	// Target is provider/model, server/tool, namespace/name or the host name.
	Target string `json:"target"`
	// Grant is the agent's grant that covers the target; empty if none does.
	Grant string `json:"grant,omitempty"`
	// Allowed counts the allowed requests, Denied the requests denied by
	// capabilities or policies.
	Allowed     int64      `json:"allowed"`
	Denied      int64      `json:"denied"`
	LastAllowed *time.Time `json:"lastAllowed,omitempty"`
	LastDenied  *time.Time `json:"lastDenied,omitempty"`
}

// Finding is an observation about an agent's access that may warrant a change
// of its grants.
type Finding struct {
	// Type is UnusedGrant, DeniedAccess or BroadGrant.
	Type string `json:"type"`
	// Kind is Model, Tool, Agent, Host or Secret.
	Kind string `json:"kind"`
	// Target is the grant or the requested target.
	Target  string `json:"target"`
	Message string `json:"message"`
}

// AgentAccessList is a list of access graphs, ordered by namespace and name.
type AgentAccessList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`
	Items           []AgentAccess `json:"items"`
}
