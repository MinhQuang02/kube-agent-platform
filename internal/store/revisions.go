package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// maxRevisionRuns bounds the runs of a revision that are measured, the most recent
// first, so that measuring a busy agent stays cheap.
const maxRevisionRuns = 5000

// RevisionQuery selects the runs of a revision to measure.
type RevisionQuery struct {
	Namespace, Agent, Revision string
	// Since selects the runs that ended at or after it.
	Since time.Time
	// StepSince is the time from which RevisionStats.StepRuns counts.
	StepSince time.Time
	// Scores are the names of the evaluation scores to measure.
	Scores []string
}

// RevisionStats are totals of the ended runs of a revision.
type RevisionStats struct {
	Runs int64
	// StepRuns is the number of runs that ended since StepSince.
	StepRuns int64
	// Calls counts the model, tool and agent calls, and Steps all governed
	// requests.
	Calls, Errors         int64
	ToolCalls, ToolErrors int64
	Steps, Denials        int64
	Tokens, CostMicros    int64
	// Seconds is the sum of the durations of the runs.
	Seconds float64
	// Scores holds the totals of the requested scores that a run has.
	Scores map[string]ScoreStats
}

// ScoreStats are the totals of an evaluation score.
type ScoreStats struct {
	// Runs is the number of runs with the score.
	Runs int64
	Sum  float64
}

// revisionRunsSQL selects the measured runs. A run cannot end before it started, but
// the index is by start; runs longer than a week are not measured.
const revisionRunsSQL = `SELECT * FROM kap_runs
	WHERE namespace = $1 AND agent = $2 AND revision = $3 AND ended_at >= $4 AND started_at >= $4::timestamptz - interval '7 days'
	ORDER BY started_at DESC LIMIT $5`

// RevisionStats measures the runs of a revision.
func (s *Store) RevisionStats(ctx context.Context, q RevisionQuery) (*RevisionStats, error) {
	st := &RevisionStats{}
	err := s.pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE ended_at >= $6),
			coalesce(sum(model_calls + tool_calls + agent_calls), 0)::bigint, coalesce(sum(errors), 0)::bigint,
			coalesce(sum(tool_calls), 0)::bigint, coalesce(sum(tool_errors), 0)::bigint,
			coalesce(sum(steps), 0)::bigint, coalesce(sum(denials), 0)::bigint,
			coalesce(sum(input_tokens + output_tokens), 0)::bigint, coalesce(sum(cost_micros), 0)::bigint,
			coalesce(sum(extract(epoch FROM ended_at - started_at)), 0)::float8
		FROM (`+revisionRunsSQL+`) AS runs`,
		q.Namespace, q.Agent, q.Revision, q.Since, maxRevisionRuns, q.StepSince).
		Scan(&st.Runs, &st.StepRuns, &st.Calls, &st.Errors, &st.ToolCalls, &st.ToolErrors, &st.Steps, &st.Denials,
			&st.Tokens, &st.CostMicros, &st.Seconds)
	if err != nil || len(q.Scores) == 0 {
		return st, err
	}
	rows, err := s.pool.Query(ctx, `SELECT name, count(*), sum((scores->name->>'value')::float8)
		FROM (`+revisionRunsSQL+`) AS runs, unnest($6::text[]) AS name
		WHERE scores ? name GROUP BY name`,
		q.Namespace, q.Agent, q.Revision, q.Since, maxRevisionRuns, q.Scores)
	if err != nil {
		return nil, err
	}
	st.Scores = map[string]ScoreStats{}
	var name string
	var score ScoreStats
	_, err = pgx.ForEachRow(rows, []any{&name, &score.Runs, &score.Sum}, func() error {
		st.Scores[name] = score
		return nil
	})
	return st, err
}
