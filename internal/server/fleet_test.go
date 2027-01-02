package server

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

type fakeFleet struct {
	activity  []store.AgentActivity
	intervals []store.ActivityInterval
	queries   []string
	// intervalQuery is the last query for intervals.
	intervalQuery store.ActivityQuery
	err           error
}

func (f *fakeFleet) ActivityIntervals(_ context.Context, q store.ActivityQuery) ([]store.ActivityInterval, error) {
	f.intervalQuery = q
	return f.intervals, f.err
}

func (f *fakeFleet) RecentActivity(_ context.Context, ns, agent string) ([]store.AgentActivity, error) {
	f.queries = append(f.queries, ns+"/"+agent)
	if f.err != nil {
		return nil, f.err
	}
	var out []store.AgentActivity
	for i := range f.activity {
		if a := &f.activity[i]; (ns == "" || a.Namespace == ns) && (agent == "" || a.Agent == agent) {
			out = append(out, *a)
		}
	}
	return out, nil
}

func fleetAgents() []*kapv1beta1.Agent {
	triage := &kapv1beta1.Agent{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "triage", Labels: map[string]string{"tier": "production"},
			Generation: 3, CreationTimestamp: metav1.NewTime(now.Add(-48 * time.Hour))},
		Spec: kapv1beta1.AgentSpec{
			Mode: kapv1beta1.AgentModeService, Owner: "team-support", Description: "Triages tickets.",
			Workload: kapv1beta1.AgentWorkload{Template: &corev1.PodTemplateSpec{}},
			Models: []kapv1beta1.ModelAccess{
				{Provider: "openai", Allow: []string{"gpt-5-mini", "gpt-5*"}},
				{Provider: "anthropic"},
			},
			Tools:  []kapv1beta1.ToolAccess{{Server: "tickets", Allow: []string{"search"}}},
			Egress: &kapv1beta1.EgressSpec{AllowedHosts: []string{"*.example.com"}},
			SLOs:   []kapv1beta1.ServiceLevelObjective{{Name: "availability", Indicator: kapv1beta1.SLIAvailability, Target: "99"}},
		},
		Status: kapv1beta1.AgentStatus{
			Pods:       2,
			Rollout:    &kapv1beta1.RolloutStatus{Phase: kapv1beta1.RolloutAwaitingPromotion},
			Conditions: []metav1.Condition{{Type: kapv1beta1.ConditionReady, Status: metav1.ConditionTrue}},
		},
	}
	billing := &kapv1beta1.Agent{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "billing", CreationTimestamp: metav1.NewTime(now.Add(-time.Hour))},
		Spec: kapv1beta1.AgentSpec{Mode: kapv1beta1.AgentModeTask, Suspend: true,
			Quarantine: &kapv1beta1.QuarantineSpec{Reason: "investigation"}},
	}
	writer := &kapv1beta1.Agent{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-b", Name: "writer", CreationTimestamp: metav1.NewTime(now.Add(-time.Hour))},
		Spec:       kapv1beta1.AgentSpec{Mode: kapv1beta1.AgentModeScheduled, Suspend: true},
	}
	return []*kapv1beta1.Agent{triage, billing, writer}
}

func newFleetAPI(t *testing.T, fleet FleetStore) (*http.ServeMux, *rbac) {
	t.Helper()
	b := fake.NewClientBuilder().WithScheme(testScheme(t))
	for _, a := range fleetAgents() {
		b = b.WithObjects(a)
	}
	access := &rbac{allowed: map[string]bool{
		"alice list agentsummaries team-a/":       true,
		"alice list agentsummaries /":             true,
		"alice get agentsummaries team-a/triage":  true,
		"alice get agentsummaries team-a/missing": true,
		"bob list agentsummaries team-b/":         true,
	}}
	mux := http.NewServeMux()
	api := &RecordsAPI{Users: fakeUsers{}, Access: &AccessAuthorizer{Reviews: access}, Agents: b.Build(),
		Now: func() time.Time { return now }}
	if fleet != nil {
		api.Fleet = fleet
	}
	api.Register(mux)
	return mux, access
}

