package sidecar

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/approval"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

func newApprovalServer(t *testing.T, h http.HandlerFunc) *ApprovalClient {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sa-token" {
			http.Error(w, "unauthenticated", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("sa-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := NewApprovalClient(srv.URL, tokenFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func writeStatus(w http.ResponseWriter, code int, st approval.Status) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(st)
}

func TestApprovalClient(t *testing.T) {
	var got []string
	c := newApprovalServer(t, func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.Method == http.MethodPost && r.URL.Path == approval.Path:
			var req approval.Request
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Tool != "refund" || len(req.Rules) != 1 {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			writeStatus(w, http.StatusOK, approval.Status{ID: "ap-1", State: recordsv1alpha1.ApprovalPending})
		case r.URL.Path == approval.Path+"/ap-1":
			writeStatus(w, http.StatusOK, approval.Status{ID: "ap-1", State: recordsv1alpha1.ApprovalApproved, Reviewer: "alice"})
		case r.URL.Path == approval.Path+"/ap-1/use":
			writeStatus(w, http.StatusOK, approval.Status{ID: "ap-1", State: recordsv1alpha1.ApprovalApproved, Used: true})
		case r.URL.Path == approval.Path+"/ap-2/use":
			writeStatus(w, http.StatusConflict, approval.Status{ID: "ap-2", State: recordsv1alpha1.ApprovalExpired})
		case r.URL.Path == approval.Path+"/ap-1/cancel":
			var body approval.CancelRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			writeStatus(w, http.StatusOK, approval.Status{ID: "ap-1", State: recordsv1alpha1.ApprovalCanceled, Reason: body.Reason})
		default:
			http.Error(w, "approval not found", http.StatusNotFound)
		}
	})
	ctx := context.Background()

	st, err := c.Request(ctx, approval.Request{ToolServer: "payments", Tool: "refund", Rules: []policy.RuleRef{{Policy: "ns/p", Rule: "r"}}})
	if err != nil || st.ID != "ap-1" || st.State != recordsv1alpha1.ApprovalPending {
		t.Fatalf("Request() = %+v, %v", st, err)
	}
	if st, err := c.Wait(ctx, "ap-1", 25*time.Second); err != nil || st.State != recordsv1alpha1.ApprovalApproved || st.Reviewer != "alice" {
		t.Fatalf("Wait() = %+v, %v", st, err)
	}
	if st, err := c.Use(ctx, "ap-1"); err != nil || !st.Used {
		t.Fatalf("Use() = %+v, %v", st, err)
	}
	if st, err := c.Use(ctx, "ap-2"); err == nil || st.State != recordsv1alpha1.ApprovalExpired || !strings.Contains(err.Error(), "Expired") {
		t.Fatalf("Use() of an expired approval = %+v, %v", st, err)
	}
	if err := c.Cancel(ctx, "ap-1", "run stopped"); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	if _, err := c.Wait(ctx, "missing", time.Second); err == nil || !strings.Contains(err.Error(), "approval not found") {
		t.Errorf("Wait() of a missing approval error = %v", err)
	}
	if got[1] != "GET "+approval.Path+"/ap-1?wait=25s" {
		t.Errorf("wait request = %q", got[1])
	}
}

func TestApprovalClientRejectsInvalidResponses(t *testing.T) {
	c := newApprovalServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	if _, err := c.Request(context.Background(), approval.Request{}); err == nil {
		t.Error("a response without an approval was accepted")
	}
}
