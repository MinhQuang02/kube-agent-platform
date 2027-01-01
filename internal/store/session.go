package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// sessionSettings limit for how long a server that was lost, for example with its
// node, affects the others. The database does not notice that the server is gone. By
// default, it keeps the locks of an unfinished transaction for hours, so that no
// other server records steps or leases budgets of the same agents.
var sessionSettings = []struct{ name, value string }{
	// Servers send the statements of a transaction without delay.
	{"idle_in_transaction_session_timeout", "15s"},
	// Connections of lost servers count towards the connection limit.
	{"tcp_keepalives_idle", "60"},
	{"tcp_keepalives_interval", "10"},
	{"tcp_keepalives_count", "3"},
}

// applySessionSettings sets the session settings on a new connection, except for
// those that the connection string, the user or the database sets.
func applySessionSettings(ctx context.Context, conn *pgx.Conn) error {
	var names, values []string
	for _, s := range sessionSettings {
		names, values = append(names, s.name), append(values, s.value)
	}
	if _, err := conn.Exec(ctx, `SELECT set_config(name, value, false)
		FROM unnest($1::text[], $2::text[]) AS wanted (name, value) JOIN pg_settings s USING (name)
		WHERE s.source NOT IN ('client', 'user', 'database', 'database user')`, names, values); err != nil {
		return fmt.Errorf("setting the timeouts of the connection: %w", err)
	}
	return nil
}
