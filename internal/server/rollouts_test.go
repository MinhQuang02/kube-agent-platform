package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

func TestEvaluateGate(t *testing.T) {
	candidate := &store.RevisionStats{Runs: 20, Calls: 200, Errors: 10, ToolCalls: 0, Steps: 250, Denials: 5,
		Tokens: 40000, CostMicros: 240, Seconds: 90, Scores: map[string]store.ScoreStats{"helpful": {Runs: 5, Sum: 4}}}
	stable := &store.RevisionStats{Runs: 100, Calls: 1000, Errors: 30, Steps: 1000, Denials: 0,
		Tokens: 100000, CostMicros: 1000, Seconds: 400, Scores: map[string]store.ScoreStats{"helpful": {Runs: 50, Sum: 45}}}
	idle := &store.RevisionStats{}

	tests := []struct {
		name    string
		gate    kapv1alpha1.RolloutGate
		stable  *store.RevisionStats
		result  kapv1alpha1.GateResult
		value   string
		limit   string
		message string
	}{
		{"threshold met", kapv1alpha1.RolloutGate{Measure: kapv1alpha1.MeasureErrorRate, Threshold: "5"}, idle,
			kapv1alpha1.GatePassed, "5", "5", ""},
		{"threshold exceeded", kapv1alpha1.RolloutGate{Measure: kapv1alpha1.MeasureErrorRate, Threshold: "4.9"}, idle,
			kapv1alpha1.GateFailed, "5", "4.9", "the percentage of failed calls is 5, and must be at most 4.9"},
		{"rates regress in percentage points", kapv1alpha1.RolloutGate{Measure: kapv1alpha1.MeasureErrorRate, MaxRegression: "2"}, stable,
			kapv1alpha1.GatePassed, "5", "5", ""},
		{"rate regressed", kapv1alpha1.RolloutGate{Measure: kapv1alpha1.MeasureDenialRate, MaxRegression: "1"}, stable,
			kapv1alpha1.GateFailed, "2", "1", "the percentage of denied requests is 2, and must be at most 1 (0 for the stable revision)"},
		{"the value of the stable revision is context for a threshold", kapv1alpha1.RolloutGate{Measure: kapv1alpha1.MeasureErrorRate, Threshold: "4"}, stable,
			kapv1alpha1.GateFailed, "5", "4", "the percentage of failed calls is 5, and must be at most 4 (3 for the stable revision)"},
		{"no tool calls", kapv1alpha1.RolloutGate{Measure: kapv1alpha1.MeasureToolErrorRate, Threshold: "0"}, idle,
			kapv1alpha1.GatePassed, "0", "0", ""},
		{"totals regress in percent", kapv1alpha1.RolloutGate{Measure: kapv1alpha1.MeasureCostPerRun, MaxRegression: "20"}, stable,
			kapv1alpha1.GatePassed, "0.000012", "0.000012", ""},
		{"tokens", kapv1alpha1.RolloutGate{Measure: kapv1alpha1.MeasureTokensPerRun, MaxRegression: "50"}, stable,
			kapv1alpha1.GateFailed, "2000", "1500", "the number of tokens per run is 2000, and must be at most 1500 (1000 for the stable revision)"},
		{"the stricter limit applies", kapv1alpha1.RolloutGate{Measure: kapv1alpha1.MeasureDurationPerRun, Threshold: "4.2", MaxRegression: "50"}, stable,
			kapv1alpha1.GateFailed, "4.5", "4.2", "the duration per run in seconds is 4.5, and must be at most 4.2 (4 for the stable revision)"},
		{"higher scores are better", kapv1alpha1.RolloutGate{Measure: kapv1alpha1.MeasureScore, Score: "helpful", Threshold: "0.8", MinRuns: ptr.To[int32](5)}, idle,
			kapv1alpha1.GatePassed, "0.8", "0.8", ""},
		{"score regressed", kapv1alpha1.RolloutGate{Measure: kapv1alpha1.MeasureScore, Score: "helpful", MaxRegression: "10", MinRuns: ptr.To[int32](5)}, stable,
			kapv1alpha1.GateFailed, "0.8", "0.81", "the mean score helpful is 0.8, and must be at least 0.81 (0.9 for the stable revision)"},
		{"too few scored runs", kapv1alpha1.RolloutGate{Measure: kapv1alpha1.MeasureScore, Score: "helpful", Threshold: "0.9"}, idle,
			kapv1alpha1.GatePending, "0.8", "0.9", "the candidate has 5 of 10 runs with a score"},
		{"no baseline", kapv1alpha1.RolloutGate{Measure: kapv1alpha1.MeasureStepsPerRun, MaxRegression: "10"}, idle,
			kapv1alpha1.GatePending, "12.5", "", "the stable revision has 0 of 10 runs to compare with"},
		{"the threshold does not need a baseline to fail", kapv1alpha1.RolloutGate{Measure: kapv1alpha1.MeasureStepsPerRun, Threshold: "12", MaxRegression: "10"}, idle,
			kapv1alpha1.GateFailed, "12.5", "12", "the number of steps per run is 12.5, and must be at most 12"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.gate.Name = "gate"
			got := evaluateGate(&tt.gate, candidate, tt.stable, 10)
			if got.Result != tt.result || got.Value != tt.value || got.Limit != tt.limit || got.Message != tt.message {
				t.Errorf("got %+v", got)
			}
		})
	}
	if got := evaluateGate(&kapv1alpha1.RolloutGate{Measure: kapv1alpha1.MeasureErrorRate, Threshold: "1"}, idle, idle, 1); got.Result != kapv1alpha1.GatePending || got.Value != "" {
		t.Errorf("without runs: %+v", got)
	}
}

