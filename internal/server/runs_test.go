package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// userReviews accepts the tokens it maps to users.
type userReviews struct {
	users map[string]authenticationv1.UserInfo
	calls atomic.Int32
}

func (u *userReviews) Create(_ context.Context, r *authenticationv1.TokenReview, _ metav1.CreateOptions) (*authenticationv1.TokenReview, error) {
	u.calls.Add(1)
	if len(r.Spec.Audiences) != 0 {
		return nil, errors.New("user tokens must be reviewed for the API server's audiences")
	}
	if info, ok := u.users[r.Spec.Token]; ok {
		r.Status = authenticationv1.TokenReviewStatus{Authenticated: true, User: info}
	} else {
		r.Status = authenticationv1.TokenReviewStatus{Error: "invalid token"}
	}
	return r, nil
}

// rbac allows the requests it lists, keyed by user, verb and agent, on the
// agents/runs subresource, or on the subresource it names.
type rbac struct {
	allowed     map[string]bool
	subresource string
	reviews     []authorizationv1.SubjectAccessReviewSpec
	err         error
}

func (a *rbac) Create(_ context.Context, r *authorizationv1.SubjectAccessReview, _ metav1.CreateOptions) (*authorizationv1.SubjectAccessReview, error) {
	if a.err != nil {
		return nil, a.err
	}
	a.reviews = append(a.reviews, r.Spec)
	ra := r.Spec.ResourceAttributes
	sub := a.subresource
	if sub == "" {
		sub = RunsSubresource
	}
	r.Status.Allowed = a.allowed[r.Spec.User+" "+ra.Verb+" "+ra.Namespace+"/"+ra.Name] &&
		ra.Group == "kap.dev" && ra.Resource == "agents" && ra.Subresource == sub
	return r, nil
}

type fakeRuns struct {
	runs  []store.Run
	steps []event.Step
	query store.RunQuery
	err   error
}

func (f *fakeRuns) ListRuns(_ context.Context, q store.RunQuery) (store.RunPage, error) {
	f.query = q
	if f.err != nil {
		return store.RunPage{}, f.err
	}
	if q.Cursor == "bad" {
		return store.RunPage{}, store.ErrInvalidCursor
	}
	return store.RunPage{Runs: f.runs, Next: "next-page"}, nil
}

func (f *fakeRuns) GetRun(_ context.Context, ns, agent, id string) (*store.Run, error) {
	for i := range f.runs {
		if r := &f.runs[i]; r.Namespace == ns && r.Agent == agent && r.ID == id {
			return r, nil
		}
	}
	return nil, store.ErrNotFound
}

func (f *fakeRuns) Steps(_ context.Context, _ *store.Run, limit int) ([]event.Step, error) {
	return f.steps[:min(limit, len(f.steps))], nil
}

func newRunsAPI(t *testing.T) (*http.ServeMux, *userReviews, *rbac, *fakeRuns) {
	t.Helper()
	users := &userReviews{users: map[string]authenticationv1.UserInfo{
		"alice": {Username: "alice", Groups: []string{"team-a"}},
		"bob":   {Username: "bob"},
	}}
	access := &rbac{allowed: map[string]bool{
		"alice list team-a/":      true,
		"alice get team-a/triage": true,
		"bob get team-a/billing":  true,
	}}
	runs := &fakeRuns{
		runs: []store.Run{{Namespace: "team-a", Agent: "triage", ID: "run-1", Steps: 2, CostMicros: 1500, StartedAt: time.Now()}},
		steps: []event.Step{
			{ID: "s1", Kind: event.KindModelCall, RunID: "run-1"},
			{ID: "s2", Kind: event.KindToolCall, RunID: "run-1"},
		},
	}
	mux := http.NewServeMux()
	(&RunsHandler{Users: &UserAuthenticator{Reviews: users}, Access: &AccessAuthorizer{Reviews: access}, Store: runs}).Register(mux)
	return mux, users, access, runs
}

