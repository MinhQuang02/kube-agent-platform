package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// PrometheusRuleGVK is the kind of the Prometheus Operator's rule objects.
var PrometheusRuleGVK = schema.GroupVersionKind{Group: "monitoring.coreos.com", Version: "v1", Kind: "PrometheusRule"}

// sloRuleSuffix names the PrometheusRule of an agent's SLOs.
const sloRuleSuffix = "-slos"

// SLORuleName returns the name of the PrometheusRule of an agent's SLOs.
func SLORuleName(agent *kapv1alpha1.Agent) string { return agent.Name + sloRuleSuffix }

// errorRatioWindows are the windows over which the error ratio of every SLO is
// recorded: the short and long windows of the burn rate alerts.
var errorRatioWindows = []string{"5m", "30m", "1h", "2h", "6h", "1d", "3d"}

// burnAlert is one pair of windows of a multi-window, multi-burn-rate alert:
// it fires when, over both windows, the error budget is consumed at a rate
// that would exhaust budgetSpent of it within the long window.
type burnAlert struct {
	long, short string
	longHours   int64
	budgetSpent *big.Rat
	severity    string
}

var burnAlerts = []burnAlert{
	{long: "1h", short: "5m", longHours: 1, budgetSpent: big.NewRat(2, 100), severity: "critical"},
	{long: "6h", short: "30m", longHours: 6, budgetSpent: big.NewRat(5, 100), severity: "critical"},
	{long: "1d", short: "2h", longHours: 24, budgetSpent: big.NewRat(10, 100), severity: "warning"},
	{long: "3d", short: "6h", longHours: 72, budgetSpent: big.NewRat(10, 100), severity: "warning"},
}

// Bucket boundaries of the histograms that the Latency and RunCost indicators
// use, as they appear in the le label.
var (
	latencyBuckets = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120}
	runCostBuckets = []string{"0.0001", "0.001", "0.01", "0.05", "0.1", "0.25", "0.5", "1", "2.5", "5", "10", "25"}
)

type ruleGroup struct {
	Name  string `json:"name"`
	Rules []rule `json:"rules"`
}

