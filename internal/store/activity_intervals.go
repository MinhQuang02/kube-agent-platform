package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrTimeZone reports a time zone that the database does not know.
var ErrTimeZone = errors.New("unknown time zone")

// ActivityQuery selects the activity to divide into intervals.
type ActivityQuery struct {
	// Namespace and Agent select the steps; all if empty.
	Namespace string
	Agent     string
	// Since excludes the intervals that start at this time or before.
	Since time.Time
	// Daily selects days in the time zone Location instead of hours.
	Daily    bool
	Location *time.Location
}

// ActivityInterval totals the steps of a namespace in an hour or a day.
type ActivityInterval struct {
	Namespace string
	Start     time.Time
	Activity
}

// ActivityIntervals returns the activity in each interval, the earliest first. Intervals
// without activity are left out.
func (s *Store) ActivityIntervals(ctx context.Context, q ActivityQuery) ([]ActivityInterval, error) {
	unit, zone := "hour", "UTC"
	if q.Daily {
		unit = "day"
		if q.Location != nil {
			zone = q.Location.String()
		}
	}
	sums := ""
	for c := range strings.SplitSeq(activityColumns, ", ") {
		sums += ", sum(" + c + ")::bigint"
	}
	rows, err := s.pool.Query(ctx, `SELECT namespace, date_trunc($1, hour, $2) AS start`+sums+`
		FROM kap_agent_hourly
		WHERE hour > $3 AND date_trunc($1, hour, $2) > $3 AND ($4 = '' OR namespace = $4) AND ($5 = '' OR agent = $5)
		GROUP BY namespace, start
		ORDER BY start, namespace`, unit, zone, q.Since, q.Namespace, q.Agent)
	if err != nil {
		return nil, timeZoneError(err)
	}
	intervals, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ActivityInterval, error) {
		var i ActivityInterval
		err := row.Scan(&i.Namespace, &i.Start, &i.RunsEnded, &i.Steps, &i.ModelCalls, &i.ToolCalls, &i.AgentCalls, &i.Egress,
			&i.Denials, &i.InputTokens, &i.OutputTokens, &i.CostMicros)
		return i, err
	})
	return intervals, timeZoneError(err)
}

func timeZoneError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "22023" && strings.Contains(pgErr.Message, "time zone") {
		return ErrTimeZone
	}
	return err
}
