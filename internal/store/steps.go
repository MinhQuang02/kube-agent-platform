package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// StepQuery selects recorded steps, most recent first. Empty fields select
// all values.
type StepQuery struct {
	Namespace string
	Agent     string
	RunID     string
	Pod       string
	Kind      string
	// Allowed selects allowed or denied steps if set.
	Allowed *bool
	Since   time.Time
	Cursor  string
	Limit   int
}

// StepPage is a page of steps and the cursor of the next page.
type StepPage struct {
	Steps []event.Step
	Next  string
}

type stepCursor struct {
	Time time.Time `json:"t"`
	ID   string    `json:"i"`
}

// ListSteps returns recorded steps, most recent first.
func (s *Store) ListSteps(ctx context.Context, q StepQuery) (StepPage, error) {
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
	if q.RunID != "" {
		add("run_id = $%d", q.RunID)
	}
	if q.Pod != "" {
		add("data->>'pod' = $%d", q.Pod)
	}
	if q.Kind != "" {
		add("kind = $%d", q.Kind)
	}
	if q.Allowed != nil {
		add("allowed = $%d", *q.Allowed)
	}
	if !q.Since.IsZero() {
		add("time >= $%d", q.Since)
	}
	if q.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		var c stepCursor
		if err != nil || json.Unmarshal(raw, &c) != nil {
			return StepPage{}, ErrInvalidCursor
		}
		args = append(args, c.Time, c.ID)
		where = append(where, fmt.Sprintf("(time, id) < ($%d, $%d)", len(args)-1, len(args)))
	}
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`SELECT time, id, data FROM kap_steps WHERE %s
		ORDER BY time DESC, id DESC LIMIT $%d`, strings.Join(where, " AND "), len(args)), args...)
	if err != nil {
		return StepPage{}, err
	}
	type row struct {
		cursor stepCursor
		step   event.Step
	}
	found, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var out row
		var data []byte
		if err := r.Scan(&out.cursor.Time, &out.cursor.ID, &data); err != nil {
			return out, err
		}
		return out, json.Unmarshal(data, &out.step)
	})
	if err != nil {
		return StepPage{}, err
	}
	page := StepPage{Steps: make([]event.Step, 0, min(len(found), limit))}
	for i := range found {
		if i == limit {
			raw, _ := json.Marshal(found[i-1].cursor)
			page.Next = base64.RawURLEncoding.EncodeToString(raw)
			break
		}
		page.Steps = append(page.Steps, found[i].step)
	}
	return page, nil
}