func request(h http.Handler, token, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestRunsAPIListsRuns(t *testing.T) {
	mux, _, access, runs := newRunsAPI(t)
	w := request(mux, "alice", "/v1/namespaces/team-a/runs?agent=triage&limit=10&since=1h&cursor=abc")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d %s", w.Code, w.Body)
	}
	var page store.RunPage
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Runs) != 1 || page.Runs[0].ID != "run-1" || page.Next != "next-page" {
		t.Errorf("page = %+v", page)
	}
	q := runs.query
	if q.Namespace != "team-a" || q.Agent != "triage" || q.Limit != 10 || q.Cursor != "abc" || time.Since(q.Since) < 59*time.Minute {
		t.Errorf("query = %+v", q)
	}
	spec := access.reviews[0]
	if spec.User != "alice" || len(spec.Groups) != 1 || spec.ResourceAttributes.Verb != "list" || spec.ResourceAttributes.Name != "" {
		t.Errorf("access review = %+v %+v", spec, spec.ResourceAttributes)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("responses may be cached")
	}
}

func TestRunsAPIReadsRun(t *testing.T) {
	mux, _, _, _ := newRunsAPI(t)
	w := request(mux, "alice", "/v1/namespaces/team-a/agents/triage/runs/run-1?limit=1")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d %s", w.Code, w.Body)
	}
	var detail RunDetail
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Run.ID != "run-1" || detail.Run.CostMicros != 1500 || len(detail.Steps) != 1 || detail.Steps[0].ID != "s1" {
		t.Errorf("detail = %+v", detail)
	}
	if w := request(mux, "alice", "/v1/namespaces/team-a/agents/triage/runs/missing"); w.Code != http.StatusNotFound {
		t.Errorf("missing run: status = %d", w.Code)
	}
}

func TestRunsAPIAuthorization(t *testing.T) {
	mux, _, _, _ := newRunsAPI(t)
	for _, tt := range []struct {
		token, path string
		status      int
	}{
		{"", "/v1/namespaces/team-a/runs", http.StatusUnauthorized},
		{"forged", "/v1/namespaces/team-a/runs", http.StatusUnauthorized},
		{"bob", "/v1/namespaces/team-a/runs", http.StatusForbidden},
		{"alice", "/v1/namespaces/team-b/runs", http.StatusForbidden},
		// Access is granted per agent.
		{"bob", "/v1/namespaces/team-a/agents/triage/runs/run-1", http.StatusForbidden},
		{"bob", "/v1/namespaces/team-a/agents/billing/runs/run-1", http.StatusNotFound},
		{"alice", "/v1/namespaces/Team_A/runs", http.StatusBadRequest},
		{"alice", "/v1/namespaces/team-a/runs?limit=0", http.StatusBadRequest},
		{"alice", "/v1/namespaces/team-a/runs?limit=5000", http.StatusBadRequest},
		{"alice", "/v1/namespaces/team-a/runs?since=yesterday", http.StatusBadRequest},
		{"alice", "/v1/namespaces/team-a/runs?cursor=bad", http.StatusBadRequest},
	} {
		w := request(mux, tt.token, tt.path)
		if w.Code != tt.status {
			t.Errorf("%s %s: status = %d %s", tt.token, tt.path, w.Code, w.Body)
		}
		if !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
			t.Errorf("%s %s: content type %q", tt.token, tt.path, w.Header().Get("Content-Type"))
		}
	}
}

func TestRunsAPICachesReviews(t *testing.T) {
	mux, users, access, _ := newRunsAPI(t)
	for range 3 {
		if w := request(mux, "alice", "/v1/namespaces/team-a/runs"); w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
	}
	if users.calls.Load() != 1 || len(access.reviews) != 1 {
		t.Errorf("token reviews = %d, access reviews = %d", users.calls.Load(), len(access.reviews))
	}
}

func TestRunsAPIFailures(t *testing.T) {
	mux, _, access, runs := newRunsAPI(t)
	runs.err = errors.New("database down")
	if w := request(mux, "alice", "/v1/namespaces/team-a/runs"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("store failure: status = %d", w.Code)
	}
	access.err = errors.New("api server down")
	if w := request(mux, "alice", "/v1/namespaces/team-a/agents/triage/runs/run-1"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("authorization failure: status = %d", w.Code)
	}

	unconfigured := http.NewServeMux()
	(&RunsHandler{Users: &UserAuthenticator{}, Access: &AccessAuthorizer{}}).Register(unconfigured)
	w := request(unconfigured, "alice", "/v1/namespaces/team-a/runs")
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "not configured") {
		t.Errorf("without a store: %d %s", w.Code, w.Body)
	}
}
