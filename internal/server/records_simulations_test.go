package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

type fakeReplay struct {
	steps  []event.Step
	period store.ReplayPeriod
	query  store.ReplayQuery
	err    error
	// block makes Replay wait until its context ends.
	block bool
}

func (f *fakeReplay) ReplayPeriod(_ context.Context, q store.ReplayQuery) (store.ReplayPeriod, error) {
	f.query = q
	p := f.period
	if p.From.IsZero() {
		p.From = q.Since
	}
	return p, f.err
}

func (f *fakeReplay) Replay(ctx context.Context, _ store.ReplayQuery, _ time.Time, fn func(*event.Step) error) error {
	if f.block {
		<-ctx.Done()
		return ctx.Err()
	}
	for i := range f.steps {
		if err := fn(&f.steps[i]); err != nil {
			return err
		}
	}
	return nil
}

func simulationAPI(t *testing.T, replay *fakeReplay) (*Simulations, func(user, body string) *httptest.ResponseRecorder) {
	t.Helper()
	sims, err := NewSimulations(replay)
	if err != nil {
		t.Fatal(err)
	}
	access := &rbac{allowed: map[string]bool{
		"alice create policysimulations team-a/": true, "alice list steps team-a/": true,
		"bob create policysimulations team-a/": true,
		"carol list steps team-a/":             true,
	}}
	mux := http.NewServeMux()
	(&RecordsAPI{Users: fakeUsers{}, Access: &AccessAuthorizer{Reviews: access}, Simulations: sims, Now: func() time.Time { return now },
		Agents: fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objects()...).Build()}).Register(mux)
	return sims, func(user, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, p+"/namespaces/team-a/policysimulations", strings.NewReader(body))
		req.Header.Set("X-Test-User", user)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
}

const closePolicy = `{"spec":{"policyName":"prod","policy":{"agentSelector":{"matchLabels":{"tier":"prod"}},
	"rules":[{"name":"no-close","action":"Deny","match":{"tools":["tickets/close_*"]}}]}}}`

func TestSimulatePolicy(t *testing.T) {
	step := func(id, tool string) event.Step {
		return event.Step{ID: id, Time: now.Add(-time.Hour), Kind: event.KindToolCall, Namespace: "team-a", Agent: "triage", Mode: "Service",
			RunID: "run-1", Server: "tickets", Tool: tool, Decision: event.Decision{Allowed: true}}
	}
	replay := &fakeReplay{steps: []event.Step{step("s1", "search"), step("s2", "close_ticket")},
		period: store.ReplayPeriod{From: now.Add(-2 * time.Hour), Truncated: true}}
	_, post := simulationAPI(t, replay)

	w := post("alice", closePolicy)
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d %s", w.Code, w.Body)
	}
	got := decode[recordsv1beta1.PolicySimulation](t, w)
	if got.Kind != "PolicySimulation" || got.APIVersion != "records.kap.dev/v1beta1" || got.Namespace != "team-a" || got.Spec.PolicyName != "prod" {
		t.Errorf("object = %+v", got)
	}
	st := got.Status
	if st == nil || st.Evaluated != 2 || st.Denied != 1 || !st.Truncated || !st.From.Equal(now.Add(-2*time.Hour)) || !st.To.Equal(now) {
		t.Fatalf("result = %+v", st)
	}
	if len(st.Examples) != 1 || st.Examples[0].Step != "s2" || st.Examples[0].Target != "tickets/close_ticket" {
		t.Errorf("examples = %+v", st.Examples)
	}
	if q := replay.query; q.Namespace != "team-a" || !slices.Equal(q.Agents, []string{"triage"}) || !q.Since.Equal(now.Add(-24*time.Hour)) ||
		!q.Until.Equal(now) || q.MaxSteps != maxSimulatedSteps {
		t.Errorf("query = %+v", q)
	}

	w = post("alice", strings.Replace(closePolicy, `"spec":{`, `"spec":{"period":"168h","agent":"triage",`, 1))
	if w.Code != http.StatusCreated || !replay.query.Since.Equal(now.Add(-168*time.Hour)) {
		t.Errorf("longer period: status = %d, query = %+v", w.Code, replay.query)
	}

	// Without a selected agent, no steps are read.
	for name, body := range map[string]string{
		"selector": strings.Replace(closePolicy, `"tier":"prod"`, `"tier":"test"`, 1),
		"agent":    strings.Replace(closePolicy, `"spec":{`, `"spec":{"agent":"billing",`, 1),
	} {
		replay.query = store.ReplayQuery{}
		w := post("alice", body)
		if st := decode[recordsv1beta1.PolicySimulation](t, w).Status; w.Code != http.StatusCreated || st.Evaluated != 0 || len(st.Agents) != 0 || replay.query.Namespace != "" {
			t.Errorf("%s: status = %d, result = %+v, query = %+v", name, w.Code, st, replay.query)
		}
	}
}

