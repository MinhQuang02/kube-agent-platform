package store

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestTimeoutsOfLostConnections(t *testing.T) {
	for _, tt := range []struct {
		name, query   string
		connect, ping time.Duration
	}{
		{"by default", "", connectTimeout, pingTimeout},
		{"of the connection string", "?connect_timeout=3&pool_ping_timeout=2s", 3 * time.Second, 2 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := pgxpool.ParseConfig("postgres://kap@127.0.0.1/kap" + tt.query)
			if err != nil {
				t.Fatal(err)
			}
			limitLostConnections(cfg)
			if cfg.ConnConfig.ConnectTimeout != tt.connect || cfg.PingTimeout != tt.ping {
				t.Errorf("connect timeout = %s, ping timeout = %s", cfg.ConnConfig.ConnectTimeout, cfg.PingTimeout)
			}
		})
	}
}
