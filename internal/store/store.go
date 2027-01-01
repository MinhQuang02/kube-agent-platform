// Package store records runs and their steps in PostgreSQL.
//
// Steps are stored in a table partitioned by day, so that retention drops
// whole partitions, and are aggregated into one row per run as they are
// recorded. Recording is idempotent: a step delivered more than once is
// recorded and counted once.
package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Advisory lock keys that serialize schema changes across server replicas.
const (
	migrationLockKey   = 0x6b61700001
	maintenanceLockKey = 0x6b61700002
	checkpointLockKey  = 0x6b61700003
)

const (
	// partitionsBehind and partitionsAhead are the days around the current
	// one for which step partitions are kept available.
	partitionsBehind = 2
	partitionsAhead  = 3

	// Steps whose time is outside this window around the time they are
	// received are recorded at the time of receipt.
	maxStepAge  = 24 * time.Hour
	maxStepSkew = time.Hour

	// MaxPageSize bounds the number of runs or steps returned at once.
	MaxPageSize = 1000
)

// ErrNotFound is returned for runs that are not recorded.
var ErrNotFound = errors.New("run not found")

// Run summarizes a recorded run.
type Run struct {
	Namespace  string     `json:"namespace"`
	Agent      string     `json:"agent"`
	ID         string     `json:"id"`
	Mode       string     `json:"mode,omitempty"`
	StartedAt  time.Time  `json:"startedAt"`
	LastStepAt time.Time  `json:"lastStepAt"`
	EndedAt    *time.Time `json:"endedAt,omitempty"`

	Steps        int64 `json:"steps"`
	ModelCalls   int64 `json:"modelCalls"`
	ToolCalls    int64 `json:"toolCalls"`
	AgentCalls   int64 `json:"agentCalls"`
	Egress       int64 `json:"egressConnections"`
	Denials      int64 `json:"denials"`
	InputTokens  int64 `json:"inputTokens"`
	OutputTokens int64 `json:"outputTokens"`
	// CostMicros is the cost of the run's model calls in millionths of a US
	// dollar.
	CostMicros int64 `json:"costMicros"`
	// RuntimeEvents counts the runtime events observed in the run's pod.
	RuntimeEvents int64 `json:"runtimeEvents"`
	// Origin identifies the call of another agent that started the run, if one
	// did.
	Origin *event.Origin `json:"origin,omitempty"`
	// User is the user that the run acted for, if it had one.
	User *event.User `json:"user,omitempty"`
	// Revision is the revision of the agent that executed the run, if the
	// agent has revisions.
	Revision string `json:"revision,omitempty"`
	// Errors counts the allowed model, tool and agent calls that failed: the
	// upstream answered with a server error or not at all. ToolErrors counts
	// the tool calls whose result reports an error.
	Errors     int64 `json:"errors"`
	ToolErrors int64 `json:"toolErrors"`
	// Scores are the evaluation scores of the run by name.
	Scores map[string]Score `json:"scores,omitempty"`
}

// UserQuery selects the runs of a user. Empty fields match all values.
type UserQuery struct {
	Issuer, Subject string
	// Any matches the subject or the name of the user.
	Any string
}

// RunQuery selects runs, most recently started first.
type RunQuery struct {
	// Namespace restricts the runs to one namespace if set.
	Namespace string
	// Agent restricts the runs to one agent if set.
	Agent string
	// Revision restricts the runs to one revision of an agent if set.
	Revision string
	// Root selects the runs in the chains of calls that start at a run, and
	// Parent the runs that the calls of a run started. Empty fields match all
	// values.
	Root, Parent event.RunRef
	// User selects the runs of a user.
	User UserQuery
	// Since excludes runs that started earlier.
	Since time.Time
	// Limit is the maximum number of runs; it defaults to 100.
	Limit int
	// Cursor continues a previous query.
	Cursor string
}

