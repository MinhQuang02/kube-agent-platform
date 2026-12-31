package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/revision"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// +kubebuilder:rbac:groups=kap.dev,resources=agentrevisions/status,verbs=get;patch

const (
	// rolloutInterval is how often the runs of candidates are analyzed.
	rolloutInterval = 10 * time.Second
	// analysisRenewal is how often an analysis is written again if nothing
	// changed. The controller does not trust older ones.
	analysisRenewal = time.Minute
	// baselinePeriod is how long before the start of a rollout the runs of the
	// stable revision are taken into account.
	baselinePeriod = 24 * time.Hour
)

// RevisionStore measures the runs of revisions.
type RevisionStore interface {
	RevisionStats(ctx context.Context, q store.RevisionQuery) (*store.RevisionStats, error)
}

// RolloutAnalyzer compares the runs of the candidates of rollouts with those of the
// stable revisions, and reports the outcome of the gates in the status of the
// candidates' AgentRevisions. The controller decides about the rollout.
type RolloutAnalyzer struct {
	Client client.Client
	// Runs measures runs; without it, only metrics are reported.
	Runs     RevisionStore
	Logger   *slog.Logger
	Interval time.Duration
	now      func() time.Time

	phase *prometheus.GaugeVec
	gate  *prometheus.GaugeVec
}

// RegisterMetrics registers the metrics of rollouts.
func (a *RolloutAnalyzer) RegisterMetrics(reg prometheus.Registerer) {
	a.phase = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kap_agent_rollout",
		Help: "State of the rollout of an agent: 1 for its current phase.",
	}, []string{"namespace", "agent", "phase"})
	a.gate = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kap_agent_rollout_gate",
		Help: "Outcome of a gate of the rollout in progress: 1 if the candidate passed it, 0 if it failed it, and -1 while there are too few runs.",
	}, []string{"namespace", "agent", "gate"})
	reg.MustRegister(a.phase, a.gate)
}

