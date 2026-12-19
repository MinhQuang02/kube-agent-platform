package server

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

type fakeSteps struct {
	steps   []event.Step
	queries []store.StepQuery
	err     error
}

func (f *fakeSteps) ListSteps(_ context.Context, q store.StepQuery) (store.StepPage, error) {
	f.queries = append(f.queries, q)
	if f.err != nil {
		return store.StepPage{}, f.err
	}
	if q.Cursor == "bad" {
		return store.StepPage{}, store.ErrInvalidCursor
	}
	return store.StepPage{Steps: f.steps, Next: "next-page"}, nil
}

func newStepsAPI(t *testing.T, steps *fakeSteps) *http.ServeMux {
	t.Helper()
	access := &rbac{allowed: map[string]bool{
		"alice list steps team-a/":             true,
		"alice list steps /":                   true,
		"bob get agents/steps team-a/billing":  true,
		"carol get agents/steps team-a/triage": true,
	}}
	mux := http.NewServeMux()
	api := &RecordsAPI{Users: fakeUsers{}, Access: &AccessAuthorizer{Reviews: access}, Now: func() time.Time { return now }}
	if steps != nil {
		api.Steps = steps
	}
	api.Register(mux)
	return mux
}

func recordedSteps() []event.Step {
	return []event.Step{
		{ID: "rt-1", Time: now.Add(-time.Minute), Kind: event.KindProcessExec, Namespace: "team-a", Agent: "triage", Pod: "triage-abc",
			Decision: event.Decision{Allowed: true}, Process: &event.Process{Binary: "/usr/bin/curl", Arguments: "https://example.com"}},
		{ID: "s1", Time: now.Add(-2 * time.Minute), Kind: event.KindEgress, Namespace: "team-a", Agent: "triage", RunID: "run-1",
			Host: "example.com", Port: 443, Decision: event.Decision{Source: "Capability"}},
	}
}

func TestListSteps(t *testing.T) {
	steps := &fakeSteps{steps: recordedSteps()}
	mux := newStepsAPI(t, steps)

	w := apiGet(mux, "alice", p+"/namespaces/team-a/steps?labelSelector=kap.dev/agent%3Dtriage"+
		"&fieldSelector=step.kind%3DEgress,step.runID%3Drun-1,step.pod%3Dtriage-abc,step.decision.allowed%3Dfalse&limit=10&since=1h&continue=c")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d %s", w.Code, w.Body)
	}
	list := decode[recordsv1alpha1.StepList](t, w)
	if list.Kind != "StepList" || list.Continue != "next-page" || len(list.Items) != 2 {
		t.Fatalf("list = %+v", list)
	}
	item := list.Items[0]
	if item.Name != "rt-1" || item.Namespace != "team-a" || item.Labels[recordsv1alpha1.AgentLabel] != "triage" ||
		!item.CreationTimestamp.Time.Equal(now.Add(-time.Minute)) || item.Step.Process.Binary != "/usr/bin/curl" {
		t.Errorf("item = %+v", item)
	}
	q := steps.queries[0]
	if q.Namespace != "team-a" || q.Agent != "triage" || q.Kind != "Egress" || q.RunID != "run-1" || q.Pod != "triage-abc" ||
		q.Allowed == nil || *q.Allowed || q.Limit != 10 || q.Cursor != "c" || !q.Since.Equal(now.Add(-time.Hour)) {
		t.Errorf("query = %+v", q)
	}

	// kubectl get lists steps as a table.
	w = apiGet(mux, "alice", p+"/steps", "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	table := decode[metav1.Table](t, w)
	if len(table.Rows) != 2 || len(table.ColumnDefinitions) != 8 {
		t.Fatalf("table = %+v", table)
	}
	want := []any{"rt-1", "triage", "ProcessExec", "/usr/bin/curl https://example.com", "observed", "-", "triage-abc", "60s"}
	for i, cell := range table.Rows[0].Cells {
		if cell != want[i] {
			t.Errorf("cell %d = %v, want %v", i, cell, want[i])
		}
	}
	if cells := table.Rows[1].Cells; cells[3] != "example.com:443" || cells[4] != "denied (Capability)" || cells[5] != "run-1" {
		t.Errorf("egress row = %v", cells)
	}
	if steps.queries[1].Namespace != "" {
		t.Errorf("cluster-wide query = %+v", steps.queries[1])
	}
}

func TestListStepsOfAnAgent(t *testing.T) {
	steps := &fakeSteps{steps: recordedSteps()}
	mux := newStepsAPI(t, steps)
	if w := apiGet(mux, "bob", p+"/namespaces/team-a/agents/billing/steps"); w.Code != http.StatusOK {
		t.Fatalf("status = %d %s", w.Code, w.Body)
	}
	if q := steps.queries[0]; q.Namespace != "team-a" || q.Agent != "billing" {
		t.Errorf("query = %+v", q)
	}
	// A label selector of another agent selects nothing.
	w := apiGet(mux, "bob", p+"/namespaces/team-a/agents/billing/steps?labelSelector=kap.dev/agent%3Dtriage")
	if list := decode[recordsv1alpha1.StepList](t, w); len(list.Items) != 0 || len(steps.queries) != 1 {
		t.Errorf("list = %+v, queries %d", list, len(steps.queries))
	}
	// So does a namespace field selector of another namespace.
	w = apiGet(mux, "alice", p+"/namespaces/team-a/steps?fieldSelector=metadata.namespace%3Dteam-b")
	if list := decode[recordsv1alpha1.StepList](t, w); len(list.Items) != 0 || len(steps.queries) != 1 {
		t.Errorf("list = %+v, queries %d", list, len(steps.queries))
	}
}

func TestListStepsErrors(t *testing.T) {
	steps := &fakeSteps{}
	mux := newStepsAPI(t, steps)
	for _, tt := range []struct {
		user, path string
		want       int
	}{
		{"", p + "/namespaces/team-a/steps", http.StatusUnauthorized},
		{"bob", p + "/namespaces/team-a/steps", http.StatusForbidden},
		{"bob", p + "/namespaces/team-a/agents/triage/steps", http.StatusForbidden},
		{"alice", p + "/namespaces/team-a/steps?watch=true", http.StatusMethodNotAllowed},
		{"alice", p + "/namespaces/team-a/steps?fieldSelector=step.model%3Dgpt", http.StatusBadRequest},
		{"alice", p + "/namespaces/team-a/steps?fieldSelector=step.kind!%3DEgress", http.StatusBadRequest},
		{"alice", p + "/namespaces/team-a/steps?fieldSelector=step.decision.allowed%3Dmaybe", http.StatusBadRequest},
		{"alice", p + "/namespaces/team-a/steps?labelSelector=app%3Dx", http.StatusBadRequest},
		{"alice", p + "/namespaces/team-a/steps?limit=-1", http.StatusBadRequest},
		{"alice", p + "/namespaces/team-a/steps?since=yesterday", http.StatusBadRequest},
		{"alice", p + "/namespaces/team-a/steps?continue=bad", http.StatusGone},
	} {
		if w := apiGet(mux, tt.user, tt.path); w.Code != tt.want {
			t.Errorf("%s %s: status = %d, want %d: %s", tt.user, tt.path, w.Code, tt.want, w.Body)
		}
	}
	steps.err = errors.New("database unavailable")
	if w := apiGet(mux, "alice", p+"/namespaces/team-a/steps"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("store failure: status = %d", w.Code)
	}
	if w := apiGet(newStepsAPI(t, nil), "alice", p+"/namespaces/team-a/steps"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("without recording: status = %d", w.Code)
	}
}