// RunPage is a page of runs. Next is the cursor of the following page, empty
// on the last page.
type RunPage struct {
	Runs []Run  `json:"runs"`
	Next string `json:"next,omitempty"`
}

// Store records runs and steps in PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
	now  func() time.Time
	// groups combines concurrent batches of steps.
	groups groups
}

// Options configures a Store.
type Options struct {
	// URL is a PostgreSQL connection string.
	URL string
	// Now returns the current time. It defaults to time.Now.
	Now func() time.Time
}

// Open connects to the database, applies pending schema migrations and
// creates the step partitions around the current day.
func Open(ctx context.Context, o Options) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(o.URL)
	if err != nil {
		return nil, fmt.Errorf("parsing the database URL: %w", err)
	}
	limitLostConnections(cfg)
	cfg.AfterConnect = applySessionSettings
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connecting to the database: %w", err)
	}
	if err := awaitDatabase(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	s := &Store{pool: pool, now: o.Now}
	if s.now == nil {
		s.now = time.Now
	}
	if err := s.migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	if err := s.ensurePartitions(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return s, nil
}

// connectRetryInterval is the delay between attempts to reach the database.
var connectRetryInterval = time.Second

// awaitDatabase waits until the database accepts a connection or ctx ends,
// since the database may start after the server, as when both are installed
// together. A response of the database, such as a failed authentication, ends
// the wait.
func awaitDatabase(ctx context.Context, pool *pgxpool.Pool) error {
	for {
		err := pool.Ping(ctx)
		if err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) || ctx.Err() != nil {
			return fmt.Errorf("connecting to the database: %w", err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("connecting to the database: %w", err)
		case <-time.After(connectRetryInterval):
		}
	}
}

// Close releases the database connections.
func (s *Store) Close() { s.pool.Close() }

// Ping checks the database connection.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *Store) migrate(ctx context.Context) error {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	type migration struct {
		version int
		path    string
	}
	var pending []migration
	for _, f := range files {
		name := strings.TrimPrefix(f, "migrations/")
		v, err := strconv.Atoi(strings.SplitN(name, "_", 2)[0])
		if err != nil {
			return fmt.Errorf("migration %s has no version prefix", name)
		}
		pending = append(pending, migration{v, f})
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i].version < pending[j].version })

	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(migrationLockKey)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS kap_schema_migrations (
			version    integer     PRIMARY KEY,
			applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
			return fmt.Errorf("creating the migrations table: %w", err)
		}
		var current int
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM kap_schema_migrations`).Scan(&current); err != nil {
			return err
		}
		for _, m := range pending {
			if m.version <= current {
				continue
			}
			sql, err := migrations.ReadFile(m.path)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("applying migration %s: %w", m.path, err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO kap_schema_migrations (version) VALUES ($1)`, m.version); err != nil {
				return err
			}
		}
		return nil
	})
}

