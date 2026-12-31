package policy

import (
	"fmt"
	"slices"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/match"
)

// Authorize decides whether the request in the input is allowed.
//
// The request must first be granted by the capabilities. Then every rule of
// every policy is evaluated: the request is denied if any rule with the Deny
// action of an enforced policy matches, and otherwise requires approval if
// any rule with the RequireApproval action of an enforced policy matches. All
// matching rules are reported in the decision, so that Audit rules and DryRun
// policies can be recorded.
func Authorize(caps *Capabilities, policies []*CompiledPolicy, in Input) Decision {
	if ok, reason := caps.Check(in.Request); !ok {
		return Decision{Source: SourceCapability, Reason: reason}
	}

	d := Decision{Allowed: true}
	var approval []*CompiledRule
	var approvalPolicies []string
	var vars map[string]any
	for _, p := range policies {
		for i := range p.Rules {
			r := &p.Rules[i]
			if !matchesTarget(&r.Match, &in.Request) {
				continue
			}
			m := RuleMatch{Policy: p.Key, Rule: r.Name, Action: r.Action, DryRun: p.DryRun}
			if r.Condition != nil {
				if vars == nil {
					vars = activation(&in)
				}
				matched, err := evalCondition(r, vars)
				if err != nil {
					m.Error = err.Error()
				} else if !matched {
					continue
				}
			}
			d.Matches = append(d.Matches, m)
			if !d.Allowed || p.DryRun {
				continue
			}
			switch {
			case r.Action == kapv1alpha1.RuleActionDeny:
				d.deny(p.Key, r, denialReason(p.Key, r, m.Error))
			case r.Action == kapv1alpha1.RuleActionRequireApproval && in.Request.Operation != kapv1alpha1.OperationToolCall:
				// Only tool calls can be held; any other request that such a
				// rule matches is denied rather than allowed.
				d.deny(p.Key, r, fmt.Sprintf("policy %s rule %q requires approval, which applies to tool calls only", p.Key, r.Name))
			case r.Action == kapv1alpha1.RuleActionRequireApproval:
				approval = append(approval, r)
				approvalPolicies = append(approvalPolicies, p.Key)
			}
		}
	}
	if d.Allowed && len(approval) > 0 {
		d.deny(approvalPolicies[0], approval[0], approvalReason(approvalPolicies[0], approval[0]))
		d.Source = SourceApproval
		for i, r := range approval {
			d.Approval = append(d.Approval, RuleRef{Policy: approvalPolicies[i], Rule: r.Name})
		}
	}
	return d
}

func (d *Decision) deny(policyKey string, r *CompiledRule, reason string) {
	d.Allowed = false
	d.Source = SourcePolicy
	d.Policy = policyKey
	d.Rule = r.Name
	d.Reason = reason
}

func approvalReason(policyKey string, r *CompiledRule) string {
	if r.Message != "" {
		return r.Message
	}
	return fmt.Sprintf("policy %s rule %q requires approval", policyKey, r.Name)
}

func evalCondition(r *CompiledRule, vars map[string]any) (bool, error) {
	out, _, err := r.Condition.Eval(vars)
	if err != nil {
		return false, err
	}
	b, ok := out.Value().(bool)
	if !ok {
		return false, fmt.Errorf("condition returned %s, not bool", out.Type())
	}
	return b, nil
}

func denialReason(policyKey string, r *CompiledRule, evalErr string) string {
	if evalErr != "" {
		return fmt.Sprintf("denied by policy %s rule %q: condition could not be evaluated: %s", policyKey, r.Name, evalErr)
	}
	if r.Message != "" {
		return r.Message
	}
	return fmt.Sprintf("denied by policy %s rule %q", policyKey, r.Name)
}

func matchesTarget(m *kapv1alpha1.RuleMatch, req *Request) bool {
	if len(m.Operations) > 0 && !slices.Contains(m.Operations, req.Operation) {
		return false
	}
	var patterns []string
	matches := match.AnyGlob
	var target string
	switch req.Operation {
	case kapv1alpha1.OperationModelCall:
		patterns, target = m.Models, req.Provider+"/"+req.Model
	case kapv1alpha1.OperationToolCall:
		patterns, target = m.Tools, req.Server+"/"+req.Tool
	case kapv1alpha1.OperationAgentCall:
		patterns, target = m.Agents, req.Peer.String()
	case kapv1alpha1.OperationEgress:
		patterns, target, matches = m.Hosts, req.Host, match.AnyHost
	default:
		return false
	}
	if len(m.Models)+len(m.Tools)+len(m.Agents)+len(m.Hosts) > len(patterns) {
		// The rule names targets of other operations.
		return false
	}
	return len(patterns) == 0 || matches(patterns, target)
}

// activation builds the CEL variables for an input. Sub-objects of operations
// other than the current one are present with empty values, so that conditions
// such as request.tool.name == "x" evaluate to false instead of failing.
func activation(in *Input) map[string]any {
	agentLabels := in.Agent.Labels
	if agentLabels == nil {
		agentLabels = map[string]string{}
	}
	args := in.Request.Arguments
	if args == nil {
		args = map[string]any{}
	}
	message := in.Request.Message
	if message == nil {
		message = map[string]any{}
	}
	groups := in.Run.User.Groups
	if groups == nil {
		groups = []string{}
	}
	return map[string]any{
		"agent": map[string]any{
			"name":      in.Agent.Name,
			"namespace": in.Agent.Namespace,
			"mode":      string(in.Agent.Mode),
			"labels":    agentLabels,
		},
		"run": map[string]any{
			"id":             in.Run.ID,
			"steps":          in.Run.Steps,
			"toolCalls":      in.Run.ToolCalls,
			"tokens":         in.Run.Tokens,
			"cost":           in.Run.Cost.Dollars(),
			"elapsedSeconds": in.Run.Elapsed.Seconds(),
			"depth":          int64(in.Run.Depth),
			"caller": map[string]any{
				"namespace": in.Run.Caller.Namespace,
				"agent":     in.Run.Caller.Name,
			},
			"user": map[string]any{
				"id":     in.Run.User.ID,
				"name":   in.Run.User.Name,
				"issuer": in.Run.User.Issuer,
				"groups": groups,
			},
		},
		"request": map[string]any{
			"operation": string(in.Request.Operation),
			"model": map[string]any{
				"provider": in.Request.Provider,
				"name":     in.Request.Model,
			},
			"tool": map[string]any{
				"server":    in.Request.Server,
				"name":      in.Request.Tool,
				"arguments": args,
			},
			"agent": map[string]any{
				"namespace": in.Request.Peer.Namespace,
				"name":      in.Request.Peer.Name,
				"method":    in.Request.Method,
				"message":   message,
				"text":      in.Request.Text,
			},
			"egress": map[string]any{
				"host": in.Request.Host,
				"port": int64(in.Request.Port),
			},
		},
	}
}
