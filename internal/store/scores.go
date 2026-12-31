package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// MaxRunScores is the number of different scores that a run may have.
const MaxRunScores = 32

// ErrTooManyScores is returned when a run already has MaxRunScores scores.
var ErrTooManyScores = errors.New("the run has too many scores")

// Score is the evaluation of a run in one respect.
type Score struct {
	// Value is between 0, the worst, and 1, the best.
	Value   float64 `json:"value"`
	Comment string  `json:"comment,omitempty"`
	// Scorer is the user who recorded the score.
	Scorer string    `json:"scorer"`
	Time   time.Time `json:"time"`
}

// ScoreRun records a score of a run. It replaces the score that the run has
// under the same name.
func (s *Store) ScoreRun(ctx context.Context, namespace, agent, id, name string, score Score) (*Run, error) {
	score.Time = s.now().UTC()
	data, err := json.Marshal(score)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `UPDATE kap_runs SET scores = coalesce(scores, '{}') || jsonb_build_object($4::text, $5::jsonb)
		WHERE namespace = $1 AND agent = $2 AND run_id = $3
		AND (scores IS NULL OR scores ? $4 OR (SELECT count(*) FROM jsonb_object_keys(scores)) < $6)
		RETURNING `+runColumns, namespace, agent, id, name, data, MaxRunScores)
	if err != nil {
		return nil, err
	}
	run, err := pgx.CollectExactlyOneRow(rows, scanRun)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := s.GetRun(ctx, namespace, agent, id); err != nil {
			return nil, err
		}
		return nil, ErrTooManyScores
	}
	if err != nil {
		return nil, err
	}
	return &run, nil
}
