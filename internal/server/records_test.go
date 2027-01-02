package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// fakeUsers authenticates the user named by the X-Test-User header.
type fakeUsers struct{}

func (fakeUsers) Authenticate(r *http.Request) (*User, error) {
	name := r.Header.Get("X-Test-User")
	if name == "" {
		return nil, fmt.Errorf("%w: no user", ErrUnauthenticated)
	}
	return &User{Name: name}, nil
}

// rbac allows the requests it lists, keyed by user, verb, resource, namespace
// and name, in the records.kap.dev API group.
type rbac struct {
	allowed map[string]bool
	// apiVersion is the version of the requests; the preferred one if empty.
	apiVersion string
	reviews    []authorizationv1.SubjectAccessReviewSpec
	err        error
}

// version returns the API version that requests must be authorized for.
func (a *rbac) version() string {
	if a.apiVersion != "" {
		return a.apiVersion
	}
	return recordsv1beta1.GroupVersion.Version
}

func (a *rbac) Create(_ context.Context, r *authorizationv1.SubjectAccessReview, _ metav1.CreateOptions) (*authorizationv1.SubjectAccessReview, error) {
	if a.err != nil {
		return nil, a.err
	}
	a.reviews = append(a.reviews, r.Spec)
	ra := r.Spec.ResourceAttributes
	resource := ra.Resource
	if ra.Subresource != "" {
		resource += "/" + ra.Subresource
	}
	r.Status.Allowed = ra.Group == "records.kap.dev" && ra.Version == a.version() &&
		a.allowed[r.Spec.User+" "+ra.Verb+" "+resource+" "+ra.Namespace+"/"+ra.Name]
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
		if r := &f.runs[i]; r.Namespace == ns && (agent == "" || r.Agent == agent) && r.ID == id {
			return r, nil
		}
	}
	return nil, store.ErrNotFound
}

func (f *fakeRuns) Steps(context.Context, *store.Run, int) ([]event.Step, error) {
	return f.steps, nil
}

type fakeAudit struct {
	records []audit.Record
	cps     []audit.Checkpoint
	limit   int
	err     error
}

func (f *fakeAudit) AuditRecords(_ context.Context, _, _ string, from int64, limit int) ([]audit.Record, error) {
	f.limit = limit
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

var now = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

func newRecordsAPI(t *testing.T) (*http.ServeMux, *rbac, *fakeRuns, *fakeAudit) {
	t.Helper()
	access := &rbac{allowed: map[string]bool{
		"alice list runs team-a/":              true,
		"alice list runs /":                    true,
		"alice get runs team-a/run-1":          true,
		"alice get agents/runs team-a/triage":  true,
		"alice get agents/audit team-a/triage": true,
		"bob get agents/runs team-a/billing":   true,
	}}
	ended := now.Add(-50 * time.Minute)
	runs := &fakeRuns{
		runs: []store.Run{{
			Namespace: "team-a", Agent: "triage", ID: "run-1", Mode: "Service",
			StartedAt: now.Add(-time.Hour), LastStepAt: ended, EndedAt: &ended,
			Steps: 2, ModelCalls: 1, Denials: 1, InputTokens: 100, OutputTokens: 20, CostMicros: 1500,
		}},
		steps: []event.Step{{ID: "s1", Kind: event.KindModelCall, RunID: "run-1"}, {ID: "s2", Kind: event.KindToolCall, RunID: "run-1"}},
	}
	fa := &fakeAudit{cps: []audit.Checkpoint{{Namespace: "team-a", Agent: "triage", Seq: 2}}}
	for i := int64(1); i <= 3; i++ {
		fa.records = append(fa.records, audit.Record{Seq: i, Data: json.RawMessage(`{"id":"s"}`)})
	}
	mux := http.NewServeMux()
	(&RecordsAPI{Users: fakeUsers{}, Access: &AccessAuthorizer{Reviews: access}, Runs: runs, Audit: fa,
		Now: func() time.Time { return now }}).Register(mux)
	return mux, access, runs, fa
}

func apiGet(h http.Handler, user, path string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("decoding %s: %v", w.Body, err)
	}
	return v
}

