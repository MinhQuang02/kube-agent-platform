package v1beta1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// PolicySimulation evaluates an AgentPolicy against the requests that agents made in
// the past, and reports those whose outcome the policy would have changed. It is
// answered when it is created and not stored.
type PolicySimulation struct {
	metav1.TypeMeta `json:",inline"`
	// ObjectMeta holds the namespace. The name has no meaning.
	metav1.ObjectMeta `json:"metadata"`

	Spec PolicySimulationSpec `json:"spec"`
	// Status is set by the server.
	Status *PolicySimulationStatus `json:"status,omitempty"`
}

// PolicySimulationSpec selects the policy and the requests.
type PolicySimulationSpec struct {
	// PolicyName is the name of the AgentPolicy that the simulated one replaces.
	// Its recorded decisions are disregarded. Without a name, or if no policy has
	// it, the simulated policy is evaluated in addition to all others.
	PolicyName string `json:"policyName,omitempty"`
	// Policy is the simulated policy. It is evaluated as if it were enforced,
	// whatever its mode.
	Policy kapv1beta1.AgentPolicySpec `json:"policy"`
	// Agent restricts the simulation to one of the agents that the policy selects.
	Agent string `json:"agent,omitempty"`
	// Period is how far the simulation goes back. Defaults to 24h.
	Period *metav1.Duration `json:"period,omitempty"`
}

// PolicySimulationStatus is the result of a simulation.
type PolicySimulationStatus struct {
	// From and To delimit the requests that were evaluated.
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// Truncated is set if the period has more requests than a simulation
	// evaluates. From is then the time of the earliest that was evaluated.
	Truncated bool `json:"truncated,omitempty"`

	// SimulationCounts total the requests of all agents.
	SimulationCounts `json:",inline"`

	// Rules are the rules of the policy, in their order.
	Rules []SimulatedRule `json:"rules"`
	// Agents are the selected agents, ordered by name.
	Agents []SimulatedAgent `json:"agents"`
	// Examples are the latest requests of each outcome, most recent first.
	Examples []SimulatedRequest `json:"examples"`
}

// SimulationCounts counts requests by how the policy would have changed their outcome.
// The outcome of the remaining requests would have been the same.
type SimulationCounts struct {
	// Evaluated counts the requests that the policy was evaluated for. Requests that
	// the agent's grants do not cover are denied before, and not counted.
	Evaluated int64 `json:"evaluated"`
	// Denied counts the requests that policies would have denied, and did not.
	Denied int64 `json:"denied"`
	// Held counts the tool calls that would have been held for approval, and were not.
	Held int64 `json:"held"`
	// Allowed counts the requests that policies denied or held for approval, and would
	// not have.
	Allowed int64 `json:"allowed"`
	// Undetermined counts the requests whose outcome depends on a value that was not
	// recorded, such as the arguments of a tool call without payload capture.
	Undetermined int64 `json:"undetermined"`
}

// SimulatedRule counts the requests that a rule applies to, whether or not it would
// have changed their outcome.
type SimulatedRule struct {
	Name   string                `json:"name"`
	Action kapv1beta1.RuleAction `json:"action"`
	// Matched counts the requests that the rule matched, including those in Failed.
	Matched int64 `json:"matched"`
	// Failed counts the requests for which the rule's condition could not be
	// evaluated, which counts as a match.
	Failed int64 `json:"failed"`
	// Undetermined counts the requests for which the condition depends on a value
	// that was not recorded.
	Undetermined int64 `json:"undetermined"`
}

// SimulatedAgent totals the requests of an agent.
type SimulatedAgent struct {
	Name             string `json:"name"`
	SimulationCounts `json:",inline"`
}

// SimulatedOutcome is how a policy would have changed the outcome of a request.
type SimulatedOutcome string

// Outcomes of simulated requests, as counted by SimulationCounts.
const (
	SimulatedDenied       SimulatedOutcome = "Denied"
	SimulatedHeld         SimulatedOutcome = "Held"
	SimulatedAllowed      SimulatedOutcome = "Allowed"
	SimulatedUndetermined SimulatedOutcome = "Undetermined"
)

// SimulatedRequest identifies a request whose outcome would have been another, or is
// undetermined.
type SimulatedRequest struct {
	Outcome SimulatedOutcome `json:"outcome"`
	// Rule is the rule that decides the outcome. It is empty for the outcome Allowed.
	Rule string `json:"rule,omitempty"`

	// Step is the name of the recorded step.
	Step  string     `json:"step"`
	Time  time.Time  `json:"time"`
	Agent string     `json:"agent"`
	RunID string     `json:"runID,omitempty"`
	Kind  event.Kind `json:"kind"`
	// Target is the model, tool, agent or host of the request.
	Target string `json:"target"`
}
