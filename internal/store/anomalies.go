package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// ErrAnomalyNotFound is returned for anomalies that do not exist.
var ErrAnomalyNotFound = errors.New("anomaly not found")

const (
	// baselineRuns bounds the recent runs a run is compared with, and with
	// it the cost of the comparison.
	baselineRuns = 500
	// maxKnownTargets is the number of targets of a kind from which on an
	// agent's use of another one is ordinary, such as for agents that browse.
	maxKnownTargets = 100
)

// AnomalyOptions configures the detection of anomalies.
type AnomalyOptions struct {
	// Window is the period of recent history that agents are compared with.
	Window time.Duration
	// LearningPeriod is how long an agent must have been active before the
	// first use of a model, tool, agent or host is an anomaly.
	LearningPeriod time.Duration
	// MinRuns is the number of ended runs a baseline needs.
	MinRuns int
	// Factor is the multiple of the 95th percentile of the baseline from
	// which on a run's total is an anomaly.
	Factor float64
}

// Validate reports options that cannot be applied.
func (o AnomalyOptions) Validate() error {
	switch {
	case o.Window <= 0:
		return errors.New("the anomaly window must be positive")
	case o.LearningPeriod < 0 || o.LearningPeriod > o.Window:
		return errors.New("the anomaly learning period must be between 0 and the anomaly window")
	case o.MinRuns < 1 || o.MinRuns > baselineRuns:
		return fmt.Errorf("the minimum number of runs must be between 1 and %d", baselineRuns)
	case o.Factor < 1:
		return errors.New("the anomaly factor must be at least 1")
	}
	return nil
}

// Anomaly is behavior of an agent that deviates from its recent history.
type Anomaly struct {
	Namespace string
	ID        string
	Agent     string
	Run       string
	Time      time.Time
	Type      recordsv1alpha1.AnomalyType
	Access    *recordsv1alpha1.AnomalousAccess
	Metric    *recordsv1alpha1.AnomalousMetric
}

// anomalyData is the part of an anomaly stored as JSON.
type anomalyData struct {
	Access *recordsv1alpha1.AnomalousAccess `json:"access,omitempty"`
	Metric *recordsv1alpha1.AnomalousMetric `json:"metric,omitempty"`
}

func (a *Anomaly) subject() string {
	if a.Access != nil {
		return a.Access.Kind + " " + a.Access.Target
	}
	if a.Metric != nil {
		return a.Metric.Name
	}
	return ""
}

// AnomalyQuery selects anomalies.
type AnomalyQuery struct {
	Namespace string
	Agent     string
	Run       string
	Type      recordsv1alpha1.AnomalyType
	Since     time.Time
	Limit     int
	Cursor    string
}

// AnomalyPage is a page of anomalies.
type AnomalyPage struct {
	Anomalies []Anomaly
	Next      string
}

// RecordAndDetect stores steps like Record, and records and returns the
// anomalies they reveal. Batches of an agent are serialized by its audit
// chain, so each anomaly is returned once.
func (s *Store) RecordAndDetect(ctx context.Context, steps []event.Step, o AnomalyOptions) ([]Anomaly, error) {
	return s.record(ctx, steps, &o)
}

// newAccessSQL selects the first use of every target in the inserted
// steps that the agent did not use within the window, for agents that have
// been active for the learning period and do not use many targets. It must
// run before the steps are added to the daily access.
const newAccessSQL = `
SELECT namespace, agent, run_id, time, access_kind, target
FROM (
    SELECT DISTINCT ON (namespace, agent, access_kind, target) namespace, agent, run_id, time, access_kind, target
    FROM ` + accessSteps + ` steps
    -- A budget, not the agent, chose the model of a call with a fallback.
    WHERE allowed AND NOT fallback
    ORDER BY namespace, agent, access_kind, target, time
) b
WHERE NOT EXISTS (
    SELECT 1 FROM kap_access_daily d
    WHERE d.namespace = b.namespace AND d.agent = b.agent AND d.kind = b.access_kind AND d.target = b.target
      AND d.day >= $9::date AND d.allowed > 0
) AND EXISTS (
    SELECT 1 FROM kap_access_daily d
    WHERE d.namespace = b.namespace AND d.agent = b.agent AND d.day BETWEEN $9::date AND $10::date
      -- Runtime events may be observed for a shorter time than requests.
      AND (d.kind IN ('Program', 'File')) = (b.access_kind IN ('Program', 'File'))
) AND (
    SELECT count(DISTINCT d.target) FROM kap_access_daily d
    WHERE d.namespace = b.namespace AND d.agent = b.agent AND d.kind = b.access_kind
      AND d.day >= $9::date AND d.allowed > 0
) < $11
ORDER BY time`