const p = "/apis/records.kap.dev/v1beta1"

func TestRecordsDiscovery(t *testing.T) {
	mux, _, _, _ := newRecordsAPI(t)
	// Discovery needs no authentication, like the Kubernetes API server's.
	list := decode[metav1.APIResourceList](t, apiGet(mux, "", p))
	if list.GroupVersion != "records.kap.dev/v1beta1" || len(list.APIResources) != 12 || list.APIResources[0].Name != "runs" ||
		list.APIResources[4].Name != "agentsummaries" {
		t.Errorf("resources = %+v", list)
	}
	group := decode[metav1.APIGroup](t, apiGet(mux, "", "/apis/records.kap.dev"))
	if group.PreferredVersion.GroupVersion != "records.kap.dev/v1beta1" {
		t.Errorf("group = %+v", group)
	}
	if w := apiGet(mux, "alice", p+"/unknown"); w.Code != http.StatusNotFound || decode[metav1.Status](t, w).Reason != metav1.StatusReasonNotFound {
		t.Errorf("unknown resource: %d %s", w.Code, w.Body)
	}
	req := httptest.NewRequest(http.MethodDelete, p+"/namespaces/team-a/runs/run-1", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("delete: %d", w.Code)
	}
}

func TestRecordsListRuns(t *testing.T) {
	mux, access, runs, _ := newRecordsAPI(t)
	w := apiGet(mux, "alice", p+"/namespaces/team-a/runs?limit=10&since=1h&continue=abc")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	list := decode[recordsv1beta1.RunList](t, w)
	if list.Kind != "RunList" || list.Continue != "next-page" || len(list.Items) != 1 {
		t.Fatalf("list = %+v", list)
	}
	run := list.Items[0]
	if run.Name != "run-1" || run.Namespace != "team-a" || run.Labels[recordsv1beta1.AgentLabel] != "triage" ||
		run.Summary.CostMicros != 1500 || run.Steps != nil || !run.CreationTimestamp.Equal(&metav1.Time{Time: now.Add(-time.Hour)}) {
		t.Errorf("run = %+v", run)
	}
	q := runs.query
	if q.Namespace != "team-a" || q.Limit != 10 || q.Cursor != "abc" || !q.Since.Equal(now.Add(-time.Hour)) {
		t.Errorf("query = %+v", q)
	}
	if ra := access.reviews[0].ResourceAttributes; ra.Verb != "list" || ra.Resource != "runs" || ra.Subresource != "" {
		t.Errorf("authorization attributes = %+v", ra)
	}

	// All namespaces, filtered by agent with a label selector; kubectl's
	// default page size is capped.
	if w := apiGet(mux, "alice", p+"/runs?labelSelector=kap.dev/agent%3Dtriage&limit=5000"); w.Code != http.StatusOK {
		t.Fatalf("all namespaces: %d %s", w.Code, w.Body)
	}
	if q := runs.query; q.Namespace != "" || q.Agent != "triage" || q.Limit != store.MaxPageSize {
		t.Errorf("all namespaces query = %+v", q)
	}

	// The runs of one agent.
	if w := apiGet(mux, "alice", p+"/namespaces/team-a/agents/triage/runs"); w.Code != http.StatusOK || runs.query.Agent != "triage" {
		t.Errorf("agent runs: %d %+v", w.Code, runs.query)
	}
	if w := apiGet(mux, "alice", p+"/namespaces/team-a/agents/triage/runs?labelSelector=kap.dev/agent%3Dbilling"); len(decode[recordsv1beta1.RunList](t, w).Items) != 0 {
		t.Errorf("conflicting selector: %s", w.Body)
	}
}

