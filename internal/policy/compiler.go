package policy

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/ext"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
)

// costLimit bounds the runtime cost of a single CEL condition so that a rule
// cannot add unbounded latency to requests.
const costLimit = 1_000_000

// Compiler compiles AgentPolicy objects into an evaluable form. It is safe for
// concurrent use.
type Compiler struct {
	env     *cel.Env
	options cel.EvalOption
}

// NewCompiler returns a Compiler with the CEL environment used for rule
// conditions. Conditions can reference three variables:
//
//   - agent:   name, namespace, mode, labels
//   - run:     id, steps, toolCalls, tokens, cost (US dollars), elapsedSeconds,
//     depth, caller.{namespace,agent}, user.{id,name,issuer,groups}
//   - request: operation, model.{provider,name}, tool.{server,name,arguments},
//     agent.{namespace,name,method,message,text}, egress.{host,port}
func NewCompiler() (*Compiler, error) {
	dynMap := cel.MapType(cel.StringType, cel.DynType)
	env, err := cel.NewEnv(
		cel.Variable("agent", dynMap),
		cel.Variable("run", dynMap),
		cel.Variable("request", dynMap),
		ext.Strings(),
		ext.Sets(),
		ext.Lists(),
	)
	if err != nil {
		return nil, fmt.Errorf("creating CEL environment: %w", err)
	}
	return &Compiler{env: env, options: cel.OptOptimize}, nil
}

// ForPreview returns a compiler of policies whose Preview method is called.
func (c *Compiler) ForPreview() *Compiler {
	return &Compiler{env: c.env, options: c.options | cel.OptPartialEval}
}

// CompileCondition compiles a single CEL condition that must evaluate to a bool.
func (c *Compiler) CompileCondition(expr string) (cel.Program, error) {
	ast, iss := c.env.Compile(expr)
	if iss.Err() != nil {
		return nil, iss.Err()
	}
	if ast.OutputType() != cel.BoolType && ast.OutputType() != cel.DynType {
		return nil, fmt.Errorf("condition must evaluate to bool, got %s", ast.OutputType())
	}
	return c.env.Program(ast, cel.CostLimit(costLimit), cel.EvalOptions(c.options))
}

// CompiledPolicy is an AgentPolicy prepared for evaluation.
type CompiledPolicy struct {
	// Key is "<namespace>/<name>" of the policy.
	Key      string
	Selector labels.Selector
	DryRun   bool
	Rules    []CompiledRule
}

// CompiledRule is a policy rule prepared for evaluation.
type CompiledRule struct {
	Name      string
	Action    kapv1beta1.RuleAction
	Match     kapv1beta1.RuleMatch
	Condition cel.Program // nil when the rule has no condition
	Message   string
}

// ApprovalTimeout returns how long a tool call held by a RequireApproval rule
// waits for a decision.
func ApprovalTimeout(r *kapv1beta1.PolicyRule) time.Duration {
	if r.Approval == nil || r.Approval.Timeout == nil {
		return kapv1beta1.DefaultApprovalTimeout
	}
	return r.Approval.Timeout.Duration
}

// validateApproval checks the constraints of RequireApproval rules that the
// API server validates, for policies that do not come from it.
func validateApproval(r *kapv1beta1.PolicyRule) error {
	if r.Action != kapv1beta1.RuleActionRequireApproval {
		if r.Approval != nil {
			return errors.New("approval is only valid with the RequireApproval action")
		}
		return nil
	}
	toolsOnly := len(r.Match.Tools) > 0 ||
		(len(r.Match.Operations) > 0 && !slices.ContainsFunc(r.Match.Operations, func(o kapv1beta1.Operation) bool {
			return o != kapv1beta1.OperationToolCall
		}))
	if !toolsOnly {
		return errors.New("RequireApproval rules apply to tool calls only: set match.tools, or match.operations to [ToolCall]")
	}
	if t := ApprovalTimeout(r); t < kapv1beta1.MinApprovalTimeout || t > kapv1beta1.MaxApprovalTimeout {
		return fmt.Errorf("approval.timeout must be between %s and %s", kapv1beta1.MinApprovalTimeout, kapv1beta1.MaxApprovalTimeout)
	}
	return nil
}

// Selects reports whether the policy applies to an agent with the given labels.
func (p *CompiledPolicy) Selects(agentLabels map[string]string) bool {
	return p.Selector.Matches(labels.Set(agentLabels))
}

// Compile compiles every rule of the policy. All rule errors are reported
// together so that users can fix them in one pass.
func (c *Compiler) Compile(p *kapv1beta1.AgentPolicy) (*CompiledPolicy, error) {
	selector, err := metav1.LabelSelectorAsSelector(&p.Spec.AgentSelector)
	if err != nil {
		return nil, fmt.Errorf("spec.agentSelector: %w", err)
	}
	cp := &CompiledPolicy{
		Key:      p.Namespace + "/" + p.Name,
		Selector: selector,
		DryRun:   p.Spec.Mode == kapv1beta1.PolicyModeDryRun,
		Rules:    make([]CompiledRule, 0, len(p.Spec.Rules)),
	}
	var errs []error
	for i := range p.Spec.Rules {
		r := &p.Spec.Rules[i]
		if err := validateApproval(r); err != nil {
			errs = append(errs, fmt.Errorf("spec.rules[%d] (%s): %w", i, r.Name, err))
			continue
		}
		rule := CompiledRule{Name: r.Name, Action: r.Action, Match: r.Match, Message: r.Message}
		if r.When != "" {
			prg, err := c.CompileCondition(r.When)
			if err != nil {
				errs = append(errs, fmt.Errorf("spec.rules[%d] (%s).when: %w", i, r.Name, err))
				continue
			}
			rule.Condition = prg
		}
		cp.Rules = append(cp.Rules, rule)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return cp, nil
}
