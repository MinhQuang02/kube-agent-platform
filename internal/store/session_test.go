package store

import (
	"context"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// openWith opens another store on the schema of s with settings in the connection
// string.
func openWith(t *testing.T, s *Store, settings map[string]string) *Store {
	t.Helper()
	u, err := url.Parse(os.Getenv("KAP_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", s.pool.Config().ConnConfig.RuntimeParams["search_path"])
	for name, value := range settings {
		q.Set(name, value)
	}
	u.RawQuery = q.Encode()
	other, err := Open(t.Context(), Options{URL: u.String()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	return other
}

func TestSessionSettings(t *testing.T) {
	s := testStore(t, nil)
	show := func(s *Store, name string) (value string) {
		if err := s.pool.QueryRow(t.Context(), "SELECT current_setting($1)", name).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	if v := show(s, "idle_in_transaction_session_timeout"); v != "15s" {
		t.Errorf("idle_in_transaction_session_timeout = %s", v)
	}
	if v := show(s, "tcp_keepalives_idle"); v != "60" {
		t.Errorf("tcp_keepalives_idle = %s", v)
	}
	configured := openWith(t, s, map[string]string{"idle_in_transaction_session_timeout": "40s"})
	if v := show(configured, "idle_in_transaction_session_timeout"); v != "40s" {
		t.Errorf("idle_in_transaction_session_timeout = %s, want that of the connection string", v)
	}
}

func TestLocksOfALostServerAreReleased(t *testing.T) {
	s := testStore(t, nil)
	record := func(s *Store, id string) error {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		return s.Record(ctx, []event.Step{{ID: id, Time: time.Now(), Kind: event.KindToolCall, Namespace: "team-a", Agent: "triage",
			Pod: "triage-0", RunID: "run-1", Tool: "search", Decision: event.Decision{Allowed: true}}})
	}
	if err := record(s, "step-1"); err != nil {
		t.Fatal(err)
	}
	// A server is lost after it locked the audit chain of the agent: its connection
	// stays open, and nothing follows.
	lost := openWith(t, s, map[string]string{"idle_in_transaction_session_timeout": "500ms"})
	tx, err := lost.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `SELECT FROM kap_audit_chains WHERE agent = 'triage' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	if err := record(s, "step-2"); err != nil {
		t.Errorf("recording a step after the server was lost: %v", err)
	}
}