func TestRecordsTable(t *testing.T) {
	mux, _, _, _ := newRecordsAPI(t)
	accept := "application/json;as=Table;v=v1;g=meta.k8s.io,application/json;as=Table;v=v1beta1;g=meta.k8s.io,application/json"
	w := apiGet(mux, "alice", p+"/namespaces/team-a/runs", "Accept", accept)
	if !strings.Contains(w.Header().Get("Content-Type"), "as=Table") {
		t.Errorf("content type = %s", w.Header().Get("Content-Type"))
	}
	table := decode[metav1.Table](t, w)
	if table.Kind != "Table" || len(table.Rows) != 1 || table.Continue != "next-page" {
		t.Fatalf("table = %+v", table)
	}
	got := fmt.Sprint(table.Rows[0].Cells)
	if got != "[run-1 triage Ended 2 1 120 $0.0015 10m 60m - - -]" {
		t.Errorf("cells = %s", got)
	}
	var meta metav1.PartialObjectMetadata
	if err := json.Unmarshal(table.Rows[0].Object.Raw, &meta); err != nil || meta.Namespace != "team-a" {
		t.Errorf("row object = %s, %v", table.Rows[0].Object.Raw, err)
	}

	// A single run, as kubectl get <name> requests it.
	w = apiGet(mux, "alice", p+"/namespaces/team-a/runs/run-1", "Accept", accept)
	if table := decode[metav1.Table](t, w); len(table.Rows) != 1 {
		t.Errorf("single run table = %s", w.Body)
	}
}

func TestRecordsGetRun(t *testing.T) {
	mux, access, _, _ := newRecordsAPI(t)
	w := apiGet(mux, "alice", p+"/namespaces/team-a/agents/triage/runs/run-1")
	run := decode[recordsv1beta1.Run](t, w)
	if w.Code != http.StatusOK || run.Kind != "Run" || len(run.Steps) != 2 {
		t.Fatalf("run = %d %+v", w.Code, run)
	}
	if ra := access.reviews[len(access.reviews)-1].ResourceAttributes; ra.Resource != "agents" || ra.Subresource != "runs" || ra.Name != "triage" {
		t.Errorf("authorization attributes = %+v", ra)
	}

	// By run ID, authorized on the run, without steps.
	w = apiGet(mux, "alice", p+"/namespaces/team-a/runs/run-1")
	if run := decode[recordsv1beta1.Run](t, w); w.Code != http.StatusOK || run.Agent != "triage" || run.Steps != nil {
		t.Errorf("run by ID = %d %+v", w.Code, run)
	}

	w = apiGet(mux, "alice", p+"/namespaces/team-a/agents/triage/runs/missing")
	if st := decode[metav1.Status](t, w); w.Code != http.StatusNotFound || st.Reason != metav1.StatusReasonNotFound {
		t.Errorf("missing run: %d %+v", w.Code, st)
	}
}

func TestRecordsAuthorization(t *testing.T) {
	mux, access, _, _ := newRecordsAPI(t)
	for _, tc := range []struct {
		user, path string
		code       int
		message    string
	}{
		{"", p + "/namespaces/team-a/runs", http.StatusUnauthorized, "no user"},
		{"bob", p + "/namespaces/team-a/runs", http.StatusForbidden,
			`runs.records.kap.dev is forbidden: User "bob" cannot list resource "runs" in API group "records.kap.dev" in the namespace "team-a"`},
		{"bob", p + "/runs", http.StatusForbidden, "at the cluster scope"},
		{"bob", p + "/namespaces/team-a/agents/triage/runs/run-1", http.StatusForbidden, `cannot get resource "agents/runs"`},
		{"alice", p + "/namespaces/team-a/agents/billing/audit", http.StatusForbidden, `cannot get resource "agents/audit"`},
		{"alice", p + "/namespaces/Team_A/runs", http.StatusBadRequest, "invalid namespace"},
		{"alice", p + "/namespaces/team-a/agents/Bad_Name/runs", http.StatusBadRequest, "invalid agent name"},
		{"alice", p + "/namespaces/team-a/runs?watch=true", http.StatusMethodNotAllowed, "not supported"},
		{"alice", p + "/namespaces/team-a/runs?labelSelector=app%3Dx", http.StatusBadRequest, "unsupported label selector"},
		{"alice", p + "/namespaces/team-a/runs?fieldSelector=a%3Db", http.StatusBadRequest, "is not supported"},
		{"alice", p + "/namespaces/team-a/runs?limit=-1", http.StatusBadRequest, "limit"},
		{"alice", p + "/namespaces/team-a/runs?since=yesterday", http.StatusBadRequest, "since"},
		{"alice", p + "/namespaces/team-a/runs?continue=bad", http.StatusGone, "continue token"},
	} {
		w := apiGet(mux, tc.user, tc.path)
		st := decode[metav1.Status](t, w)
		if w.Code != tc.code || st.Kind != "Status" || int(st.Code) != tc.code || !strings.Contains(st.Message, tc.message) {
			t.Errorf("%s as %q: %d %+v", tc.path, tc.user, w.Code, st)
		}
	}

	access.err = errors.New("connection refused")
	if w := apiGet(mux, "carol", p+"/namespaces/team-a/runs"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("authorization failure: %d", w.Code)
	}
}