func day(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func partitionName(d time.Time) string { return "kap_steps_p" + d.Format("20060102") }

// ensurePartitions creates the step partitions around the current day.
func (s *Store) ensurePartitions(ctx context.Context) error {
	today := day(s.now())
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(maintenanceLockKey)); err != nil {
			return err
		}
		for i := -partitionsBehind; i <= partitionsAhead; i++ {
			d := today.AddDate(0, 0, i)
			sql := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s PARTITION OF kap_steps FOR VALUES FROM ('%s') TO ('%s')`,
				pgx.Identifier{partitionName(d)}.Sanitize(), d.Format(time.RFC3339), d.AddDate(0, 0, 1).Format(time.RFC3339))
			if _, err := tx.Exec(ctx, sql); err != nil {
				return fmt.Errorf("creating step partition for %s: %w", d.Format(time.DateOnly), err)
			}
		}
		return nil
	})
}

// Maintain creates upcoming step partitions and removes runs and steps older
// than retention. It is safe to call concurrently from several replicas.
func (s *Store) Maintain(ctx context.Context, retention time.Duration) error {
	if err := s.ensurePartitions(ctx); err != nil {
		return err
	}
	if retention <= 0 {
		return nil
	}
	cutoff := s.now().Add(-retention)
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(maintenanceLockKey)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
			WHERE i.inhparent = 'kap_steps'::regclass`)
		if err != nil {
			return err
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, name := range names {
			d, err := time.Parse("20060102", strings.TrimPrefix(name, "kap_steps_p"))
			if err != nil || !strings.HasPrefix(name, "kap_steps_p") {
				continue
			}
			// A partition is dropped once all of its steps are older than
			// the cutoff.
			if d.AddDate(0, 0, 1).After(cutoff) {
				continue
			}
			if _, err := tx.Exec(ctx, `DROP TABLE `+pgx.Identifier{name}.Sanitize()); err != nil {
				return fmt.Errorf("dropping step partition %s: %w", name, err)
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM kap_runs WHERE last_step_at < $1`, cutoff); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM kap_agent_hourly WHERE hour < $1`, cutoff.Truncate(time.Hour)); err != nil {
			return err
		}
		// A day is removed once all of it is older than the cutoff.
		if _, err := tx.Exec(ctx, `DELETE FROM kap_access_daily WHERE day < $1::date`,
			cutoff.UTC().Format(time.DateOnly)); err != nil {
			return err
		}
		if err := pruneAudit(ctx, tx, cutoff); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM kap_approvals WHERE expires_at < $1`, cutoff); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM kap_anomalies WHERE time < $1`, cutoff); err != nil {
			return err
		}
		// Ledgers are kept for a month beyond the retention period, so that
		// the ledger of a period in progress is never removed.
		_, err = tx.Exec(ctx, `DELETE FROM kap_budget_ledgers WHERE period_start < $1`, cutoff.AddDate(0, 0, -31))
		return err
	})
}

// Record stores steps and updates the runs they belong to.
func (s *Store) Record(ctx context.Context, steps []event.Step) error {
	_, err := s.record(ctx, steps, nil)
	return err
}

// record stores steps and, with anomaly options, the anomalies they reveal. Steps
// that the database does not accept do not keep the others from being recorded: they
// are found by dividing the batch, and recorded without the content that agents and
// servers determine.
func (s *Store) record(ctx context.Context, steps []event.Step, detect *AnomalyOptions) ([]Anomaly, error) {
	if len(steps) == 0 {
		return nil, nil
	}
	bounded := slices.Clone(steps)
	for i := range bounded {
		bounded[i].Bound()
		if bounded[i].ID == "" {
			bounded[i].ID = randomID()
		}
	}
	return s.recordInGroup(ctx, bounded, detect)
}

func (s *Store) recordDivided(ctx context.Context, steps []event.Step, detect *AnomalyOptions) ([]Anomaly, error) {
	anomalies, err := s.recordBatch(ctx, steps, detect)
	if err == nil || !isInvalidData(err) {
		return anomalies, err
	}
	if len(steps) == 1 {
		return s.recordBatch(ctx, []event.Step{reduced(&steps[0], err)}, detect)
	}
	half := len(steps) / 2
	first, err := s.recordDivided(ctx, steps[:half], detect)
	if err != nil {
		return nil, err
	}
	second, err := s.recordDivided(ctx, steps[half:], detect)
	return append(first, second...), err
}

// isInvalidData reports whether an error is due to the steps rather than the state
// of the database: a data exception, or an exceeded limit of the database.
func isInvalidData(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return strings.HasPrefix(pg.Code, "22") || strings.HasPrefix(pg.Code, "54")
	}
	var encoding *json.MarshalerError
	return errors.As(err, &encoding)
}

// reduced returns what can be recorded of a step that the database rejected.
func reduced(s *event.Step, cause error) event.Step {
	return event.Step{
		ID: s.ID, Time: s.Time, Kind: s.Kind, Namespace: s.Namespace, Agent: s.Agent, Mode: s.Mode, Pod: s.Pod, Revision: s.Revision,
		RunID:    s.RunID,
		Decision: event.Decision{Allowed: s.Decision.Allowed, Source: s.Decision.Source},
		Error:    "the step could not be recorded in full: " + cause.Error(),
	}
}