type fakeRevisions struct {
	stats   map[string]*store.RevisionStats
	queries []store.RevisionQuery
	err     error
}

func (f *fakeRevisions) RevisionStats(_ context.Context, q store.RevisionQuery) (*store.RevisionStats, error) {
	f.queries = append(f.queries, q)
	return f.stats[q.Revision], f.err
}

func TestRolloutAnalyzer(t *testing.T) {
	ctx := context.Background()
	start := metav1.NewTime(time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC))
	stepStart := metav1.NewTime(start.Add(time.Hour))
	now := start.Add(2 * time.Hour)
	agent := &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "triage"},
		Spec: kapv1alpha1.AgentSpec{Rollout: &kapv1alpha1.RolloutSpec{
			Steps: []kapv1alpha1.RolloutStep{{Weight: 10, MinRuns: ptr.To[int32](5)}, {Weight: 50}},
			Gates: []kapv1alpha1.RolloutGate{
				{Name: "errors", Measure: kapv1alpha1.MeasureErrorRate, MaxRegression: "1"},
				{Name: "quality", Measure: kapv1alpha1.MeasureScore, Score: "helpful", Threshold: "0.7"},
			},
		}},
		Status: kapv1alpha1.AgentStatus{StableRevision: "triage-1", CandidateRevision: "triage-2",
			Rollout: &kapv1alpha1.RolloutStatus{Phase: kapv1alpha1.RolloutProgressing, Step: 2, StartedAt: &start, StepStartedAt: &stepStart}},
	}
	complete := &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "worker"},
		Spec:       kapv1alpha1.AgentSpec{Rollout: &kapv1alpha1.RolloutSpec{}},
		Status:     kapv1alpha1.AgentStatus{StableRevision: "worker-1", Rollout: &kapv1alpha1.RolloutStatus{Phase: kapv1alpha1.RolloutComplete}},
	}
	rev := &kapv1alpha1.AgentRevision{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "triage-2"},
		Spec: kapv1alpha1.AgentRevisionSpec{Agent: "triage", Revision: 2}, Status: kapv1alpha1.AgentRevisionStatus{Phase: kapv1alpha1.RevisionCandidate}}
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(agent, complete, rev).WithStatusSubresource(&kapv1alpha1.AgentRevision{}).Build()
	runs := &fakeRevisions{stats: map[string]*store.RevisionStats{
		"triage-1": {Runs: 100, Calls: 100, Errors: 1},
		"triage-2": {Runs: 8, StepRuns: 3, Calls: 100, Errors: 1, Scores: map[string]store.ScoreStats{"helpful": {Runs: 2, Sum: 2}}},
	}}
	a := &RolloutAnalyzer{Client: c, Runs: runs, now: func() time.Time { return now }}
	reg := prometheus.NewRegistry()
	a.RegisterMetrics(reg)
	analysis := func() *kapv1alpha1.AgentRevision {
		t.Helper()
		if err := a.Sync(ctx); err != nil {
			t.Fatal(err)
		}
		got := &kapv1alpha1.AgentRevision{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(rev), got); err != nil {
			t.Fatal(err)
		}
		if got.Status.Analysis == nil || got.Status.Phase != kapv1alpha1.RevisionCandidate {
			t.Fatalf("status = %+v", got.Status)
		}
		return got
	}

	first := analysis()
	got := first.Status.Analysis
	if got.Step != 2 || got.Runs != 8 || got.StepRuns != 3 || got.StableRuns != 100 || len(got.Gates) != 2 || !got.ObservedAt.Time.Equal(now) {
		t.Errorf("analysis = %+v", got)
	}
	if got.Gates[0].Result != kapv1alpha1.GatePassed || got.Gates[1].Result != kapv1alpha1.GatePending {
		t.Errorf("gates = %+v", got.Gates)
	}
	if len(runs.queries) != 2 {
		t.Fatalf("queries = %+v", runs.queries)
	}
	if q := runs.queries[0]; q.Revision != "triage-2" || !q.Since.Equal(start.Time) || !q.StepSince.Equal(stepStart.Time) || len(q.Scores) != 1 {
		t.Errorf("candidate query = %+v", q)
	}
	if q := runs.queries[1]; q.Revision != "triage-1" || !q.Since.Equal(start.Add(-24*time.Hour)) {
		t.Errorf("stable query = %+v", q)
	}
	if v := testutil.ToFloat64(a.phase.WithLabelValues("team-a", "triage", "Progressing")); v != 1 {
		t.Errorf("phase metric = %v", v)
	}
	if v := testutil.ToFloat64(a.phase.WithLabelValues("team-a", "worker", "Complete")); v != 1 {
		t.Errorf("phase metric of a complete rollout = %v", v)
	}
	if v := testutil.ToFloat64(a.gate.WithLabelValues("team-a", "triage", "quality")); v != -1 {
		t.Errorf("gate metric = %v, want pending", v)
	}

	// An unchanged analysis is only renewed when it gets old.
	now = now.Add(10 * time.Second)
	if again := analysis(); again.ResourceVersion != first.ResourceVersion {
		t.Error("an unchanged analysis was written again")
	}
	now = now.Add(time.Minute)
	if renewed := analysis(); !renewed.Status.Analysis.ObservedAt.Time.Equal(now) {
		t.Errorf("observed at %v, want %v", renewed.Status.Analysis.ObservedAt, now)
	}
	// Changes are written at once.
	runs.stats["triage-2"].Errors = 10
	now = now.Add(time.Second)
	if failed := analysis().Status.Analysis; failed.Gates[0].Result != kapv1alpha1.GateFailed || !failed.ObservedAt.Time.Equal(now) {
		t.Errorf("analysis = %+v", failed)
	}

	runs.err = errors.New("no database")
	if err := a.Sync(ctx); err == nil {
		t.Error("a failure to measure is not reported")
	}
	// Without recording, rollouts are only counted.
	a.Runs = nil
	if err := a.Sync(ctx); err != nil {
		t.Error(err)
	}
}