func TestRecordsFailures(t *testing.T) {
	mux, _, runs, fa := newRecordsAPI(t)
	runs.err = errors.New("connection refused")
	if w := apiGet(mux, "alice", p+"/namespaces/team-a/runs"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("store failure: %d", w.Code)
	}
	fa.err = errors.New("connection refused")
	if w := apiGet(mux, "alice", p+"/namespaces/team-a/agents/triage/audit"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("audit store failure: %d", w.Code)
	}

	unconfigured := http.NewServeMux()
	(&RecordsAPI{Users: fakeUsers{}, Access: &AccessAuthorizer{Reviews: &rbac{allowed: map[string]bool{
		"alice list runs team-a/": true, "alice get agents/audit team-a/triage": true,
	}}}}).Register(unconfigured)
	for _, path := range []string{p + "/namespaces/team-a/runs", p + "/namespaces/team-a/agents/triage/audit"} {
		if w := apiGet(unconfigured, "alice", path); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "not configured") {
			t.Errorf("%s without recording: %d %s", path, w.Code, w.Body)
		}
	}
	// Discovery is served without recording, so the API stays available.
	if w := apiGet(unconfigured, "", p); w.Code != http.StatusOK {
		t.Errorf("discovery without recording: %d", w.Code)
	}
}

func TestRecordsAuditChain(t *testing.T) {
	mux, _, _, fa := newRecordsAPI(t)
	w := apiGet(mux, "alice", p+"/namespaces/team-a/agents/triage/audit?limit=2")
	chain := decode[recordsv1beta1.AuditChain](t, w)
	if w.Code != http.StatusOK || chain.Kind != "AuditChain" || chain.Name != "triage" || len(chain.Records) != 2 ||
		chain.Next != 3 || len(chain.Checkpoints) != 1 || chain.RetainedSince.IsZero() || fa.limit != 3 {
		t.Fatalf("first page = %d %+v", w.Code, chain)
	}
	chain = decode[recordsv1beta1.AuditChain](t, apiGet(mux, "alice", p+"/namespaces/team-a/agents/triage/audit?from=3&limit=2"))
	if len(chain.Records) != 1 || chain.Next != 0 || chain.Checkpoints != nil {
		t.Fatalf("last page = %+v", chain)
	}
	for _, q := range []string{"from=-1", "limit=0", "limit=5000"} {
		if w := apiGet(mux, "alice", p+"/namespaces/team-a/agents/triage/audit?"+q); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, w.Code)
		}
	}
}