// stepRows are steps as the columns of a table that statements read with stepsTable.
type stepRows struct {
	times                                []time.Time
	ids, namespaces, agents, runs, kinds []string
	allowed                              []bool
	data                                 []string
}

// stepsTable is the SQL table of the steps in the first eight parameters of a
// statement. Steps are passed with every statement rather than in a temporary table,
// whose creation writes to the system catalogs in each transaction.
const stepsTable = `unnest($1::timestamptz[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::boolean[], $8::jsonb[])
    AS steps (time, id, namespace, agent, run_id, kind, allowed, data)`

func (r *stepRows) add(at time.Time, s *event.Step, data string) {
	r.times, r.ids, r.namespaces, r.agents = append(r.times, at), append(r.ids, s.ID), append(r.namespaces, s.Namespace), append(r.agents, s.Agent)
	r.runs, r.kinds, r.allowed = append(r.runs, s.RunID), append(r.kinds, string(s.Kind)), append(r.allowed, s.Decision.Allowed)
	r.data = append(r.data, data)
}

// args returns the parameters of a statement that reads stepsTable, followed by
// those of its own.
func (r *stepRows) args(more ...any) []any {
	return append([]any{r.times, r.ids, r.namespaces, r.agents, r.runs, r.kinds, r.allowed, r.data}, more...)
}

type stepKey struct {
	time time.Time
	id   string
}

// recordBatch stores steps in one transaction.
func (s *Store) recordBatch(ctx context.Context, steps []event.Step, detect *AnomalyOptions) (anomalies []Anomaly, err error) {
	now := s.now()
	var rows stepRows
	incoming := make(map[stepKey]*event.Step, len(steps))
	for i := range steps {
		st := &steps[i]
		recorded := st.Time
		if recorded.IsZero() || recorded.Before(now.Add(-maxStepAge)) || recorded.After(now.Add(maxStepSkew)) {
			recorded = now
		}
		// The database stores microseconds.
		key := stepKey{recorded.UTC().Truncate(time.Microsecond), st.ID}
		if incoming[key] != nil {
			continue
		}
		data, err := json.Marshal(st)
		if err != nil {
			return nil, err
		}
		incoming[key] = st
		rows.add(key.time, st, string(data))
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Locking the audit chains first, in a fixed order, serializes
		// batches of the same agent and prevents deadlocks between them.
		heads, err := lockChains(ctx, tx, &rows)
		if err != nil {
			return err
		}
		recorded, err := insertSteps(ctx, tx, &rows)
		if err != nil || len(recorded) == 0 {
			return err
		}
		// Only steps that were not recorded before count. Their payloads do not.
		var inserted stepRows
		for i := range recorded {
			st := *incoming[recorded[i].stepKey]
			data := recorded[i].data
			if st.Request != nil || st.Response != nil {
				st.Request, st.Response = nil, nil
				b, err := json.Marshal(&st)
				if err != nil {
					return err
				}
				data = string(b)
			}
			inserted.add(recorded[i].time, &st, data)
		}
		if _, err := tx.Exec(ctx, updateRunsSQL, inserted.args()...); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, updateHourlySQL, inserted.args()...); err != nil {
			return err
		}
		if detect != nil {
			access, err := detectNewAccess(ctx, tx, &inserted, now, detect)
			if err != nil {
				return fmt.Errorf("detecting new access: %w", err)
			}
			outliers, err := detectRunOutliers(ctx, tx, &inserted, now, detect)
			if err != nil {
				return fmt.Errorf("comparing runs: %w", err)
			}
			if anomalies, err = insertAnomalies(ctx, tx, append(access, outliers...)); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, updateAccessSQL, inserted.args()...); err != nil {
			return err
		}
		return appendToChains(ctx, tx, heads, recorded)
	})
	if err != nil {
		return nil, err
	}
	return anomalies, nil
}

