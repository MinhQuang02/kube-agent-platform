package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// ReplayQuery selects the governed requests of agents within [Since, Until).
type ReplayQuery struct {
	Namespace string
	Agents    []string
	Since     time.Time
	Until     time.Time
	// MaxSteps bounds the number of requests; the earliest are left out.
	MaxSteps int
}

// ReplayPeriod is the part of a queried period that is replayed.
type ReplayPeriod struct {
	// From is Since, or later if the period has more than MaxSteps requests.
	From      time.Time
	Truncated bool
	// Earlier are the runs that started before From and continued after it, so
	// that only a part of their requests is replayed.
	Earlier []event.RunRef
}

// ReplayPeriod returns the period that Replay covers for a query.
func (s *Store) ReplayPeriod(ctx context.Context, q ReplayQuery) (ReplayPeriod, error) {
	p := ReplayPeriod{From: q.Since}
	err := s.pool.QueryRow(ctx, `SELECT time FROM kap_steps
		WHERE namespace = $1 AND agent = ANY($2) AND time >= $3 AND time < $4 AND kind IN `+governedKinds+`
		ORDER BY time DESC OFFSET $5 LIMIT 1`,
		q.Namespace, q.Agents, q.Since, q.Until, q.MaxSteps).Scan(&p.From)
	switch {
	case err == nil:
		p.Truncated = true
		// The step at this time is the first that is left out. Times have a
		// resolution of a microsecond.
		p.From = p.From.Add(time.Microsecond)
	case !errors.Is(err, pgx.ErrNoRows):
		return p, err
	}
	rows, err := s.pool.Query(ctx, `SELECT agent, run_id FROM kap_runs
		WHERE namespace = $1 AND agent = ANY($2) AND started_at < $3 AND last_step_at >= $3`,
		q.Namespace, q.Agents, p.From)
	if err != nil {
		return p, err
	}
	p.Earlier, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (event.RunRef, error) {
		ref := event.RunRef{Namespace: q.Namespace}
		return ref, r.Scan(&ref.Agent, &ref.Run)
	})
	return p, err
}

// Replay calls fn for each governed request since from, in the order in which they
// were made. Payloads that no policy can refer to are left out: responses and the
// requests of model calls.
func (s *Store) Replay(ctx context.Context, q ReplayQuery, from time.Time, fn func(*event.Step) error) error {
	rows, err := s.pool.Query(ctx, `SELECT CASE WHEN kind IN ('ToolCall', 'AgentCall') THEN data - 'response'
			ELSE data - '{request,response}'::text[] END
		FROM kap_steps
		WHERE namespace = $1 AND agent = ANY($2) AND time >= $3 AND time < $4 AND kind IN `+governedKinds+`
		ORDER BY time, id`,
		q.Namespace, q.Agents, from, q.Until)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return err
		}
		var step event.Step
		if err := json.Unmarshal(data, &step); err != nil {
			return err
		}
		if err := fn(&step); err != nil {
			return err
		}
	}
	return rows.Err()
}