func TestRecordsSelectRunsByOrigin(t *testing.T) {
	mux, _, runs, _ := newRecordsAPI(t)
	root := event.RunRef{Namespace: "team-a", Agent: "front", Run: "f1"}
	runs.runs[0].Origin = &event.Origin{Parent: event.RunRef{Namespace: "team-c", Agent: "planner", Run: "p1"}, Root: root, Depth: 2}
	w := apiGet(mux, "alice", p+"/runs?fieldSelector="+url.QueryEscape("origin.root.namespace=team-a,origin.root.agent=front,origin.root.run==f1"))
	if w.Code != http.StatusOK || runs.query.Root != root || runs.query.Parent != (event.RunRef{}) {
		t.Fatalf("status = %d, query = %+v", w.Code, runs.query)
	}
	if run := decode[recordsv1beta1.RunList](t, w).Items[0]; run.Origin == nil || run.Origin.Root != root || run.Origin.Depth != 2 {
		t.Errorf("origin = %+v", run.Origin)
	}
	w = apiGet(mux, "alice", p+"/runs?fieldSelector=origin.parent.agent%3Dplanner", "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if cells := decode[metav1.Table](t, w).Rows[0].Cells; runs.query.Parent.Agent != "planner" || cells[len(cells)-3] != "team-c/planner" || cells[len(cells)-1] != "-" {
		t.Errorf("query = %+v, cells = %v", runs.query, cells)
	}
	for _, selector := range []string{"agent=triage", "origin.root.run!=f1", "origin.root.run=", "origin.root.run=a,origin.root.run=b", "origin.depth=1", "bad"} {
		if w := apiGet(mux, "alice", p+"/runs?fieldSelector="+url.QueryEscape(selector)); w.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d", selector, w.Code)
		}
	}
}

func TestRecordsSelectRunsByRevision(t *testing.T) {
	mux, _, runs, _ := newRecordsAPI(t)
	runs.runs[0].Revision, runs.runs[0].Errors, runs.runs[0].ToolErrors = "triage-2", 3, 1
	w := apiGet(mux, "alice", p+"/namespaces/team-a/runs?fieldSelector=revision%3Dtriage-2")
	if w.Code != http.StatusOK || runs.query.Revision != "triage-2" {
		t.Fatalf("status = %d, query = %+v", w.Code, runs.query)
	}
	if run := decode[recordsv1beta1.RunList](t, w).Items[0]; run.Revision != "triage-2" || run.Summary.Errors != 3 || run.Summary.ToolErrors != 1 {
		t.Errorf("run = %+v", run)
	}
	w = apiGet(mux, "alice", p+"/runs", "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if cells := decode[metav1.Table](t, w).Rows[0].Cells; cells[len(cells)-1] != "triage-2" {
		t.Errorf("cells = %v, want the revision last", cells)
	}
}

func TestRecordsSelectRunsByUser(t *testing.T) {
	mux, _, runs, _ := newRecordsAPI(t)
	user := event.User{Issuer: "https://login", Subject: "u-1", Name: "alice@example.com"}
	runs.runs[0].User = &user
	w := apiGet(mux, "alice", p+"/runs?fieldSelector="+url.QueryEscape("user=alice@example.com,user.issuer=https://login,user.subject=u-1"))
	if want := (store.UserQuery{Any: "alice@example.com", Issuer: "https://login", Subject: "u-1"}); w.Code != http.StatusOK || runs.query.User != want {
		t.Fatalf("status = %d, query = %+v", w.Code, runs.query.User)
	}
	if run := decode[recordsv1beta1.RunList](t, w).Items[0]; run.User == nil || *run.User != user {
		t.Errorf("user = %+v", run.User)
	}
	for name, want := range map[string]string{"alice@example.com": "alice@example.com", "": "u-1"} {
		user.Name = name
		w = apiGet(mux, "alice", p+"/runs", "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
		if cells := decode[metav1.Table](t, w).Rows[0].Cells; cells[len(cells)-2] != want {
			t.Errorf("cells = %v, want the user %s", cells, want)
		}
	}
	for _, selector := range []string{"user=", "user!=alice", "user.groups=ops"} {
		if w := apiGet(mux, "alice", p+"/runs?fieldSelector="+url.QueryEscape(selector)); w.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d", selector, w.Code)
		}
	}
}
