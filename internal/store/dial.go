package store

import (
	"net"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// When the node of the database is lost, nothing tells the server that its
// connections are dead. By default, statements wait for an answer until the kernel
// stops to retransmit them, which takes about 15 minutes, although the database may
// run on another node meanwhile.
const (
	connectTimeout = 10 * time.Second
	// pingTimeout limits the check of a connection that was idle.
	pingTimeout = 5 * time.Second
)

// keepAlive detects a lost database while a statement waits for its result.
var keepAlive = net.KeepAliveConfig{Enable: true, Idle: 10 * time.Second, Interval: 5 * time.Second, Count: 2}

// limitLostConnections limits how long the connections of a pool wait for a database
// that is lost. Timeouts in the connection string take precedence.
func limitLostConnections(cfg *pgxpool.Config) {
	if cfg.PingTimeout == 0 {
		cfg.PingTimeout = pingTimeout
	}
	if cfg.ConnConfig.ConnectTimeout == 0 {
		cfg.ConnConfig.ConnectTimeout = connectTimeout
	}
	dialer := &net.Dialer{Timeout: cfg.ConnConfig.ConnectTimeout, KeepAliveConfig: keepAlive, Control: limitUnacknowledged}
	cfg.ConnConfig.DialFunc = dialer.DialContext
}
