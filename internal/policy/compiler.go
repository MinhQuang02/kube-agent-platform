package policy

import (
	"errors"
	"fmt"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/ext"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// costLimit bounds the runtime cost of a single CEL condition so that a rule
// cannot add unbounded latency to requests.
const costLimit = 1_000_000

// Compiler compiles AgentPolicy objects into an evaluable form. It is safe for
// concurrent use.
type Compiler struct {
	env *cel.Env
}

// NewCompiler returns a Compiler with the CEL environment used for rule
// conditions. Conditions can reference three variables:
//
//   - agent:   name, namespace, mode, labels
//   - run:     id, steps, toolCalls, tokens, cost (US dollars), elapsedSeconds
//   - request: operation, model.{provider,name}, tool.{server,name,arguments},
//     egress.{host,port}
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
	return &Compiler{env: env}, nil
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
	return c.env.Program(ast, cel.CostLimit(costLimit), cel.EvalOptions(cel.OptOptimize))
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
	Action    kapv1alpha1.RuleAction
	Match     kapv1alpha1.RuleMatch
	Condition cel.Program // nil when the rule has no condition
	Message   string
}

// Selects reports whether the policy applies to an agent with the given labels.
func (p *CompiledPolicy) Selects(agentLabels map[string]string) bool {
	return p.Selector.Matches(labels.Set(agentLabels))
}

// Compile compiles every rule of the policy. All rule errors are reported
// together so that users can fix them in one pass.
func (c *Compiler) Compile(p *kapv1alpha1.AgentPolicy) (*CompiledPolicy, error) {
	selector, err := metav1.LabelSelectorAsSelector(&p.Spec.AgentSelector)
	if err != nil {
		return nil, fmt.Errorf("spec.agentSelector: %w", err)
	}
	cp := &CompiledPolicy{
		Key:      p.Namespace + "/" + p.Name,
		Selector: selector,
		DryRun:   p.Spec.Mode == kapv1alpha1.PolicyModeDryRun,
		Rules:    make([]CompiledRule, 0, len(p.Spec.Rules)),
	}
	var errs []error
	for i := range p.Spec.Rules {
		r := &p.Spec.Rules[i]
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