func testActivity() *fakeFleet {
	return &fakeFleet{activity: []store.AgentActivity{{
		Namespace: "team-a", Agent: "triage", LastStepAt: now.Add(-5 * time.Minute),
		Day:   store.Activity{RunsEnded: 4, Steps: 10, ModelCalls: 6, Denials: 1, InputTokens: 600, OutputTokens: 60, CostMicros: 25000},
		Week:  store.Activity{RunsEnded: 20, Steps: 50, ModelCalls: 30, Denials: 3, CostMicros: 125000},
		Month: store.Activity{RunsEnded: 90, Steps: 200, CostMicros: 600000},
	}}}
}

func TestFleetListSummaries(t *testing.T) {
	fleet := testActivity()
	mux, _ := newFleetAPI(t, fleet)

	w := apiGet(mux, "alice", p+"/agentsummaries")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	list := decode[recordsv1beta1.AgentSummaryList](t, w)
	if list.Kind != "AgentSummaryList" || len(list.Items) != 3 {
		t.Fatalf("list = %+v", list)
	}
	var names []string
	for _, s := range list.Items {
		names = append(names, s.Namespace+"/"+s.Name)
	}
	if got := names[0] + "," + names[1] + "," + names[2]; got != "team-a/billing,team-a/triage,team-b/writer" {
		t.Errorf("order = %s", got)
	}

	triage := list.Items[1]
	if triage.Kind != "AgentSummary" || triage.Owner != "team-support" || triage.Mode != "Service" ||
		triage.Workload != recordsv1beta1.WorkloadManaged || triage.State != recordsv1beta1.StateActive ||
		!triage.Ready || triage.Pods != 2 || triage.Rollout != "AwaitingPromotion" || triage.Generation != 3 || triage.Labels["tier"] != "production" {
		t.Errorf("triage = %+v", triage)
	}
	if got := len(triage.Models); got != 3 || triage.Models[0] != "openai/gpt-5-mini" || triage.Models[2] != "anthropic/*" {
		t.Errorf("models = %v", triage.Models)
	}
	if len(triage.Tools) != 1 || triage.Tools[0] != "tickets/search" || len(triage.Hosts) != 1 || len(triage.SLOs) != 1 {
		t.Errorf("tools = %v, hosts = %v, slos = %v", triage.Tools, triage.Hosts, triage.SLOs)
	}
	if d := triage.Last24Hours; d == nil || d.RunsEnded != 4 || d.CostMicros != 25000 || triage.Last7Days.Steps != 50 ||
		triage.Last30Days.Steps != 200 {
		t.Errorf("activity = %+v, %+v, %+v", triage.Last24Hours, triage.Last7Days, triage.Last30Days)
	}
	if triage.LastActivityTime == nil || !triage.LastActivityTime.Equal(now.Add(-5*time.Minute)) {
		t.Errorf("last activity = %v", triage.LastActivityTime)
	}

	// Agents without recorded steps have empty activity, and quarantine takes
	// precedence over suspension.
	billing := list.Items[0]
	if billing.State != recordsv1beta1.StateQuarantined || billing.Workload != recordsv1beta1.WorkloadAttached ||
		billing.Last24Hours == nil || billing.Last24Hours.Steps != 0 || billing.LastActivityTime != nil {
		t.Errorf("billing = %+v", billing)
	}
	if list.Items[2].State != recordsv1beta1.StateSuspended {
		t.Errorf("writer state = %s", list.Items[2].State)
	}
	if len(fleet.queries) != 1 || fleet.queries[0] != "/" {
		t.Errorf("activity queries = %v", fleet.queries)
	}
}

func TestFleetSelectorsAndPaging(t *testing.T) {
	mux, _ := newFleetAPI(t, testActivity())
	for _, tt := range []struct {
		query string
		want  []string
	}{
		{"labelSelector=tier%3Dproduction", []string{"triage"}},
		{"labelSelector=tier!%3Dproduction", []string{"billing"}},
		{"fieldSelector=metadata.name%3Dbilling", []string{"billing"}},
	} {
		list := decode[recordsv1beta1.AgentSummaryList](t, apiGet(mux, "alice", p+"/namespaces/team-a/agentsummaries?"+tt.query))
		var got []string
		for _, s := range list.Items {
			got = append(got, s.Name)
		}
		if len(got) != len(tt.want) || (len(got) > 0 && got[0] != tt.want[0]) {
			t.Errorf("%s: items = %v, want %v", tt.query, got, tt.want)
		}
	}

	first := decode[recordsv1beta1.AgentSummaryList](t, apiGet(mux, "alice", p+"/agentsummaries?limit=2"))
	if len(first.Items) != 2 || first.Continue == "" {
		t.Fatalf("first page = %d items, continue %q", len(first.Items), first.Continue)
	}
	second := decode[recordsv1beta1.AgentSummaryList](t, apiGet(mux, "alice", p+"/agentsummaries?limit=2&continue="+first.Continue))
	if len(second.Items) != 1 || second.Items[0].Name != "writer" || second.Continue != "" {
		t.Errorf("second page = %+v", second)
	}

	for query, code := range map[string]int{
		"fieldSelector=spec.mode%3DTask": http.StatusBadRequest,
		"labelSelector=%3D%3D":           http.StatusBadRequest,
		"limit=-1":                       http.StatusBadRequest,
		"continue=not-a-token":           http.StatusGone,
		"watch=true":                     http.StatusMethodNotAllowed,
	} {
		if w := apiGet(mux, "alice", p+"/agentsummaries?"+query); w.Code != code {
			t.Errorf("%s: status = %d, want %d: %s", query, w.Code, code, w.Body)
		}
	}
}

