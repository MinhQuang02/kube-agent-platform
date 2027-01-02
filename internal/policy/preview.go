package policy

import (
	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
)

// Field is a part of the variables of conditions whose value may not be known
// when a policy is evaluated against a request of the past.
type Field int

// Fields that recorded requests may lack.
const (
	// FieldArguments are the arguments of a tool call.
	FieldArguments Field = iota
	// FieldMessage is the message of an agent call.
	FieldMessage
	// FieldText is the text of an agent call's message.
	FieldText
	// FieldUserGroups are the groups of the run's user.
	FieldUserGroups
	// FieldRunTotals are the steps, tool calls, tokens, cost and duration of
	// the run before the request.
	FieldRunTotals
)

// Unknown is a field whose value is not known, or a value within the arguments or the
// message that Path leads to by the names of fields and the positions in lists.
type Unknown struct {
	Field Field
	Path  []any
}

func (u Unknown) patterns() []*cel.AttributePatternType {
	request := func(kind, field string) *cel.AttributePatternType {
		return cel.AttributePattern("request").QualString(kind).QualString(field)
	}
	run := func(field string) *cel.AttributePatternType {
		return cel.AttributePattern("run").QualString(field)
	}
	switch u.Field {
	case FieldArguments:
		return []*cel.AttributePatternType{within(request("tool", "arguments"), u.Path)}
	case FieldMessage:
		return []*cel.AttributePatternType{within(request("agent", "message"), u.Path)}
	case FieldText:
		return []*cel.AttributePatternType{request("agent", "text")}
	case FieldUserGroups:
		return []*cel.AttributePatternType{run("user").QualString("groups")}
	case FieldRunTotals:
		return []*cel.AttributePatternType{run("steps"), run("toolCalls"), run("tokens"), run("cost"), run("elapsedSeconds")}
	default:
		return nil
	}
}

func within(p *cel.AttributePatternType, path []any) *cel.AttributePatternType {
	for _, element := range path {
		switch e := element.(type) {
		case string:
			p = p.QualString(e)
		case int:
			p = p.QualInt(int64(e))
		default:
			return p
		}
	}
	return p
}

// RuleOutcome tells whether a rule applies to a request.
type RuleOutcome int

// Outcomes of rules.
const (
	// RuleNotMatched means that the rule does not apply.
	RuleNotMatched RuleOutcome = iota
	// RuleMatched means that the rule applies.
	RuleMatched
	// RuleFailed means that the rule applies because its condition could not
	// be evaluated.
	RuleFailed
	// RuleUndetermined means that it depends on a value that is not known.
	RuleUndetermined
)

// Preview evaluates each rule of the policy against a request of which some
// fields are not known, and returns the outcomes in the order of the rules. The
// policy must have been compiled by the compiler that ForPreview returns. Like
// Authorize, it treats a rule whose condition fails as matching.
func (p *CompiledPolicy) Preview(in Input, unknown ...Unknown) ([]RuleOutcome, error) {
	outcomes := make([]RuleOutcome, len(p.Rules))
	var vars cel.PartialActivation
	for i := range p.Rules {
		r := &p.Rules[i]
		if !matchesTarget(&r.Match, &in.Request) {
			continue
		}
		if r.Condition == nil {
			outcomes[i] = RuleMatched
			continue
		}
		if vars == nil {
			var patterns []*cel.AttributePatternType
			for _, u := range unknown {
				patterns = append(patterns, u.patterns()...)
			}
			var err error
			if vars, err = cel.PartialVars(activation(&in), patterns...); err != nil {
				return nil, err
			}
		}
		out, _, err := r.Condition.Eval(vars)
		switch {
		case err != nil:
			outcomes[i] = RuleFailed
		case types.IsUnknown(out):
			outcomes[i] = RuleUndetermined
		case out == types.True:
			outcomes[i] = RuleMatched
		case out != types.False:
			outcomes[i] = RuleFailed
		}
	}
	return outcomes, nil
}
