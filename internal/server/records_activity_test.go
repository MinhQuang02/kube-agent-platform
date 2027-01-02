package server

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

func newActivityAPI(t *testing.T) (*http.ServeMux, *fakeFleet) {
	t.Helper()
	start := now.Truncate(time.Hour)
	fleet := &fakeFleet{intervals: []store.ActivityInterval{
		{Namespace: "team-a", Start: start.Add(-time.Hour), Activity: store.Activity{RunsEnded: 4, Steps: 10, Denials: 1, InputTokens: 600, OutputTokens: 60, CostMicros: 25000}},
		{Namespace: "team-a", Start: start, Activity: store.Activity{Steps: 2}},
	}}
	mux := http.NewServeMux()
	(&RecordsAPI{Users: fakeUsers{}, Fleet: fleet, Now: func() time.Time { return now },
		Access: &AccessAuthorizer{Reviews: &rbac{allowed: map[string]bool{
			"alice list activityintervals /":     true,
			"bob list activityintervals team-a/": true,
		}}}}).Register(mux)
	return mux, fleet
}

func TestListActivity(t *testing.T) {
	mux, fleet := newActivityAPI(t)
	w := apiGet(mux, "bob", p+"/namespaces/team-a/activityintervals?labelSelector=kap.dev/agent%3Dtriage")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	list := decode[recordsv1beta1.ActivityIntervalList](t, w)
	if list.Kind != "ActivityIntervalList" || len(list.Items) != 2 {
		t.Fatalf("list = %+v", list)
	}
	first := list.Items[0]
	if first.Namespace != "team-a" || first.Agent != "triage" || first.Labels["kap.dev/agent"] != "triage" ||
		first.End.Sub(first.Start) != time.Hour || first.Activity.RunsEnded != 4 || first.Activity.CostMicros != 25000 {
		t.Errorf("interval = %+v", first)
	}
	if first.Name == list.Items[1].Name {
		t.Errorf("both intervals are named %s", first.Name)
	}
	want := store.ActivityQuery{Namespace: "team-a", Agent: "triage", Since: now.Add(-24 * time.Hour), Location: time.UTC}
	if fleet.intervalQuery != want {
		t.Errorf("query = %+v, want %+v", fleet.intervalQuery, want)
	}

	table := decode[metav1.Table](t, apiGet(mux, "alice", p+"/activityintervals", "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io"))
	if len(table.Rows) != 2 || table.Rows[0].Cells[5] != "$0.025" {
		t.Errorf("table = %+v", table.Rows)
	}
}

func TestListActivityByDay(t *testing.T) {
	mux, fleet := newActivityAPI(t)
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	// The day on which daylight saving time ends has 25 hours.
	long := time.Date(2026, 10, 25, 0, 0, 0, 0, berlin)
	fleet.intervals = []store.ActivityInterval{{Namespace: "team-a", Start: long.UTC()}}
	w := apiGet(mux, "alice", p+"/activityintervals?interval=Day&timeZone=Europe/Berlin&since=2160h")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	got := decode[recordsv1beta1.ActivityIntervalList](t, w).Items[0]
	if !got.Start.Equal(long) || got.End.Sub(got.Start) != 25*time.Hour {
		t.Errorf("interval from %v to %v, want the whole day", got.Start, got.End)
	}
	if !fleet.intervalQuery.Daily || fleet.intervalQuery.Location.String() != "Europe/Berlin" {
		t.Errorf("query = %+v", fleet.intervalQuery)
	}
}

func TestListActivityErrors(t *testing.T) {
	mux, fleet := newActivityAPI(t)
	for query, want := range map[string]struct {
		code    int
		message string
	}{
		"interval=Week":                    {http.StatusBadRequest, `unknown interval "Week"`},
		"timeZone=Mars/Olympus":            {http.StatusBadRequest, `unknown time zone "Mars/Olympus"`},
		"timeZone=Local":                   {http.StatusBadRequest, `unknown time zone "Local"`},
		"since=yesterday":                  {http.StatusBadRequest, "since must be"},
		"since=8760h":                      {http.StatusBadRequest, "within the last 31 days"},
		"since=9000h&interval=Day":         {http.StatusBadRequest, "within the last 366 days"},
		"since=744h":                       {http.StatusOK, ""},
		"fieldSelector=activity.steps%3D1": {http.StatusBadRequest, "field selectors are not supported"},
		"labelSelector=tier%3Dproduction":  {http.StatusBadRequest, "label"},
		"watch=true":                       {http.StatusMethodNotAllowed, "watching"},
	} {
		w := apiGet(mux, "alice", p+"/activityintervals?"+query)
		if w.Code != want.code || !strings.Contains(w.Body.String(), strings.ReplaceAll(want.message, `"`, `\"`)) {
			t.Errorf("%s: %d %s, want %d with %q", query, w.Code, w.Body, want.code, want.message)
		}
	}
	if w := apiGet(mux, "bob", p+"/activityintervals"); w.Code != http.StatusForbidden {
		t.Errorf("all namespaces without permission: %d", w.Code)
	}
	fleet.err = store.ErrTimeZone
	if w := apiGet(mux, "alice", p+"/activityintervals?timeZone=Europe/Berlin"); w.Code != http.StatusBadRequest {
		t.Errorf("a time zone that the database does not know: %d %s", w.Code, w.Body)
	}
	fleet.err = errors.New("connection refused")
	if w := apiGet(mux, "alice", p+"/activityintervals"); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "refused") {
		t.Errorf("an unavailable database: %d %s", w.Code, w.Body)
	}
	unrecorded := http.NewServeMux()
	(&RecordsAPI{Users: fakeUsers{}, Now: func() time.Time { return now },
		Access: &AccessAuthorizer{Reviews: &rbac{allowed: map[string]bool{"alice list activityintervals /": true}}}}).Register(unrecorded)
	if w := apiGet(unrecorded, "alice", p+"/activityintervals"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("without recording: %d %s", w.Code, w.Body)
	}
}
