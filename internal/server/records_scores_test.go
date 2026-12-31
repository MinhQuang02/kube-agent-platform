package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

type fakeScores struct {
	*fakeRuns
	scored map[string]store.Score
	full   bool
}

func (f *fakeScores) ScoreRun(ctx context.Context, ns, agent, id, name string, s store.Score) (*store.Run, error) {
	run, err := f.GetRun(ctx, ns, agent, id)
	if err != nil {
		return nil, err
	}
	if f.full {
		return nil, store.ErrTooManyScores
	}
	s.Time = now
	f.scored[name] = s
	out := *run
	out.Scores = f.scored
	return &out, nil
}

func TestRecordsScoreRun(t *testing.T) {
	const (
		agentAccount = "system:serviceaccount:team-a:kap-agent-triage"
		podAccount   = "system:serviceaccount:team-a:default"
		judge        = "system:serviceaccount:evals:judge"
	)
	access := &rbac{allowed: map[string]bool{}}
	for _, user := range []string{"alice", judge, agentAccount, podAccount} {
		access.allowed[user+" create runs/scores team-a/run-1"] = true
		access.allowed[user+" create runs/scores team-a/run-9"] = true
	}
	st := &fakeScores{fakeRuns: &fakeRuns{runs: []store.Run{{Namespace: "team-a", Agent: "triage", ID: "run-1"}}}, scored: map[string]store.Score{}}
	scores := &Scores{Store: st}
	reg := prometheus.NewRegistry()
	scores.RegisterMetrics(reg)
	mux := http.NewServeMux()
	(&RecordsAPI{Users: fakeUsers{}, Access: &AccessAuthorizer{Reviews: access}, Scores: scores,
		Agents: fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objects()...).Build()}).Register(mux)

	post := func(user, run, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, p+"/namespaces/team-a/runs/"+run+"/scores", strings.NewReader(body))
		req.Header.Set("X-Test-User", user)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	w := post(judge, "run-1", `{"name":"helpfulness","value":0.75,"comment":"polite","scorer":"someone else"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d %s", w.Code, w.Body)
	}
	if got := decode[recordsv1alpha1.RunScore](t, w); got.Kind != "RunScore" || got.Name != "helpfulness" || got.Value != 0.75 ||
		got.Comment != "polite" || got.Scorer != judge || !got.Time.Equal(now) {
		t.Errorf("score = %+v", got)
	}
	if n := testutil.CollectAndCount(scores.values); n != 1 {
		t.Errorf("metric series = %d, want 1", n)
	}

	for name, tt := range map[string]struct {
		user, run, body string
		status          int
	}{
		"zero is a score":             {"alice", "run-1", `{"name":"accuracy","value":0}`, http.StatusCreated},
		"no value":                    {"alice", "run-1", `{"name":"accuracy"}`, http.StatusUnprocessableEntity},
		"value above 1":               {"alice", "run-1", `{"name":"accuracy","value":4}`, http.StatusUnprocessableEntity},
		"negative value":              {"alice", "run-1", `{"name":"accuracy","value":-0.1}`, http.StatusUnprocessableEntity},
		"invalid name":                {"alice", "run-1", `{"name":"Is it good?","value":1}`, http.StatusUnprocessableEntity},
		"no name":                     {"alice", "run-1", `{"value":1}`, http.StatusUnprocessableEntity},
		"long comment":                {"alice", "run-1", `{"name":"accuracy","value":1,"comment":"` + strings.Repeat("a", maxScoreComment+1) + `"}`, http.StatusUnprocessableEntity},
		"not JSON":                    {"alice", "run-1", `accuracy=1`, http.StatusBadRequest},
		"unknown run":                 {"alice", "run-9", `{"name":"accuracy","value":1}`, http.StatusNotFound},
		"not authorized":              {"bob", "run-1", `{"name":"accuracy","value":1}`, http.StatusForbidden},
		"the agent's service account": {agentAccount, "run-1", `{"name":"accuracy","value":1}`, http.StatusForbidden},
		"another account of its pods": {podAccount, "run-1", `{"name":"accuracy","value":1}`, http.StatusForbidden},
	} {
		if w := post(tt.user, tt.run, tt.body); w.Code != tt.status {
			t.Errorf("%s: status = %d %s, want %d", name, w.Code, w.Body, tt.status)
		}
	}
	if got := st.scored["accuracy"]; got.Value != 0 || got.Scorer != "alice" {
		t.Errorf("accuracy = %+v, want only the valid score", got)
	}
	st.full = true
	if w := post("alice", "run-1", `{"name":"accuracy","value":1}`); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("score beyond the maximum: status = %d", w.Code)
	}
}
