// Package simulation evaluates a policy against recorded requests, to tell which of
// them would have had another outcome.
package simulation

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/a2a"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
	"github.com/MinhQuang02/kube-agent-platform/internal/redact"
)

// maxExamples is the number of requests that are reported of each outcome.
const maxExamples = 10

// Simulator evaluates a policy against the recorded requests of agents.
type Simulator struct {
	policy *policy.CompiledPolicy
	agents map[string]*agentState
	runs   runTotals

	counts   recordsv1beta1.SimulationCounts
	rules    []recordsv1beta1.SimulatedRule
	examples map[recordsv1beta1.SimulatedOutcome][]recordsv1beta1.SimulatedRequest
}

type agentState struct {
	labels map[string]string
	counts recordsv1beta1.SimulationCounts
}

// New returns a simulator of a policy that was compiled for previews. The key of the
// policy is that of the policy it replaces. Agents maps the names of the agents whose
// requests are evaluated to their labels.
func New(p *policy.CompiledPolicy, agents map[string]map[string]string) *Simulator {
	s := &Simulator{
		policy:   p,
		agents:   make(map[string]*agentState, len(agents)),
		runs:     newRunTotals(),
		rules:    make([]recordsv1beta1.SimulatedRule, len(p.Rules)),
		examples: map[recordsv1beta1.SimulatedOutcome][]recordsv1beta1.SimulatedRequest{},
	}
	for name, labels := range agents {
		s.agents[name] = &agentState{labels: labels}
	}
	for i := range p.Rules {
		s.rules[i].Name, s.rules[i].Action = p.Rules[i].Name, p.Rules[i].Action
	}
	return s
}

// StartedEarlier names the runs that made requests before the first one that is added,
// so that conditions on their totals cannot be evaluated.
func (s *Simulator) StartedEarlier(runs []event.RunRef) {
	for _, r := range runs {
		s.runs.earlier[r] = true
	}
}

// Add evaluates the policy for a recorded request. Requests must be added in the order
// in which they were made.
func (s *Simulator) Add(step *event.Step) error {
	agent, ok := s.agents[step.Agent]
	if !ok {
		return nil
	}
	in, unknown, ok := input(step, agent.labels)
	if !ok {
		return nil
	}
	state, known := s.runs.before(step)
	in.Run = state
	if !known {
		unknown = append(unknown, policy.Unknown{Field: policy.FieldRunTotals})
	}
	s.runs.add(step)
	if src := step.Decision.Source; src == policy.SourceCapability || src == policy.SourceAgentState {
		return nil
	}

	outcomes, err := s.policy.Preview(in, unknown...)
	if err != nil {
		return err
	}
	s.count(outcomes)
	s.counts.Evaluated++
	agent.counts.Evaluated++
	outcome, rule := s.compare(step, outcomes)
	if outcome == "" {
		return nil
	}
	increment(&s.counts, outcome)
	increment(&agent.counts, outcome)
	if len(s.examples[outcome]) == maxExamples {
		s.examples[outcome] = slices.Delete(s.examples[outcome], 0, 1)
	}
	s.examples[outcome] = append(s.examples[outcome], recordsv1beta1.SimulatedRequest{
		Outcome: outcome, Rule: rule, Step: step.ID, Time: step.Time, Agent: step.Agent, RunID: step.RunID,
		Kind: step.Kind, Target: step.Target(),
	})
	return nil
}

// Result returns the outcomes of the requests that were added.
func (s *Simulator) Result() *recordsv1beta1.PolicySimulationStatus {
	out := &recordsv1beta1.PolicySimulationStatus{
		SimulationCounts: s.counts,
		Rules:            slices.Clone(s.rules),
		Agents:           make([]recordsv1beta1.SimulatedAgent, 0, len(s.agents)),
		Examples:         []recordsv1beta1.SimulatedRequest{},
	}
	for _, name := range slices.Sorted(maps.Keys(s.agents)) {
		out.Agents = append(out.Agents, recordsv1beta1.SimulatedAgent{Name: name, SimulationCounts: s.agents[name].counts})
	}
	for _, examples := range s.examples {
		out.Examples = append(out.Examples, examples...)
	}
	slices.SortFunc(out.Examples, func(a, b recordsv1beta1.SimulatedRequest) int {
		if c := b.Time.Compare(a.Time); c != 0 {
			return c
		}
		return strings.Compare(a.Step, b.Step)
	})
	return out
}

func (s *Simulator) count(outcomes []policy.RuleOutcome) {
	for i, o := range outcomes {
		switch o {
		case policy.RuleFailed:
			s.rules[i].Failed++
			s.rules[i].Matched++
		case policy.RuleMatched:
			s.rules[i].Matched++
		case policy.RuleUndetermined:
			s.rules[i].Undetermined++
		case policy.RuleNotMatched:
		}
	}
}

