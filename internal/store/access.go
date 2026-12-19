package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Kinds of accessed targets.
const (
	AccessModel = "Model"
	AccessTool  = "Tool"
	AccessHost  = "Host"
)

// Access is the use of a model, tool or host by an agent over a period.
type Access struct {
	Namespace string
	Agent     string
	// Kind is Model, Tool or Host.
	Kind string
	// Target is provider/model for models, server/tool for tools, and the
	// host name for hosts.
	Target string
	// Allowed counts the allowed requests; Denied the requests denied by
	// capabilities or policies.
	Allowed     int64
	Denied      int64
	LastAllowed *time.Time
	LastDenied  *time.Time
}

// updateAccessSQL adds the inserted steps to the daily access of their
// agents.
const updateAccessSQL = `
INSERT INTO kap_access_daily AS a (namespace, agent, kind, target, day, allowed, denied, last_allowed, last_denied)
SELECT namespace, agent, access_kind, target, (time AT TIME ZONE 'UTC')::date,
    count(*) FILTER (WHERE allowed),
    count(*) FILTER (WHERE NOT allowed),
    max(time) FILTER (WHERE allowed),
    max(time) FILTER (WHERE NOT allowed)
FROM (
    SELECT namespace, agent, time, allowed,
        CASE kind WHEN 'ModelCall' THEN 'Model' WHEN 'ToolCall' THEN 'Tool' ELSE 'Host' END AS access_kind,
        CASE kind
            WHEN 'ModelCall' THEN (data->>'provider') || '/' || coalesce(data->>'model', '')
            WHEN 'ToolCall' THEN (data->>'server') || '/' || (data->>'tool')
            ELSE data->>'host'
        END AS target
    FROM kap_inserted_steps
    WHERE kind IN ('ModelCall', 'ToolCall', 'Egress')
      AND (allowed OR data->'decision'->>'source' IN ('Capability', 'Policy'))
      AND CASE kind
            WHEN 'ModelCall' THEN coalesce(data->>'provider', '') <> ''
            WHEN 'ToolCall' THEN coalesce(data->>'server', '') <> '' AND coalesce(data->>'tool', '') <> ''
            ELSE coalesce(data->>'host', '') <> ''
          END
) steps
GROUP BY namespace, agent, access_kind, target, (time AT TIME ZONE 'UTC')::date
ORDER BY 1, 2, 3, 4, 5
ON CONFLICT (namespace, agent, kind, target, day) DO UPDATE SET
    allowed      = a.allowed + EXCLUDED.allowed,
    denied       = a.denied + EXCLUDED.denied,
    last_allowed = greatest(a.last_allowed, EXCLUDED.last_allowed),
    last_denied  = greatest(a.last_denied, EXCLUDED.last_denied)`

// AccessSince returns the use of models, tools and hosts since the start of
// the UTC day of since: by the agents of all namespaces if namespace is
// empty, and by one agent if agent is not. Results are ordered by namespace,
// agent, kind and target.
func (s *Store) AccessSince(ctx context.Context, namespace, agent string, since time.Time) ([]Access, error) {
	rows, err := s.pool.Query(ctx, `SELECT namespace, agent, kind, target, sum(allowed), sum(denied),
			max(last_allowed), max(last_denied)
		FROM kap_access_daily
		WHERE day >= $1::date AND ($2 = '' OR namespace = $2) AND ($3 = '' OR agent = $3)
		GROUP BY namespace, agent, kind, target
		ORDER BY namespace, agent, kind, target`, since.UTC().Format(time.DateOnly), namespace, agent)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Access, error) {
		var a Access
		err := row.Scan(&a.Namespace, &a.Agent, &a.Kind, &a.Target, &a.Allowed, &a.Denied, &a.LastAllowed, &a.LastDenied)
		return a, err
	})
}