func detectNewAccess(ctx context.Context, tx pgx.Tx, inserted *stepRows, now time.Time, o *AnomalyOptions) ([]Anomaly, error) {
	rows, err := tx.Query(ctx, newAccessSQL, inserted.args(now.Add(-o.Window).UTC().Format(time.DateOnly),
		now.Add(-o.LearningPeriod).UTC().Format(time.DateOnly), maxKnownTargets)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Anomaly, error) {
		a := Anomaly{Type: recordsv1alpha1.AnomalyNewAccess, Access: &recordsv1alpha1.AnomalousAccess{}}
		err := row.Scan(&a.Namespace, &a.Agent, &a.Run, &a.Time, &a.Access.Kind, &a.Access.Target)
		return a, err
	})
}

// runMetrics are the totals of runs that are compared with the baseline.
// Totals below the floor are never anomalies, however small the baseline is.
var runMetrics = []struct {
	name  string
	expr  string
	floor int64
}{
	{"costMicros", "cost_micros", 50_000},
	{"tokens", "input_tokens + output_tokens", 10_000},
	{"modelCalls", "model_calls", 10},
	{"toolCalls", "tool_calls", 10},
	{"agentCalls", "agent_calls", 10},
	{"egressConnections", "egress", 10},
	{"denials", "denials", 5},
	{"durationMs", "(extract(epoch FROM ended_at - started_at) * 1000)::bigint", 60_000},
}

var (
	endedRunsSQL   string
	runBaselineSQL string
)

func init() {
	var values, percentiles []string
	for i, m := range runMetrics {
		values = append(values, fmt.Sprintf("%s AS m%d", m.expr, i))
		percentiles = append(percentiles, fmt.Sprintf("coalesce(percentile_cont(0.95) WITHIN GROUP (ORDER BY m%d), 0)", i))
	}
	endedRunsSQL = `SELECT namespace, agent, run_id, ended_at, ` + strings.Join(values, ", ") + ` FROM kap_runs
		WHERE ended_at IS NOT NULL AND (namespace, agent, run_id) IN (
			SELECT * FROM unnest($1::text[], $2::text[], $3::text[])
		) ORDER BY namespace, agent, ended_at, run_id`
	runBaselineSQL = `SELECT count(*), ` + strings.Join(percentiles, ", ") + ` FROM (
		SELECT ` + strings.Join(values, ", ") + ` FROM kap_runs
		WHERE namespace = $1 AND agent = $2 AND started_at >= $3 AND ended_at IS NOT NULL AND run_id <> ALL ($4)
		ORDER BY started_at DESC, run_id DESC LIMIT $5
	) recent`
}

type endedRun struct {
	namespace, agent, id string
	endedAt              time.Time
	values               []int64
}

// detectRunOutliers compares the runs that the inserted steps ended with the
// recent runs of their agents. It must run after the runs are updated.
func detectRunOutliers(ctx context.Context, tx pgx.Tx, inserted *stepRows, now time.Time, o *AnomalyOptions) ([]Anomaly, error) {
	var namespaces, agents, runs []string
	for i, kind := range inserted.kinds {
		if kind == string(event.KindRunEnded) && inserted.runs[i] != "" {
			namespaces, agents, runs = append(namespaces, inserted.namespaces[i]), append(agents, inserted.agents[i]), append(runs, inserted.runs[i])
		}
	}
	if len(runs) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, endedRunsSQL, namespaces, agents, runs)
	if err != nil {
		return nil, err
	}
	ended, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (endedRun, error) {
		r := endedRun{values: make([]int64, len(runMetrics))}
		dest := []any{&r.namespace, &r.agent, &r.id, &r.endedAt}
		for i := range r.values {
			dest = append(dest, &r.values[i])
		}
		err := row.Scan(dest...)
		return r, err
	})
	if err != nil {
		return nil, err
	}
	// The runs of each agent are compared with the agent's other recent runs.
	var anomalies []Anomaly
	batch := &pgx.Batch{}
	for len(ended) > 0 {
		n := 1
		for n < len(ended) && ended[n].namespace == ended[0].namespace && ended[n].agent == ended[0].agent {
			n++
		}
		runs := ended[:n]
		ended = ended[n:]
		ids := make([]string, n)
		for i := range runs {
			ids[i] = runs[i].id
		}
		batch.Queue(runBaselineSQL, runs[0].namespace, runs[0].agent, now.Add(-o.Window), ids, baselineRuns).QueryRow(func(row pgx.Row) error {
			var count int64
			p95 := make([]float64, len(runMetrics))
			dest := []any{&count}
			for i := range p95 {
				dest = append(dest, &p95[i])
			}
			if err := row.Scan(dest...); err != nil {
				return err
			}
			anomalies = append(anomalies, outliers(runs, count, p95, o)...)
			return nil
		})
	}
	return anomalies, tx.SendBatch(ctx, batch).Close()
}