func TestSimulatePolicyRejects(t *testing.T) {
	_, post := simulationAPI(t, &fakeReplay{})
	rules := func(rules string) string { return `{"spec":{"policy":{"rules":` + rules + `}}}` }
	for name, tt := range map[string]struct {
		user, body string
		status     int
		message    string
	}{
		"steps may not be listed":       {"bob", closePolicy, http.StatusForbidden, "steps"},
		"simulations may not be made":   {"carol", closePolicy, http.StatusForbidden, "policysimulations"},
		"not JSON":                      {"alice", "rules: []", http.StatusBadRequest, ""},
		"misspelled field":              {"alice", rules(`[{"name":"a","action":"Deny","match":{"tool":["x/*"]}}]`), http.StatusBadRequest, `unknown field "spec.policy.rules[0].match.tool"`},
		"field with another case":       {"alice", rules(`[{"name":"a","action":"Deny","match":{"Tools":["x/*"]}}]`), http.StatusBadRequest, "unknown field"},
		"other namespace":               {"alice", `{"metadata":{"namespace":"team-b"},"spec":{}}`, http.StatusBadRequest, "namespace"},
		"no rules":                      {"alice", rules(`[]`), http.StatusUnprocessableEntity, "between 1 and 128"},
		"unknown action":                {"alice", rules(`[{"name":"a","action":"deny"}]`), http.StatusUnprocessableEntity, `unknown action "deny"`},
		"unknown operation":             {"alice", rules(`[{"name":"a","action":"Deny","match":{"operations":["Call"]}}]`), http.StatusUnprocessableEntity, `unknown operation "Call"`},
		"duplicate rule":                {"alice", rules(`[{"name":"a","action":"Deny"},{"name":"a","action":"Deny"}]`), http.StatusUnprocessableEntity, "not unique"},
		"invalid condition":             {"alice", rules(`[{"name":"a","action":"Deny","when":"request.tool.name =="}]`), http.StatusUnprocessableEntity, "(a).when"},
		"approval of other operations":  {"alice", rules(`[{"name":"a","action":"RequireApproval"}]`), http.StatusUnprocessableEntity, "tool calls only"},
		"negative period":               {"alice", strings.Replace(closePolicy, `"spec":{`, `"spec":{"period":"-1h",`, 1), http.StatusUnprocessableEntity, "period"},
		"period that is not a duration": {"alice", strings.Replace(closePolicy, `"spec":{`, `"spec":{"period":"a week",`, 1), http.StatusBadRequest, ""},
	} {
		if w := post(tt.user, tt.body); w.Code != tt.status || !strings.Contains(w.Body.String(), strings.ReplaceAll(tt.message, `"`, `\"`)) {
			t.Errorf("%s: status = %d %s, want %d and %q", name, w.Code, w.Body, tt.status, tt.message)
		}
	}
}

func TestSimulatePolicyUnavailable(t *testing.T) {
	replay := &fakeReplay{err: errors.New("connection refused by 10.0.0.1")}
	sims, post := simulationAPI(t, replay)
	if w := post("alice", closePolicy); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "10.0.0.1") {
		t.Errorf("store failure: status = %d %s", w.Code, w.Body)
	}

	replay.err, replay.block = nil, true
	sims.timeout = 20 * time.Millisecond
	if w := post("alice", closePolicy); w.Code != http.StatusGatewayTimeout || !strings.Contains(w.Body.String(), "shorter period") {
		t.Errorf("slow store: status = %d %s", w.Code, w.Body)
	}

	replay.block = false
	sims.slots <- struct{}{}
	if w := post("alice", closePolicy); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Errorf("concurrent simulation: status = %d %s", w.Code, w.Body)
	}
	<-sims.slots
	if w := post("alice", closePolicy); w.Code != http.StatusCreated {
		t.Errorf("afterwards: status = %d %s", w.Code, w.Body)
	}

	mux := http.NewServeMux()
	(&RecordsAPI{Users: fakeUsers{}, Access: &AccessAuthorizer{Reviews: &rbac{allowed: map[string]bool{
		"alice create policysimulations team-a/": true, "alice list steps team-a/": true}}}}).Register(mux)
	req := httptest.NewRequest(http.MethodPost, p+"/namespaces/team-a/policysimulations", strings.NewReader(closePolicy))
	req.Header.Set("X-Test-User", "alice")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var status struct{ Message string }
	if _ = json.Unmarshal(w.Body.Bytes(), &status); w.Code != http.StatusServiceUnavailable || !strings.Contains(status.Message, "not configured") {
		t.Errorf("without recording: status = %d %s", w.Code, w.Body)
	}
}