func increment(c *recordsv1beta1.SimulationCounts, o recordsv1beta1.SimulatedOutcome) {
	switch o {
	case recordsv1beta1.SimulatedDenied:
		c.Denied++
	case recordsv1beta1.SimulatedHeld:
		c.Held++
	case recordsv1beta1.SimulatedAllowed:
		c.Allowed++
	case recordsv1beta1.SimulatedUndetermined:
		c.Undetermined++
	}
}

// verdict is what policies decide about a request, by increasing strictness.
type verdict int

const (
	allow verdict = iota
	hold
	deny
)

func verdictOf(action kapv1beta1.RuleAction, kind event.Kind) verdict {
	switch {
	case action == kapv1beta1.RuleActionDeny:
		return deny
	case action == kapv1beta1.RuleActionRequireApproval && kind == event.KindToolCall:
		return hold
	case action == kapv1beta1.RuleActionRequireApproval:
		// Only tool calls can be held, see policy.Authorize.
		return deny
	default:
		return allow
	}
}

// compare returns how the policy changes the outcome of a request and the rule that
// decides it, or "" if it does not.
func (s *Simulator) compare(step *event.Step, outcomes []policy.RuleOutcome) (recordsv1beta1.SimulatedOutcome, string) {
	if src := step.Decision.Source; !step.Decision.Allowed && src != policy.SourcePolicy && src != policy.SourceApproval {
		// A limit, a budget or a missing user denied the request, and still would.
		return "", ""
	}
	// What the other policies decided, and what they decided with the replaced policy.
	others := allow
	for _, m := range step.Decision.Matches {
		if !m.DryRun && m.Policy != s.policy.Key {
			others = max(others, verdictOf(m.Action, step.Kind))
		}
	}
	before := others
	for _, m := range step.Decision.Matches {
		if !m.DryRun && m.Policy == s.policy.Key {
			before = max(before, verdictOf(m.Action, step.Kind))
		}
	}

	// The strictest verdict if no undetermined rule matches, and if all do.
	least, most := others, others
	var decides, mayDecide string
	for i, o := range outcomes {
		if o == policy.RuleNotMatched {
			continue
		}
		rule := &s.policy.Rules[i]
		v := verdictOf(rule.Action, step.Kind)
		if o != policy.RuleUndetermined && v > least {
			least, decides = v, rule.Name
		}
		if v > most {
			most = v
		}
	}
	if most > least {
		for i, o := range outcomes {
			if o == policy.RuleUndetermined && verdictOf(s.policy.Rules[i].Action, step.Kind) == most {
				mayDecide = s.policy.Rules[i].Name
				break
			}
		}
		return recordsv1beta1.SimulatedUndetermined, mayDecide
	}
	if least == before {
		return "", ""
	}
	switch least {
	case deny:
		return recordsv1beta1.SimulatedDenied, decides
	case hold:
		return recordsv1beta1.SimulatedHeld, decides
	default:
		return recordsv1beta1.SimulatedAllowed, ""
	}
}

// input returns what the policy was given to decide about a recorded request, without
// the totals of the run, and the fields that the record lacks.
func input(step *event.Step, labels map[string]string) (policy.Input, []policy.Unknown, bool) {
	in := policy.Input{Agent: policy.Agent{Name: step.Agent, Namespace: step.Namespace, Mode: step.Mode, Labels: labels}}
	var unknown []policy.Unknown
	switch step.Kind {
	case event.KindModelCall:
		in.Request = policy.Request{Operation: kapv1beta1.OperationModelCall, Provider: step.Provider, Model: step.Model}
	case event.KindToolCall:
		in.Request = policy.Request{Operation: kapv1beta1.OperationToolCall, Server: step.Server, Tool: step.Tool}
		if args, ok := object(step.Request); ok {
			in.Request.Arguments = args
			unknown = append(unknown, redacted(policy.FieldArguments, args)...)
		} else {
			unknown = append(unknown, policy.Unknown{Field: policy.FieldArguments})
		}
	case event.KindAgentCall:
		namespace, name, _ := strings.Cut(step.Peer, "/")
		in.Request = policy.Request{Operation: kapv1beta1.OperationAgentCall, Method: step.Method,
			Peer: policy.AgentRef{Namespace: namespace, Name: name}}
		if message, ok := object(step.Request); ok {
			in.Request.Message, in.Request.Text = message, a2a.MessageText(message)
			unknown = append(unknown, redacted(policy.FieldMessage, message)...)
			if strings.Contains(in.Request.Text, redact.Marker) {
				unknown = append(unknown, policy.Unknown{Field: policy.FieldText})
			}
		} else {
			unknown = append(unknown, policy.Unknown{Field: policy.FieldMessage}, policy.Unknown{Field: policy.FieldText})
		}
	case event.KindEgress:
		in.Request = policy.Request{Operation: kapv1beta1.OperationEgress, Host: step.Host, Port: step.Port}
	default:
		return in, nil, false
	}
	if step.User != nil {
		unknown = append(unknown, policy.Unknown{Field: policy.FieldUserGroups})
	}
	return in, unknown, true
}