// recordedStep is a step as the database stored it.
type recordedStep struct {
	stepKey
	chainKey
	data string
}

// insertSteps inserts the steps that are not recorded yet, and returns them in the
// order of their agents and times.
func insertSteps(ctx context.Context, tx pgx.Tx, steps *stepRows) ([]recordedStep, error) {
	rows, err := tx.Query(ctx, `INSERT INTO kap_steps (time, id, namespace, agent, run_id, kind, allowed, data)
		SELECT time, id, namespace, agent, run_id, kind, allowed, data FROM `+stepsTable+`
		ON CONFLICT DO NOTHING
		RETURNING time, id, namespace, agent, data::text`, steps.args()...)
	if err != nil {
		return nil, err
	}
	recorded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (recordedStep, error) {
		var r recordedStep
		err := row.Scan(&r.time, &r.id, &r.namespace, &r.agent, &r.data)
		r.time = r.time.UTC()
		return r, err
	})
	slices.SortFunc(recorded, func(a, b recordedStep) int {
		return cmp.Or(a.compare(b.chainKey), a.time.Compare(b.time), strings.Compare(a.id, b.id))
	})
	return recorded, err
}

// updateRunsSQL adds the inserted steps to the totals of their runs.
const updateRunsSQL = `
INSERT INTO kap_runs AS r (namespace, agent, run_id, mode, started_at, last_step_at, ended_at,
    steps, model_calls, tool_calls, agent_calls, egress, denials, input_tokens, output_tokens, cost_micros, runtime_events, origin, run_user,
    revision, errors, tool_errors)
SELECT namespace, agent, run_id,
    coalesce(max(data->>'mode'), ''),
    min(time),
    max(time),
    max(time) FILTER (WHERE kind = 'RunEnded'),
    count(*) FILTER (WHERE kind IN ` + governedKinds + `),
    count(*) FILTER (WHERE kind = 'ModelCall'),
    count(*) FILTER (WHERE kind = 'ToolCall'),
    count(*) FILTER (WHERE kind = 'AgentCall'),
    count(*) FILTER (WHERE kind = 'Egress'),
    count(*) FILTER (WHERE kind IN ` + governedKinds + ` AND NOT allowed),
    coalesce(sum((data->'usage'->>'inputTokens')::bigint), 0),
    coalesce(sum((data->'usage'->>'outputTokens')::bigint), 0),
    coalesce(sum((data->'usage'->>'costMicros')::bigint), 0),
    count(*) FILTER (WHERE kind IN ` + runtimeKinds + `),
    (array_agg(data->'origin') FILTER (WHERE data ? 'origin'))[1],
    (array_agg(data->'user') FILTER (WHERE data ? 'user'))[1],
    coalesce(max(data->>'revision'), ''),
    count(*) FILTER (WHERE kind IN ('ModelCall', 'ToolCall', 'AgentCall') AND allowed AND
        (coalesce((data->>'statusCode')::int, 0) >= 500 OR
         coalesce((data->>'statusCode')::int, 0) = 0 AND coalesce(data->>'error', '') <> '')),
    count(*) FILTER (WHERE kind = 'ToolCall' AND allowed AND data->'toolResultError' = 'true')
FROM ` + stepsTable + `
WHERE run_id <> ''
GROUP BY namespace, agent, run_id
ORDER BY namespace, agent, run_id
ON CONFLICT (namespace, agent, run_id) DO UPDATE SET
    mode           = CASE WHEN r.mode = '' THEN EXCLUDED.mode ELSE r.mode END,
    started_at     = least(r.started_at, EXCLUDED.started_at),
    last_step_at   = greatest(r.last_step_at, EXCLUDED.last_step_at),
    ended_at       = greatest(r.ended_at, EXCLUDED.ended_at),
    steps          = r.steps + EXCLUDED.steps,
    model_calls    = r.model_calls + EXCLUDED.model_calls,
    tool_calls     = r.tool_calls + EXCLUDED.tool_calls,
    agent_calls    = r.agent_calls + EXCLUDED.agent_calls,
    egress         = r.egress + EXCLUDED.egress,
    denials        = r.denials + EXCLUDED.denials,
    input_tokens   = r.input_tokens + EXCLUDED.input_tokens,
    output_tokens  = r.output_tokens + EXCLUDED.output_tokens,
    cost_micros    = r.cost_micros + EXCLUDED.cost_micros,
    runtime_events = r.runtime_events + EXCLUDED.runtime_events,
    origin         = coalesce(r.origin, EXCLUDED.origin),
    run_user       = coalesce(r.run_user, EXCLUDED.run_user),
    revision       = CASE WHEN r.revision = '' THEN EXCLUDED.revision ELSE r.revision END,
    errors         = r.errors + EXCLUDED.errors,
    tool_errors    = r.tool_errors + EXCLUDED.tool_errors`

