package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

type fakeAudit struct {
	records []audit.Record
	cps     []audit.Checkpoint
	from    int64
	limit   int
	err     error
}

func (f *fakeAudit) AuditRecords(_ context.Context, _, _ string, from int64, limit int) ([]audit.Record, error) {
	f.from, f.limit = from, limit
	var out []audit.Record
	for _, r := range f.records {
		if r.Seq >= from && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, f.err
}

func (f *fakeAudit) AuditCheckpoints(context.Context, string, string) ([]audit.Checkpoint, error) {
	return f.cps, nil
}

func (f *fakeAudit) RetainedSince(context.Context) (time.Time, error) {
	return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), nil
}

func newAuditAPI(t *testing.T) (*http.ServeMux, *fakeAudit) {
	t.Helper()
	users := &userReviews{users: map[string]authenticationv1.UserInfo{
		"alice": {Username: "alice"},
		"bob":   {Username: "bob"},
	}}
	access := &rbac{subresource: AuditSubresource, allowed: map[string]bool{"alice get team-a/triage": true}}
	fa := &fakeAudit{cps: []audit.Checkpoint{{Namespace: "team-a", Agent: "triage", Seq: 2}}}
	for i := int64(1); i <= 3; i++ {
		fa.records = append(fa.records, audit.Record{Seq: i, Data: json.RawMessage(`{"id":"s"}`)})
	}
	mux := http.NewServeMux()
	(&AuditHandler{Users: &UserAuthenticator{Reviews: users}, Access: &AccessAuthorizer{Reviews: access}, Store: fa}).Register(mux)
	return mux, fa
}

func TestAuditAPIExportsPages(t *testing.T) {
	mux, fa := newAuditAPI(t)
	w := request(mux, "alice", "/v1/namespaces/team-a/agents/triage/audit?limit=2")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	var page AuditExport
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 2 || page.Next != 3 || len(page.Checkpoints) != 1 || page.RetainedSince.IsZero() || fa.limit != 3 {
		t.Fatalf("first page = %+v", page)
	}

	w = request(mux, "alice", "/v1/namespaces/team-a/agents/triage/audit?from=3&limit=2")
	page = AuditExport{}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 1 || page.Next != 0 || page.Checkpoints != nil {
		t.Fatalf("last page = %+v", page)
	}
}

func TestAuditAPIRejects(t *testing.T) {
	mux, fa := newAuditAPI(t)
	for path, want := range map[string]int{
		"/v1/namespaces/team-a/agents/triage/audit?from=-1":    http.StatusBadRequest,
		"/v1/namespaces/team-a/agents/triage/audit?limit=0":    http.StatusBadRequest,
		"/v1/namespaces/team-a/agents/triage/audit?limit=5000": http.StatusBadRequest,
	} {
		if w := request(mux, "alice", path); w.Code != want {
			t.Errorf("%s: status = %d, want %d", path, w.Code, want)
		}
	}
	if w := request(mux, "bob", "/v1/namespaces/team-a/agents/triage/audit"); w.Code != http.StatusForbidden {
		t.Errorf("unauthorized user: status = %d", w.Code)
	}
	if w := request(mux, "", "/v1/namespaces/team-a/agents/triage/audit"); w.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: status = %d", w.Code)
	}
	fa.err = errors.New("connection refused")
	if w := request(mux, "alice", "/v1/namespaces/team-a/agents/triage/audit"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("store failure: status = %d", w.Code)
	}

	unconfigured := http.NewServeMux()
	(&AuditHandler{}).Register(unconfigured)
	if w := request(unconfigured, "alice", "/v1/namespaces/team-a/agents/triage/audit"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("without recording: status = %d", w.Code)
	}
}

type fakeCheckpointStore struct {
	signed []audit.Checkpoint
}

func (f *fakeCheckpointStore) Checkpoint(_ context.Context, sign store.Signer) (int, error) {
	cp := audit.Checkpoint{Namespace: "team-a", Agent: "triage", Seq: 1, Time: time.Now().UTC()}
	sign(&cp)
	f.signed = append(f.signed, cp)
	return 1, nil
}

func TestCheckpointerUsesTheCurrentKey(t *testing.T) {
	c := fake.NewClientBuilder().Build()
	ctx := context.Background()
	keys := &certs.AuditKeys{Client: c, Namespace: "kap-system"}
	first, err := keys.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st := &fakeCheckpointStore{}
	cp := &Checkpointer{Store: st, Reader: c, Namespace: "kap-system", Logger: slog.Default()}
	if _, err := cp.Run(ctx); err != nil {
		t.Fatal(err)
	}

	// Rotate the key: the next round signs with the new one.
	if err := c.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "kap-system", Name: certs.AuditKeySecretName}}); err != nil {
		t.Fatal(err)
	}
	second, err := keys.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if len(st.signed) != 2 || st.signed[0].KeyID != first || st.signed[1].KeyID != second {
		t.Fatalf("signed with %q, %q; keys %s, %s", st.signed[0].KeyID, st.signed[1].KeyID, first, second)
	}

	cm := &corev1.ConfigMap{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "kap-system", Name: certs.AuditPublicKeysConfigMapName}, cm); err != nil {
		t.Fatal(err)
	}
	pubs, err := certs.ParseAuditPublicKeys(cm.Data)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range st.signed {
		if err := s.VerifySignature(pubs); err != nil {
			t.Errorf("checkpoint signed with %s: %v", s.KeyID, err)
		}
	}

	// Without a key, no checkpoint is signed.
	empty := &Checkpointer{Store: st, Reader: fake.NewClientBuilder().Build(), Namespace: "kap-system", Logger: slog.Default()}
	if _, err := empty.Run(ctx); err == nil {
		t.Error("checkpoint without a key")
	}
}