// outliers returns the metrics of runs that exceed those of count earlier runs.
func outliers(runs []endedRun, count int64, p95 []float64, o *AnomalyOptions) []Anomaly {
	if count < int64(o.MinRuns) {
		return nil
	}
	var anomalies []Anomaly
	for i := range runs {
		for j, m := range runMetrics {
			threshold := max(m.floor, int64(math.Ceil(o.Factor*p95[j])))
			if runs[i].values[j] < threshold {
				continue
			}
			anomalies = append(anomalies, Anomaly{
				Namespace: runs[i].namespace, Agent: runs[i].agent, Run: runs[i].id, Time: runs[i].endedAt,
				Type: recordsv1alpha1.AnomalyRunOutlier,
				Metric: &recordsv1alpha1.AnomalousMetric{
					Name: m.name, Value: runs[i].values[j], Threshold: threshold,
					Percentile95: int64(math.Round(p95[j])), Runs: count,
				},
			})
		}
	}
	return anomalies
}

// insertAnomalies stores anomalies and returns those not stored before: a
// run that ends more than once is an outlier once.
func insertAnomalies(ctx context.Context, tx pgx.Tx, anomalies []Anomaly) ([]Anomaly, error) {
	var inserted []Anomaly
	for _, a := range anomalies {
		data, err := json.Marshal(anomalyData{Access: a.Access, Metric: a.Metric})
		if err != nil {
			return nil, err
		}
		a.ID = randomID()
		tag, err := tx.Exec(ctx, `INSERT INTO kap_anomalies (namespace, id, agent, run_id, time, type, subject, data)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT DO NOTHING`,
			a.Namespace, a.ID, a.Agent, a.Run, a.Time, string(a.Type), a.subject(), data)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() > 0 {
			inserted = append(inserted, a)
		}
	}
	return inserted, nil
}

const anomalyColumns = `namespace, id, agent, run_id, time, type, data`

func scanAnomaly(row pgx.CollectableRow) (Anomaly, error) {
	var a Anomaly
	var data []byte
	if err := row.Scan(&a.Namespace, &a.ID, &a.Agent, &a.Run, &a.Time, &a.Type, &data); err != nil {
		return a, err
	}
	var d anomalyData
	if err := json.Unmarshal(data, &d); err != nil {
		return a, err
	}
	a.Access, a.Metric = d.Access, d.Metric
	return a, nil
}

// GetAnomaly returns an anomaly.
func (s *Store) GetAnomaly(ctx context.Context, namespace, id string) (*Anomaly, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+anomalyColumns+` FROM kap_anomalies WHERE namespace = $1 AND id = $2`, namespace, id)
	if err != nil {
		return nil, err
	}
	a, err := pgx.CollectExactlyOneRow(rows, scanAnomaly)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAnomalyNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

type anomalyCursor struct {
	Time      time.Time `json:"t"`
	Namespace string    `json:"n"`
	ID        string    `json:"i"`
}

// ListAnomalies returns anomalies, most recent first.
func (s *Store) ListAnomalies(ctx context.Context, q AnomalyQuery) (AnomalyPage, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, MaxPageSize)
	where := []string{"true"}
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if q.Namespace != "" {
		add("namespace = $%d", q.Namespace)
	}
	if q.Agent != "" {
		add("agent = $%d", q.Agent)
	}
	if q.Run != "" {
		add("run_id = $%d", q.Run)
	}
	if q.Type != "" {
		add("type = $%d", string(q.Type))
	}
	if !q.Since.IsZero() {
		add("time >= $%d", q.Since)
	}
	if q.Cursor != "" {
		var c anomalyCursor
		raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		if err != nil || json.Unmarshal(raw, &c) != nil || c.ID == "" {
			return AnomalyPage{}, ErrInvalidCursor
		}
		args = append(args, c.Time, c.Namespace, c.ID)
		n := len(args)
		where = append(where, fmt.Sprintf("(time, namespace, id) < ($%d, $%d, $%d)", n-2, n-1, n))
	}
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`SELECT %s FROM kap_anomalies WHERE %s
		ORDER BY time DESC, namespace DESC, id DESC LIMIT $%d`, anomalyColumns, strings.Join(where, " AND "), len(args)), args...)
	if err != nil {
		return AnomalyPage{}, err
	}
	anomalies, err := pgx.CollectRows(rows, scanAnomaly)
	if err != nil {
		return AnomalyPage{}, err
	}
	page := AnomalyPage{Anomalies: anomalies}
	if len(anomalies) > limit {
		page.Anomalies = anomalies[:limit]
		last := page.Anomalies[limit-1]
		raw, _ := json.Marshal(anomalyCursor{Time: last.Time, Namespace: last.Namespace, ID: last.ID})
		page.Next = base64.RawURLEncoding.EncodeToString(raw)
	}
	if page.Anomalies == nil {
		page.Anomalies = []Anomaly{}
	}
	return page, nil
}