// governedKinds and runtimeKinds are SQL lists of the kinds of governed
// requests and of runtime events. Only governed requests count as the steps
// of a run.
const (
	governedKinds = `('ModelCall', 'ToolCall', 'AgentCall', 'Egress')`
	runtimeKinds  = `('ProcessExec', 'NetworkConnect', 'FileAccess')`
)

const runColumns = `namespace, agent, run_id, mode, started_at, last_step_at, ended_at,
    steps, model_calls, tool_calls, agent_calls, egress, denials, input_tokens, output_tokens, cost_micros, runtime_events, origin, run_user,
    revision, errors, tool_errors, scores`

func scanRun(row pgx.CollectableRow) (Run, error) {
	var r Run
	err := row.Scan(&r.Namespace, &r.Agent, &r.ID, &r.Mode, &r.StartedAt, &r.LastStepAt, &r.EndedAt,
		&r.Steps, &r.ModelCalls, &r.ToolCalls, &r.AgentCalls, &r.Egress, &r.Denials, &r.InputTokens, &r.OutputTokens, &r.CostMicros,
		&r.RuntimeEvents, &r.Origin, &r.User, &r.Revision, &r.Errors, &r.ToolErrors, &r.Scores)
	return r, err
}

type cursor struct {
	StartedAt time.Time `json:"s"`
	Namespace string    `json:"n"`
	Agent     string    `json:"a"`
	ID        string    `json:"i"`
}

// ErrInvalidCursor is returned for cursors that were not issued by ListRuns.
var ErrInvalidCursor = errors.New("invalid cursor")

