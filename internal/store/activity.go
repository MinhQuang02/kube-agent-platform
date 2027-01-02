package store

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Activity totals the steps of an agent over a period.
type Activity struct {
	// RunsEnded counts the runs that reported their end.
	RunsEnded    int64
	Steps        int64
	ModelCalls   int64
	ToolCalls    int64
	AgentCalls   int64
	Egress       int64
	Denials      int64
	InputTokens  int64
	OutputTokens int64
	// CostMicros is the cost of model calls in millionths of a US dollar.
	CostMicros int64
}

// AgentActivity is the recent activity of an agent.
type AgentActivity struct {
	Namespace string
	Agent     string
	// Day, Week and Month cover the last 24, 168 and 720 hours, in whole hours
	// including the current one.
	Day   Activity
	Week  Activity
	Month Activity
	// LastStepAt is the time of the agent's most recent recorded step within
	// the retention period.
	LastStepAt time.Time
}

// updateHourlySQL adds the inserted steps to the hourly activity of their
// agents.
const updateHourlySQL = `
INSERT INTO kap_agent_hourly AS h (namespace, agent, hour, runs_ended, steps, model_calls, tool_calls, agent_calls, egress, denials,
    input_tokens, output_tokens, cost_micros, last_step_at)
SELECT namespace, agent, date_trunc('hour', time, 'UTC'),
    count(*) FILTER (WHERE kind = 'RunEnded'),
    count(*) FILTER (WHERE kind IN ` + governedKinds + `),
    count(*) FILTER (WHERE kind = 'ModelCall'),
    count(*) FILTER (WHERE kind = 'ToolCall'),
    count(*) FILTER (WHERE kind = 'AgentCall'),
    count(*) FILTER (WHERE kind = 'Egress'),
    count(*) FILTER (WHERE kind IN ` + governedKinds + ` AND NOT allowed),
    coalesce(sum((data->'usage'->>'inputTokens')::bigint), 0),
    coalesce(sum((data->'usage'->>'outputTokens')::bigint), 0),
    coalesce(sum((data->'usage'->>'costMicros')::bigint), 0),
    max(time)
FROM ` + stepsTable + `
GROUP BY namespace, agent, date_trunc('hour', time, 'UTC')
ORDER BY 1, 2, 3
ON CONFLICT (namespace, agent, hour) DO UPDATE SET
    runs_ended    = h.runs_ended + EXCLUDED.runs_ended,
    steps         = h.steps + EXCLUDED.steps,
    model_calls   = h.model_calls + EXCLUDED.model_calls,
    tool_calls    = h.tool_calls + EXCLUDED.tool_calls,
    agent_calls   = h.agent_calls + EXCLUDED.agent_calls,
    egress        = h.egress + EXCLUDED.egress,
    denials       = h.denials + EXCLUDED.denials,
    input_tokens  = h.input_tokens + EXCLUDED.input_tokens,
    output_tokens = h.output_tokens + EXCLUDED.output_tokens,
    cost_micros   = h.cost_micros + EXCLUDED.cost_micros,
    last_step_at  = greatest(h.last_step_at, EXCLUDED.last_step_at)`

const activityColumns = `runs_ended, steps, model_calls, tool_calls, agent_calls, egress, denials, input_tokens, output_tokens, cost_micros`

// RecentActivity returns the activity of the agents that recorded steps
// within the retention period: of all namespaces if namespace is empty, and
// of one agent if agent is not.
func (s *Store) RecentActivity(ctx context.Context, namespace, agent string) ([]AgentActivity, error) {
	current := s.now().UTC().Truncate(time.Hour)
	day, week, month := current.Add(-23*time.Hour), current.Add(-167*time.Hour), current.Add(-719*time.Hour)
	sums := func(since string) string {
		var out string
		for _, c := range strings.Split(activityColumns, ", ") {
			out += ", coalesce(sum(" + c + ") FILTER (WHERE hour >= " + since + "), 0)"
		}
		return out
	}
	rows, err := s.pool.Query(ctx, `SELECT namespace, agent`+sums("$2")+sums("$3")+sums("$5")+`, max(last_step_at)
		FROM kap_agent_hourly
		WHERE ($1 = '' OR namespace = $1) AND ($4 = '' OR agent = $4)
		GROUP BY namespace, agent
		ORDER BY namespace, agent`, namespace, day, week, agent, month)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AgentActivity, error) {
		var a AgentActivity
		d, w, m := &a.Day, &a.Week, &a.Month
		err := row.Scan(&a.Namespace, &a.Agent,
			&d.RunsEnded, &d.Steps, &d.ModelCalls, &d.ToolCalls, &d.AgentCalls, &d.Egress, &d.Denials, &d.InputTokens, &d.OutputTokens, &d.CostMicros,
			&w.RunsEnded, &w.Steps, &w.ModelCalls, &w.ToolCalls, &w.AgentCalls, &w.Egress, &w.Denials, &w.InputTokens, &w.OutputTokens, &w.CostMicros,
			&m.RunsEnded, &m.Steps, &m.ModelCalls, &m.ToolCalls, &m.AgentCalls, &m.Egress, &m.Denials, &m.InputTokens, &m.OutputTokens, &m.CostMicros,
			&a.LastStepAt)
		return a, err
	})
}