// Start implements manager.Runnable.
func (a *RolloutAnalyzer) Start(ctx context.Context) error {
	interval := a.Interval
	if interval <= 0 {
		interval = rolloutInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := a.Sync(ctx); err != nil && ctx.Err() == nil {
			a.log().Error("analyzing rollouts failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (a *RolloutAnalyzer) log() *slog.Logger {
	if a.Logger != nil {
		return a.Logger
	}
	return slog.Default()
}

// Sync analyzes the candidates of all agents.
func (a *RolloutAnalyzer) Sync(ctx context.Context) error {
	agents := &kapv1alpha1.AgentList{}
	if err := a.Client.List(ctx, agents); err != nil {
		return err
	}
	if a.phase != nil {
		a.phase.Reset()
		a.gate.Reset()
	}
	var errs []error
	for i := range agents.Items {
		agent := &agents.Items[i]
		if agent.Spec.Rollout == nil || agent.Status.Rollout == nil {
			continue
		}
		if a.phase != nil {
			a.phase.WithLabelValues(agent.Namespace, agent.Name, string(agent.Status.Rollout.Phase)).Set(1)
		}
		if agent.Status.CandidateRevision == "" || agent.Status.Rollout.StartedAt == nil {
			continue
		}
		if err := a.analyze(ctx, agent); err != nil {
			errs = append(errs, fmt.Errorf("agent %s/%s: %w", agent.Namespace, agent.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (a *RolloutAnalyzer) analyze(ctx context.Context, agent *kapv1alpha1.Agent) error {
	ro, spec := agent.Status.Rollout, agent.Spec.Rollout
	needsRuns := len(spec.Gates) > 0 || slices.ContainsFunc(spec.Steps, func(s kapv1alpha1.RolloutStep) bool { return s.MinRuns != nil })
	if a.Runs == nil || !needsRuns {
		return nil
	}
	rev, err := revision.Get(ctx, a.Client, agent, agent.Status.CandidateRevision)
	if err != nil {
		return err
	}
	now := time.Now()
	if a.now != nil {
		now = a.now()
	}
	var scores []string
	compared := false
	for _, g := range spec.Gates {
		if g.Score != "" && !slices.Contains(scores, g.Score) {
			scores = append(scores, g.Score)
		}
		compared = compared || g.MaxRegression != ""
	}
	q := store.RevisionQuery{Namespace: agent.Namespace, Agent: agent.Name, Revision: agent.Status.CandidateRevision,
		Since: ro.StartedAt.Time, StepSince: ptr.Deref(ro.StepStartedAt, *ro.StartedAt).Time, Scores: scores}
	candidate, err := a.Runs.RevisionStats(ctx, q)
	if err != nil {
		return fmt.Errorf("measuring revision %s: %w", q.Revision, err)
	}
	stable := &store.RevisionStats{}
	if compared {
		q.Revision, q.Since = agent.Status.StableRevision, ro.StartedAt.Add(-baselinePeriod)
		if stable, err = a.Runs.RevisionStats(ctx, q); err != nil {
			return fmt.Errorf("measuring revision %s: %w", q.Revision, err)
		}
	}

	analysis := &kapv1alpha1.RevisionAnalysis{ObservedAt: metav1.NewTime(now), Step: ro.Step,
		Runs: candidate.Runs, StepRuns: candidate.StepRuns, StableRuns: stable.Runs}
	minRuns := int64(1)
	if len(spec.Steps) > 0 {
		minRuns = int64(ptr.Deref(spec.Steps[0].MinRuns, 1))
	}
	for i := range spec.Gates {
		status := evaluateGate(&spec.Gates[i], candidate, stable, minRuns)
		analysis.Gates = append(analysis.Gates, status)
		if a.gate != nil {
			v := map[kapv1alpha1.GateResult]float64{kapv1alpha1.GatePassed: 1, kapv1alpha1.GateFailed: 0, kapv1alpha1.GatePending: -1}
			a.gate.WithLabelValues(agent.Namespace, agent.Name, status.Name).Set(v[status.Result])
		}
	}
	if old := rev.Status.Analysis; old != nil && now.Sub(old.ObservedAt.Time) < analysisRenewal {
		same := *analysis
		same.ObservedAt = old.ObservedAt
		if equality.Semantic.DeepEqual(old, &same) {
			return nil
		}
	}
	original := rev.DeepCopy()
	rev.Status.Analysis = analysis
	if err := a.Client.Status().Patch(ctx, rev, client.MergeFrom(original)); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("reporting the analysis of revision %s: %w", rev.Name, err)
	}
	return nil
}

// evaluateGate decides whether a candidate passes a gate. minRuns is the number of
// runs the gate needs unless it sets its own.
func evaluateGate(g *kapv1alpha1.RolloutGate, candidate, stable *store.RevisionStats, minRuns int64) kapv1alpha1.GateStatus {
	if g.MinRuns != nil {
		minRuns = int64(*g.MinRuns)
	}
	st := kapv1alpha1.GateStatus{Name: g.Name, Result: kapv1alpha1.GatePending}
	higher := g.Measure == kapv1alpha1.MeasureScore
	runs, value := measure(g, candidate)
	noun := "runs"
	if higher {
		noun = "runs with a score"
	}
	if runs > 0 {
		st.Value = formatValue(value)
	}
	if runs < minRuns {
		st.Message = fmt.Sprintf("the candidate has %d of %d %s", runs, minRuns, noun)
		return st
	}

	limit, limited := math.Inf(1), false
	if higher {
		limit = math.Inf(-1)
	}
	if t, err := strconv.ParseFloat(g.Threshold, 64); err == nil {
		limit, limited = t, true
	}
	baseline := true
	if m, err := strconv.ParseFloat(g.MaxRegression, 64); err == nil {
		stableRuns, stableValue := measure(g, stable)
		if stableRuns > 0 {
			st.StableValue = formatValue(stableValue)
		}
		if baseline = stableRuns >= minRuns; baseline {
			limit, limited = stricter(limit, regressionLimit(g.Measure, stableValue, m), higher), true
		} else {
			st.Message = fmt.Sprintf("the stable revision has %d of %d %s to compare with", stableRuns, minRuns, noun)
		}
	}
	if limited {
		st.Limit = formatValue(limit)
	}
	switch worse := (higher && value < limit-tolerance) || (!higher && value > limit+tolerance); {
	case limited && worse:
		st.Result = kapv1alpha1.GateFailed
		st.Message = fmt.Sprintf("%s is %s, and must be at %s %s", describe(g), st.Value, map[bool]string{true: "least", false: "most"}[higher], st.Limit)
		if st.StableValue != "" {
			st.Message += fmt.Sprintf(" (%s for the stable revision)", st.StableValue)
		}
	case baseline:
		st.Result = kapv1alpha1.GatePassed
	}
	return st
}

// tolerance absorbs rounding errors in comparisons.
const tolerance = 1e-9

func stricter(a, b float64, higher bool) float64 {
	if higher {
		return max(a, b)
	}
	return min(a, b)
}

func isRate(m kapv1alpha1.RolloutMeasure) bool {
	return m == kapv1alpha1.MeasureErrorRate || m == kapv1alpha1.MeasureToolErrorRate || m == kapv1alpha1.MeasureDenialRate
}

// regressionLimit returns the worst value that is at most the given regression
// worse than that of the stable revision.
func regressionLimit(m kapv1alpha1.RolloutMeasure, stable, regression float64) float64 {
	switch {
	case isRate(m):
		return stable + regression
	case m == kapv1alpha1.MeasureScore:
		return stable * (1 - regression/100)
	default:
		return stable * (1 + regression/100)
	}
}

// measure returns the value of a gate's measure and the number of runs that it is
// based on.
func measure(g *kapv1alpha1.RolloutGate, s *store.RevisionStats) (int64, float64) {
	percent := func(part, total int64) float64 {
		if total == 0 {
			return 0
		}
		return 100 * float64(part) / float64(total)
	}
	perRun := func(total float64) float64 {
		if s.Runs == 0 {
			return 0
		}
		return total / float64(s.Runs)
	}
	switch g.Measure {
	case kapv1alpha1.MeasureErrorRate:
		return s.Runs, percent(s.Errors, s.Calls)
	case kapv1alpha1.MeasureToolErrorRate:
		return s.Runs, percent(s.ToolErrors, s.ToolCalls)
	case kapv1alpha1.MeasureDenialRate:
		return s.Runs, percent(s.Denials, s.Steps)
	case kapv1alpha1.MeasureCostPerRun:
		return s.Runs, perRun(float64(s.CostMicros) / 1e6)
	case kapv1alpha1.MeasureTokensPerRun:
		return s.Runs, perRun(float64(s.Tokens))
	case kapv1alpha1.MeasureStepsPerRun:
		return s.Runs, perRun(float64(s.Steps))
	case kapv1alpha1.MeasureDurationPerRun:
		return s.Runs, perRun(s.Seconds)
	case kapv1alpha1.MeasureScore:
		score := s.Scores[g.Score]
		if score.Runs == 0 {
			return 0, 0
		}
		return score.Runs, score.Sum / float64(score.Runs)
	}
	return 0, 0
}

func describe(g *kapv1alpha1.RolloutGate) string {
	switch g.Measure {
	case kapv1alpha1.MeasureErrorRate:
		return "the percentage of failed calls"
	case kapv1alpha1.MeasureToolErrorRate:
		return "the percentage of tool calls with an error"
	case kapv1alpha1.MeasureDenialRate:
		return "the percentage of denied requests"
	case kapv1alpha1.MeasureCostPerRun:
		return "the cost per run in US dollars"
	case kapv1alpha1.MeasureTokensPerRun:
		return "the number of tokens per run"
	case kapv1alpha1.MeasureStepsPerRun:
		return "the number of steps per run"
	case kapv1alpha1.MeasureDurationPerRun:
		return "the duration per run in seconds"
	default:
		return "the mean score " + g.Score
	}
}

// formatValue rounds to four decimals, or for small values to four significant
// digits.
func formatValue(v float64) string {
	decimals := 4
	if v > 0 && v < 0.1 {
		decimals = 3 - int(math.Floor(math.Log10(v)))
	}
	p := math.Pow10(decimals)
	return strconv.FormatFloat(math.Round(v*p)/p, 'f', -1, 64)
}