// ListRuns returns runs of a namespace, most recently started first.
func (s *Store) ListRuns(ctx context.Context, q RunQuery) (RunPage, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, MaxPageSize)
	where := []string{"true"}
	var args []any
	if q.Namespace != "" {
		args = append(args, q.Namespace)
		where = append(where, fmt.Sprintf("namespace = $%d", len(args)))
	}
	if q.Agent != "" {
		args = append(args, q.Agent)
		where = append(where, fmt.Sprintf("agent = $%d", len(args)))
	}
	if q.Revision != "" {
		args = append(args, q.Revision)
		where = append(where, fmt.Sprintf("revision <> '' AND revision = $%d", len(args)))
	}
	for _, o := range []struct {
		link string
		ref  event.RunRef
	}{{"root", q.Root}, {"parent", q.Parent}} {
		if o.ref != (event.RunRef{}) {
			where = append(where, "origin IS NOT NULL")
		}
		for _, f := range []struct{ name, value string }{{"namespace", o.ref.Namespace}, {"agent", o.ref.Agent}, {"run", o.ref.Run}} {
			if f.value != "" {
				args = append(args, f.value)
				where = append(where, fmt.Sprintf("origin->'%s'->>'%s' = $%d", o.link, f.name, len(args)))
			}
		}
	}
	if q.User != (UserQuery{}) {
		where = append(where, "run_user IS NOT NULL")
	}
	for _, f := range []struct{ condition, value string }{
		{"run_user->>'issuer' = $%[1]d", q.User.Issuer},
		{"run_user->>'subject' = $%[1]d", q.User.Subject},
		{"(run_user->>'subject' = $%[1]d OR run_user->>'name' = $%[1]d)", q.User.Any},
	} {
		if f.value != "" {
			args = append(args, f.value)
			where = append(where, fmt.Sprintf(f.condition, len(args)))
		}
	}
	if !q.Since.IsZero() {
		args = append(args, q.Since)
		where = append(where, fmt.Sprintf("started_at >= $%d", len(args)))
	}
	if q.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		var c cursor
		if err != nil || json.Unmarshal(raw, &c) != nil {
			return RunPage{}, ErrInvalidCursor
		}
		args = append(args, c.StartedAt, c.Namespace, c.Agent, c.ID)
		n := len(args)
		where = append(where, fmt.Sprintf("(started_at, namespace, agent, run_id) < ($%d, $%d, $%d, $%d)", n-3, n-2, n-1, n))
	}
	args = append(args, limit+1)
	sql := fmt.Sprintf(`SELECT %s FROM kap_runs WHERE %s
		ORDER BY started_at DESC, namespace DESC, agent DESC, run_id DESC LIMIT $%d`,
		runColumns, strings.Join(where, " AND "), len(args))
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return RunPage{}, err
	}
	runs, err := pgx.CollectRows(rows, scanRun)
	if err != nil {
		return RunPage{}, err
	}
	page := RunPage{Runs: runs}
	if len(runs) > limit {
		page.Runs = runs[:limit]
		last := page.Runs[limit-1]
		raw, _ := json.Marshal(cursor{StartedAt: last.StartedAt, Namespace: last.Namespace, Agent: last.Agent, ID: last.ID})
		page.Next = base64.RawURLEncoding.EncodeToString(raw)
	}
	if page.Runs == nil {
		page.Runs = []Run{}
	}
	return page, nil
}

// GetRun returns a run of an agent, or the run with the ID in the namespace
// if agent is empty.
func (s *Store) GetRun(ctx context.Context, namespace, agent, id string) (*Run, error) {
	// Without an agent, the run is looked up by its ID, which is unique in
	// practice; the most recent of runs that share the ID is returned.
	rows, err := s.pool.Query(ctx, `SELECT `+runColumns+` FROM kap_runs
		WHERE namespace = $1 AND ($2 = '' OR agent = $2) AND run_id = $3
		ORDER BY started_at DESC LIMIT 1`, namespace, agent, id)
	if err != nil {
		return nil, err
	}
	r, err := pgx.CollectExactlyOneRow(rows, scanRun)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// Steps returns up to limit steps of a run in the order they happened.
func (s *Store) Steps(ctx context.Context, r *Run, limit int) ([]event.Step, error) {
	if limit <= 0 || limit > MaxPageSize {
		limit = MaxPageSize
	}
	// The run's time range restricts the query to the partitions that can
	// hold its steps.
	rows, err := s.pool.Query(ctx, `SELECT data FROM kap_steps
		WHERE namespace = $1 AND agent = $2 AND run_id = $3 AND time >= $4 AND time <= $5
		ORDER BY time, id LIMIT $6`,
		r.Namespace, r.Agent, r.ID, r.StartedAt, r.LastStepAt, limit)
	if err != nil {
		return nil, err
	}
	steps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (event.Step, error) {
		var st event.Step
		var data []byte
		if err := row.Scan(&data); err != nil {
			return st, err
		}
		err := json.Unmarshal(data, &st)
		return st, err
	})
	if steps == nil {
		steps = []event.Step{}
	}
	return steps, err
}

func randomID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