func TestFleetGetSummary(t *testing.T) {
	fleet := testActivity()
	mux, _ := newFleetAPI(t, fleet)
	w := apiGet(mux, "alice", p+"/namespaces/team-a/agentsummaries/triage")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	s := decode[recordsv1beta1.AgentSummary](t, w)
	if s.Name != "triage" || s.Last24Hours == nil || s.Last24Hours.Steps != 10 {
		t.Errorf("summary = %+v", s)
	}
	if len(fleet.queries) != 1 || fleet.queries[0] != "team-a/triage" {
		t.Errorf("activity queries = %v", fleet.queries)
	}
	if w := apiGet(mux, "alice", p+"/namespaces/team-a/agentsummaries/missing"); w.Code != http.StatusNotFound {
		t.Errorf("missing agent: status = %d", w.Code)
	}

	table := decode[metav1.Table](t, apiGet(mux, "alice", p+"/namespaces/team-a/agentsummaries/triage",
		"Accept", "application/json;as=Table;v=v1;g=meta.k8s.io"))
	if len(table.ColumnDefinitions) != 10 || len(table.Rows) != 1 {
		t.Fatalf("table = %+v", table)
	}
	cells := table.Rows[0].Cells
	if cells[0] != "triage" || cells[3] != "Active" || cells[5] != float64(4) || cells[7] != "$0.025" || cells[8] != "5m" {
		t.Errorf("cells = %v", cells)
	}
}

func TestFleetWithoutRecording(t *testing.T) {
	mux, _ := newFleetAPI(t, nil)
	list := decode[recordsv1beta1.AgentSummaryList](t, apiGet(mux, "bob", p+"/namespaces/team-b/agentsummaries"))
	if len(list.Items) != 1 || list.Items[0].Last24Hours != nil || list.Items[0].Last7Days != nil {
		t.Errorf("list = %+v", list)
	}
	table := decode[metav1.Table](t, apiGet(mux, "bob", p+"/namespaces/team-b/agentsummaries",
		"Accept", "application/json;as=Table;v=v1;g=meta.k8s.io"))
	if cells := table.Rows[0].Cells; cells[5] != nil || cells[7] != nil || cells[8] != nil {
		t.Errorf("cells without recording = %v", cells)
	}
}

func TestFleetAuthorizationAndFailures(t *testing.T) {
	mux, access := newFleetAPI(t, &fakeFleet{err: errors.New("database is down")})
	for _, tt := range []struct {
		user, path string
		code       int
	}{
		{"", p + "/agentsummaries", http.StatusUnauthorized},
		{"bob", p + "/agentsummaries", http.StatusForbidden},
		{"bob", p + "/namespaces/team-a/agentsummaries/triage", http.StatusForbidden},
		{"alice", p + "/namespaces/team-a/agentsummaries/Not_Valid", http.StatusBadRequest},
		{"alice", p + "/namespaces/team-a/agentsummaries", http.StatusServiceUnavailable},
	} {
		if w := apiGet(mux, tt.user, tt.path); w.Code != tt.code {
			t.Errorf("%s %s: status = %d, want %d: %s", tt.user, tt.path, w.Code, tt.code, w.Body)
		}
	}
	last := access.reviews[len(access.reviews)-1].ResourceAttributes
	if last.Resource != "agentsummaries" || last.Verb != "list" || last.Group != "records.kap.dev" {
		t.Errorf("last review = %+v", last)
	}
}
