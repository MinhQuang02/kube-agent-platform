// Package policy decides whether an agent request is allowed.
//
// A decision combines two layers. Capabilities, declared in the Agent spec,
// grant access to models, tools, agents and egress hosts; anything not granted is
// denied. Guardrails, declared in AgentPolicy objects, further restrict granted
// requests with rules that may include CEL conditions.
package policy

import (
	"time"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
)

// Agent describes the agent issuing a request.
type Agent struct {
	Name      string
	Namespace string
	Mode      kapv1alpha1.AgentMode
	Labels    map[string]string
}

// Run describes the state of the run a request belongs to, before the request
// is executed.
type Run struct {
	ID        string
	Steps     int64
	ToolCalls int64
	Tokens    int64
	Cost      money.Micros
	Elapsed   time.Duration

	// Depth is the number of agent calls that led to the run: 0 unless another
	// agent's call started it.
	Depth int
	// Caller is the agent whose call started the run, if any.
	Caller AgentRef
	// User is the user that the run acts for, or empty if the run has none.
	User User
}

// User is an authenticated user of an agent.
type User struct {
	// Issuer and ID identify the user: the iss and sub claims of the user's
	// token.
	Issuer string
	ID     string
	// Name and Groups are set if the identity provider's configuration names
	// claims for them.
	Name   string
	Groups []string
}

// AgentRef identifies an agent.
type AgentRef struct {
	Namespace string
	Name      string
}

// String returns "<namespace>/<name>".
func (r AgentRef) String() string { return r.Namespace + "/" + r.Name }

// Request describes a single operation issued by an agent. Only the fields
// relevant to the operation are set.
type Request struct {
	Operation kapv1alpha1.Operation

	// Provider and Model identify the target of a ModelCall.
	Provider string
	Model    string

	// Server, Tool and Arguments identify the target of a ToolCall.
	Server    string
	Tool      string
	Arguments map[string]any

	// Peer identifies the agent called by an AgentCall. Method is the A2A
	// method, Message the sent message as decoded JSON, and Text the text of
	// its parts.
	Peer    AgentRef
	Method  string
	Message map[string]any
	Text    string

	// Host and Port identify the target of an Egress connection.
	Host string
	Port int
}

// Input is everything a decision is based on.
type Input struct {
	Agent   Agent
	Run     Run
	Request Request
}

// Source identifies the layer that produced a denial.
type Source string

const (
	// SourceCapability means the request was not granted by the Agent spec.
	SourceCapability Source = "Capability"

	// SourcePolicy means a guardrail rule denied the request.
	SourcePolicy Source = "Policy"

	// SourceLimit means a limit of the run rejected the request.
	SourceLimit Source = "Limit"

	// SourceAgentState means the agent is suspended or quarantined.
	SourceAgentState Source = "AgentState"

	// SourceBudget means an AgentBudget is exhausted or could not be checked.
	SourceBudget Source = "Budget"

	// SourceApproval means the request requires the approval of a reviewer,
	// or was not approved.
	SourceApproval Source = "Approval"

	// SourceUser means the request must be made on behalf of a user, and has
	// none or one for whom the agent may not act.
	SourceUser Source = "User"
)

// RuleRef identifies a guardrail rule.
type RuleRef struct {
	// Policy is the "<namespace>/<name>" of the AgentPolicy.
	Policy string `json:"policy"`
	// Rule is the name of the rule.
	Rule string `json:"rule"`
}

// RuleMatch records a guardrail rule that matched a request.
type RuleMatch struct {
	// Policy is the "<namespace>/<name>" of the AgentPolicy.
	Policy string
	// Rule is the name of the matching rule.
	Rule string
	// Action is the action of the rule.
	Action kapv1alpha1.RuleAction
	// DryRun is true when the policy is in DryRun mode, so the action was not applied.
	DryRun bool
	// Error is set when the rule's condition failed to evaluate. Such rules are
	// treated as matching so that evaluation failures never silently allow a
	// request that a Deny rule was meant to block.
	Error string
}

// Decision is the outcome of authorizing a request.
type Decision struct {
	// Allowed reports whether the request may proceed.
	Allowed bool
	// Source is the layer that denied the request. Empty when allowed.
	Source Source
	// Reason is a human-readable explanation suitable for returning to the agent.
	Reason string
	// Policy and Rule identify the guardrail that denied the request, if any.
	Policy string
	Rule   string
	// Matches lists every guardrail rule that matched, including Audit rules and
	// rules of DryRun policies.
	Matches []RuleMatch
	// Approval lists the enforced RequireApproval rules that matched a tool
	// call that no rule denied. The call is not allowed until a reviewer
	// approves it; Source is SourceApproval.
	Approval []RuleRef
}