// maxRedacted is the number of redacted values of a payload that are told apart.
const maxRedacted = 32

// redacted returns the values of a payload that were not recorded as they were.
func redacted(field policy.Field, payload map[string]any) []policy.Unknown {
	var out []policy.Unknown
	var visit func(v any, path []any)
	visit = func(v any, path []any) {
		switch v := v.(type) {
		case string:
			if strings.Contains(v, redact.Marker) {
				out = append(out, policy.Unknown{Field: field, Path: slices.Clone(path)})
			}
		case map[string]any:
			for name, value := range v {
				visit(value, append(path, name))
			}
		case []any:
			for i, value := range v {
				visit(value, append(path, i))
			}
		}
	}
	visit(payload, nil)
	if len(out) > maxRedacted {
		return []policy.Unknown{{Field: field}}
	}
	return out
}

// object decodes a captured payload. Nothing is captured of a payload that is not an
// object, and without payload capture.
func object(raw json.RawMessage) (map[string]any, bool) {
	var out map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &out) != nil || out == nil {
		return nil, false
	}
	return out, true
}

// runTotals reconstructs the totals of runs at the time of each request. The records do
// not tell which of several runs of a service a request was made during, other than the
// run it belongs to, so the totals are those of that run.
type runTotals struct {
	runs    map[runKey]*run
	earlier map[event.RunRef]bool
}

// runKey identifies what limits apply to: a run of a service, or the pod of a task,
// whose runs are all part of the task's.
type runKey struct{ agent, run, pod string }

type run struct {
	started time.Time
	earlier bool
	totals  policy.Run
	// pending are changes of the totals by requests that had not finished when the
	// last request was made.
	pending []change
}

type change struct {
	at     time.Time
	totals policy.Run
}

func newRunTotals() runTotals {
	return runTotals{runs: map[runKey]*run{}, earlier: map[event.RunRef]bool{}}
}

func keyOf(step *event.Step) runKey {
	if step.Mode != kapv1beta1.AgentModeService && step.Mode != "" && step.Pod != "" {
		return runKey{agent: step.Agent, pod: step.Pod}
	}
	return runKey{agent: step.Agent, run: step.RunID}
}

// before returns the state of the run of a request before it was made, and whether the
// totals are known.
func (t *runTotals) before(step *event.Step) (policy.Run, bool) {
	if step.RunID == "" {
		// The request could not be attributed to a run, and was evaluated without one.
		return policy.Run{}, true
	}
	key := keyOf(step)
	r, ok := t.runs[key]
	if !ok {
		r = &run{started: step.Time}
		t.runs[key] = r
	}
	r.earlier = r.earlier || t.earlier[event.RunRef{Namespace: step.Namespace, Agent: step.Agent, Run: step.RunID}]
	r.pending = slices.DeleteFunc(r.pending, func(c change) bool {
		if c.at.After(step.Time) {
			return false
		}
		r.totals.Steps += c.totals.Steps
		r.totals.ToolCalls += c.totals.ToolCalls
		r.totals.Tokens += c.totals.Tokens
		r.totals.Cost += c.totals.Cost
		return true
	})

	state := r.totals
	state.ID, state.Elapsed = step.RunID, step.Time.Sub(r.started)
	if o := step.Origin; o != nil {
		state.Depth = o.Depth
		state.Caller = policy.AgentRef{Namespace: o.Parent.Namespace, Name: o.Parent.Agent}
	}
	if u := step.User; u != nil {
		state.User = policy.User{Issuer: u.Issuer, ID: u.Subject, Name: u.Name}
	}
	return state, !r.earlier
}

// add counts a request toward the totals of its run, like the sidecar: a call when it is
// admitted, and the usage of a model call when it has finished.
func (t *runTotals) add(step *event.Step) {
	if step.RunID == "" || !step.Decision.Allowed || step.Kind == event.KindEgress {
		return
	}
	r := t.runs[keyOf(step)]
	admitted := change{at: step.Time, totals: policy.Run{Steps: 1}}
	if step.Kind == event.KindToolCall {
		admitted.totals.ToolCalls = 1
	}
	if step.Approval != nil {
		admitted.at = step.Time.Add(time.Duration(step.Approval.WaitMS) * time.Millisecond)
	}
	r.pending = append(r.pending, admitted)
	if u := step.Usage; u != nil {
		r.pending = append(r.pending, change{
			at: step.Time.Add(time.Duration(step.DurationMS) * time.Millisecond),
			totals: policy.Run{
				Tokens: u.InputTokens + u.CachedInputTokens + u.CacheWriteTokens + u.OutputTokens,
				Cost:   money.Micros(u.CostMicros),
			},
		})
	}
}