type rule struct {
	Record      string            `json:"record,omitempty"`
	Alert       string            `json:"alert,omitempty"`
	Expr        string            `json:"expr"`
	For         string            `json:"for,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// sloRuleGroups returns a rule group for every SLO of the agent, with
// recording rules for the error ratio, the objective and the remaining error
// budget, and burn rate alerts.
func sloRuleGroups(agent *kapv1alpha1.Agent) ([]ruleGroup, error) {
	groups := make([]ruleGroup, 0, len(agent.Spec.SLOs))
	for i := range agent.Spec.SLOs {
		g, err := sloRuleGroup(agent, &agent.Spec.SLOs[i])
		if err != nil {
			return nil, fmt.Errorf("SLO %q: %w", agent.Spec.SLOs[i].Name, err)
		}
		groups = append(groups, g)
	}
	return groups, nil
}

func sloRuleGroup(agent *kapv1alpha1.Agent, slo *kapv1alpha1.ServiceLevelObjective) (ruleGroup, error) {
	errorRatio, err := errorRatioExpr(agent, slo)
	if err != nil {
		return ruleGroup{}, err
	}
	target, ok := new(big.Rat).SetString(slo.Target)
	if !ok || target.Sign() <= 0 || target.Cmp(big.NewRat(100, 1)) >= 0 {
		return ruleGroup{}, fmt.Errorf("target %q is not a percentage between 0 and 100", slo.Target)
	}
	objective := new(big.Rat).Quo(target, big.NewRat(100, 1))
	budget := new(big.Rat).Sub(big.NewRat(1, 1), objective)
	days := int64(slo.WindowDays)
	if days == 0 {
		days = 28
	}
	window := fmt.Sprintf("%dd", days)

	sloLabels := map[string]string{"slo": slo.Name}
	series := func(name string) string {
		return fmt.Sprintf(`%s{namespace=%q,agent=%q,slo=%q}`, name, agent.Namespace, agent.Name, slo.Name)
	}
	g := ruleGroup{Name: fmt.Sprintf("kap-slo.%s.%s.%s", agent.Namespace, agent.Name, slo.Name)}
	for _, w := range errorRatioWindows {
		g.Rules = append(g.Rules, rule{Record: "kap:slo_error_ratio:rate" + w, Expr: errorRatio(w), Labels: sloLabels})
	}
	g.Rules = append(g.Rules,
		rule{
			Record: "kap:slo_objective:ratio",
			Expr:   fmt.Sprintf("vector(%s)", ratString(objective)),
			Labels: map[string]string{
				"namespace": agent.Namespace, "agent": agent.Name, "slo": slo.Name,
				"indicator": string(slo.Indicator), "window": window,
			},
		},
		rule{
			Record: "kap:slo_error_ratio:window",
			Expr:   fmt.Sprintf("avg_over_time(%s[%s])", series("kap:slo_error_ratio:rate5m"), window),
			Labels: sloLabels,
		},
		rule{
			Record: "kap:slo_error_budget_remaining:ratio",
			Expr:   fmt.Sprintf("1 - %s / %s", series("kap:slo_error_ratio:window"), ratString(budget)),
			Labels: sloLabels,
		},
	)

	for _, severity := range []string{"critical", "warning"} {
		var conds, rates []string
		for _, a := range burnAlerts {
			if a.severity != severity {
				continue
			}
			// The budget is spent at this many times the rate that would
			// consume it exactly over the SLO window. Burning slower than
			// that never exhausts the budget, so the factor is at least 1.
			factor := new(big.Rat).Mul(a.budgetSpent, big.NewRat(days*24, a.longHours))
			if factor.Cmp(big.NewRat(1, 1)) < 0 {
				factor.SetInt64(1)
			}
			threshold := new(big.Rat).Mul(factor, budget)
			if threshold.Cmp(big.NewRat(1, 1)) >= 0 {
				// An error ratio cannot exceed 1, so the alert could never fire.
				continue
			}
			t := ratString(threshold)
			conds = append(conds, fmt.Sprintf("(%s > %s and %s > %s)",
				series("kap:slo_error_ratio:rate"+a.long), t, series("kap:slo_error_ratio:rate"+a.short), t))
			f, _ := factor.Float64()
			rate := fmt.Sprintf("%sx over %s", strconv.FormatFloat(math.Round(f*100)/100, 'f', -1, 64), a.long)
			if len(rates) == 0 {
				rate = strings.Replace(rate, "x over", "x the sustainable rate over", 1)
			}
			rates = append(rates, rate)
		}
		if len(conds) == 0 {
			continue
		}
		speed := "fast"
		if severity == "warning" {
			speed = "steadily"
		}
		g.Rules = append(g.Rules, rule{
			Alert: "KapAgentErrorBudgetBurn",
			Expr:  strings.Join(conds, "\nor\n"),
			For:   "2m",
			Labels: map[string]string{
				"severity": severity, "slo": slo.Name, "indicator": string(slo.Indicator),
			},
			Annotations: map[string]string{
				"summary": fmt.Sprintf("Agent %s/%s is consuming the error budget of SLO %s %s",
					agent.Namespace, agent.Name, slo.Name, speed),
				"description": fmt.Sprintf("The error budget of SLO %s (%s, %s%% over %s) is being consumed at more than %s.",
					slo.Name, slo.Indicator, slo.Target, window, strings.Join(rates, " or ")),
			},
		})
	}
	return g, nil
}

// errorRatioExpr returns a function that builds the expression of the SLO's
// error ratio over a window.
func errorRatioExpr(agent *kapv1alpha1.Agent, slo *kapv1alpha1.ServiceLevelObjective) (func(string) string, error) {
	sel := func(extra ...string) string {
		m := append([]string{fmt.Sprintf("namespace=%q", agent.Namespace), fmt.Sprintf("agent=%q", agent.Name)}, extra...)
		return "{" + strings.Join(m, ",") + "}"
	}
	sum := func(metric, selector, w string) string {
		return fmt.Sprintf("sum by (namespace, agent) (rate(%s%s[%s]))", metric, selector, w)
	}
	// badOverTotal treats a missing bad series as zero bad events, so that the
	// ratio exists as soon as there are events.
	badOverTotal := func(badMetric, badSel, totalMetric, totalSel string) func(string) string {
		return func(w string) string {
			total := sum(totalMetric, totalSel, w)
			return fmt.Sprintf("(\n  %s\n  or\n  %s * 0\n)\n/\n%s", sum(badMetric, badSel, w), total, total)
		}
	}
	// notWithin is the proportion of observations of a histogram above a
	// bucket boundary.
	notWithin := func(histogram, le string, extra ...string) func(string) string {
		return func(w string) string {
			return fmt.Sprintf("1 - (\n  %s\n  /\n  %s\n)",
				sum(histogram+"_bucket", sel(append(extra, le)...), w), sum(histogram+"_count", sel(extra...), w))
		}
	}

	op := slo.Operation
	if op == "" {
		op = kapv1alpha1.StepKindModelCall
	}
	kind := fmt.Sprintf("kind=%q", op)
	switch slo.Indicator {
	case kapv1alpha1.SLIAvailability:
		return badOverTotal("kap_step_errors_total", sel(kind), "kap_steps_total", sel(kind, `decision="allowed"`)), nil
	case kapv1alpha1.SLILatency:
		d, err := time.ParseDuration(slo.Threshold)
		if err != nil {
			return nil, fmt.Errorf("latency threshold %q: %w", slo.Threshold, err)
		}
		le, err := bucketMatcher(d.Seconds(), latencyBuckets)
		if err != nil {
			return nil, fmt.Errorf("latency threshold %q: %w", slo.Threshold, err)
		}
		return notWithin("kap_step_duration_seconds", le, kind), nil
	case kapv1alpha1.SLIDenials:
		return badOverTotal("kap_steps_total", sel(`decision="denied"`), "kap_steps_total", sel()), nil
	case kapv1alpha1.SLIToolErrors:
		return badOverTotal("kap_tool_call_errors_total", sel(),
			"kap_steps_total", sel(`kind="ToolCall"`, `decision="allowed"`)), nil
	case kapv1alpha1.SLIRunCost:
		cost, err := strconv.ParseFloat(slo.Threshold, 64)
		if err != nil {
			return nil, fmt.Errorf("run cost threshold %q: %w", slo.Threshold, err)
		}
		buckets := make([]float64, len(runCostBuckets))
		for i, b := range runCostBuckets {
			buckets[i], _ = strconv.ParseFloat(b, 64)
		}
		le, err := bucketMatcher(cost, buckets)
		if err != nil {
			return nil, fmt.Errorf("run cost threshold %q: %w", slo.Threshold, err)
		}
		return notWithin("kap_run_cost_dollars", le), nil
	}
	return nil, fmt.Errorf("unknown indicator %q", slo.Indicator)
}

// bucketMatcher returns a matcher of the le label for a bucket boundary.
// Integer boundaries match both the "1" and the "1.0" form, because Prometheus
// normalizes le values to the latter since version 3.
func bucketMatcher(v float64, buckets []float64) (string, error) {
	for _, b := range buckets {
		if b != v {
			continue
		}
		s := strconv.FormatFloat(v, 'f', -1, 64)
		if !strings.Contains(s, ".") {
			return fmt.Sprintf(`le=~"%s|%s.0"`, s, s), nil
		}
		return fmt.Sprintf("le=%q", s), nil
	}
	return "", fmt.Errorf("not a bucket boundary of the histogram")
}

// ratString formats a rational number as the shortest decimal that parses to
// the same float64.
func ratString(r *big.Rat) string {
	f, _ := r.Float64()
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// desiredSLORule returns the PrometheusRule of the agent's SLOs.
func desiredSLORule(agent *kapv1alpha1.Agent, extraLabels map[string]string) (*unstructured.Unstructured, error) {
	groups, err := sloRuleGroups(agent)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(groups)
	if err != nil {
		return nil, err
	}
	var content []any
	if err := json.Unmarshal(raw, &content); err != nil {
		return nil, err
	}
	labels := objectLabels(agent)
	for k, v := range extraLabels {
		labels[k] = v
	}
	u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"groups": content}}}
	u.SetGroupVersionKind(PrometheusRuleGVK)
	u.SetNamespace(agent.Namespace)
	u.SetName(SLORuleName(agent))
	u.SetLabels(labels)
	return u, nil
}

// sloOutcome is the result of reconciling the SLO rules of an agent, reported
// in the SLORulesReady condition. A nil outcome removes the condition.
type sloOutcome struct {
	ready   bool
	reason  string
	message string
	// retry requests another reconciliation, to apply the rules once the
	// Prometheus Operator is installed.
	retry bool
}

// reconcileSLOs applies the PrometheusRule of the agent's SLOs, or deletes it
// when the agent has none.
func (r *AgentReconciler) reconcileSLOs(ctx context.Context, agent *kapv1alpha1.Agent) (*sloOutcome, error) {
	_, err := r.RESTMapper().RESTMapping(PrometheusRuleGVK.GroupKind(), PrometheusRuleGVK.Version)
	available := err == nil
	if err != nil && !meta.IsNoMatchError(err) {
		return nil, fmt.Errorf("discovering the PrometheusRule API: %w", err)
	}

	current := &unstructured.Unstructured{}
	current.SetGroupVersionKind(PrometheusRuleGVK)
	current.SetNamespace(agent.Namespace)
	current.SetName(SLORuleName(agent))
	if len(agent.Spec.SLOs) == 0 {
		if !available {
			return nil, nil
		}
		return nil, deleteIfOwned(ctx, r.Client, agent, current)
	}
	if !available {
		return &sloOutcome{
			reason:  kapv1alpha1.ReasonPrometheusOperatorMissing,
			message: "the PrometheusRule API (monitoring.coreos.com/v1) is not available; install the Prometheus Operator",
			retry:   true,
		}, nil
	}
	desired, err := desiredSLORule(agent, r.RuleLabels)
	if err != nil {
		return &sloOutcome{reason: kapv1alpha1.ReasonReconcileFailed, message: err.Error()}, nil //nolint:nilerr // reported in the condition; retrying cannot fix invalid SLOs
	}
	if err := r.applyOwned(ctx, agent, desired); err != nil {
		return &sloOutcome{reason: kapv1alpha1.ReasonReconcileFailed, message: err.Error()}, err
	}
	return &sloOutcome{
		ready:   true,
		reason:  kapv1alpha1.ReasonRulesApplied,
		message: fmt.Sprintf("PrometheusRule %s applied", desired.GetName()),
	}, nil
}

// ParseLabels parses a comma-separated list of key=value pairs.
func ParseLabels(s string) (map[string]string, error) {
	labels := map[string]string{}
	for _, kv := range strings.Split(s, ",") {
		kv = strings.TrimSpace(kv)
		if kv == "" {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("label %q is not of the form key=value", kv)
		}
		labels[k] = v
	}
	return labels, nil
}
