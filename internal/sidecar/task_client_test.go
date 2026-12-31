package sidecar

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/task"
)

func TestTaskClient(t *testing.T) {
	calls := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sa-token" || r.URL.Path != task.ServerPath || r.URL.Query().Get("wait") == "" {
			t.Errorf("request = %s %v", r.URL, r.Header)
		}
		calls++
		switch calls {
		case 1:
			w.WriteHeader(http.StatusNoContent)
		case 2:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		case 3:
			_, _ = w.Write([]byte("{}"))
		case 4:
			_ = json.NewEncoder(w).Encode(task.Assignment{Name: "ticket-7", Input: "classify"})
		default:
			<-r.Context().Done()
		}
	}))
	t.Cleanup(srv.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("sa-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	c, err := NewTaskClient(srv.URL+"/", tokenFile, ca, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	got, err := c.Task(ctx)
	if err != nil || *got != (task.Assignment{Name: "ticket-7", Input: "classify"}) || calls != 4 {
		t.Fatalf("Task() = %+v, %v after %d calls", got, err, calls)
	}

	short, cancelShort := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelShort()
	if _, err := c.Task(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
}
