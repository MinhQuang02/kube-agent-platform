package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

type fakeAnomalies struct {
	anomalies []store.Anomaly
	query     store.AnomalyQuery
	err       error
}

func (f *fakeAnomalies) RecordAndDetect(context.Context, []event.Step, store.AnomalyOptions) ([]store.Anomaly, error) {
	return f.anomalies, f.err
}

func (f *fakeAnomalies) GetAnomaly(_ context.Context, ns, id string) (*store.Anomaly, error) {
	for i := range f.anomalies {
		if f.anomalies[i].Namespace == ns && f.anomalies[i].ID == id {
			return &f.anomalies[i], nil
		}
	}
	return nil, store.ErrAnomalyNotFound
}

func (f *fakeAnomalies) ListAnomalies(_ context.Context, q store.AnomalyQuery) (store.AnomalyPage, error) {
	f.query = q
	if q.Cursor == "bad" {
		return store.AnomalyPage{}, store.ErrInvalidCursor
	}
	return store.AnomalyPage{Anomalies: f.anomalies, Next: "more"}, f.err
}

func testAnomalies() *fakeAnomalies {
	return &fakeAnomalies{anomalies: []store.Anomaly{{
		Namespace: "team-a", ID: "an1", Agent: "triage", Run: "run-1", Time: now.Add(-5 * time.Minute),
		Type:   recordsv1alpha1.AnomalyNewAccess,
		Access: &recordsv1alpha1.AnomalousAccess{Kind: "Tool", Target: "tickets/close_all"},
	}, {
		Namespace: "team-a", ID: "an2", Agent: "triage", Run: "run-2", Time: now.Add(-time.Hour),
		Type:   recordsv1alpha1.AnomalyRunOutlier,
		Metric: &recordsv1alpha1.AnomalousMetric{Name: "toolCalls", Value: 60, Threshold: 27, Percentile95: 9, Runs: 214},
	}}}
}

func TestAnomalyDetectorReports(t *testing.T) {
	st := testAnomalies()
	recorder := events.NewFakeRecorder(10)
	d := &AnomalyDetector{Store: st, Reader: fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objects()...).Build(), Recorder: recorder}
	d.RegisterMetrics(prometheus.NewRegistry())
	if err := d.Record(context.Background(), []event.Step{{}}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Warning NewAccess First use of tool tickets/close_all in the agent's recent history (run run-1)",
		"Warning RunOutlier Tool calls: 60, 6.7 times the 95th percentile of the agent's last 214 runs (9) (run run-2)",
	} {
		select {
		case got := <-recorder.Events:
			if got != want {
				t.Errorf("event = %q, want %q", got, want)
			}
		default:
			t.Errorf("no event %q", want)
		}
	}
	for _, typ := range []string{"NewAccess", "RunOutlier"} {
		if got := testutil.ToFloat64(d.anomalies.WithLabelValues("team-a", "triage", typ)); got != 1 {
			t.Errorf("%s count = %v", typ, got)
		}
	}

	// A batch that is not stored fails, so that the sidecar sends it again.
	st.err = errors.New("no database")
	if err := d.Record(context.Background(), []event.Step{{}}); err == nil {
		t.Error("a failed batch was accepted")
	}
}

func TestAnomalyMessages(t *testing.T) {
	metric := func(name string, value, p95 int64) string {
		return anomalyMessage(&store.Anomaly{Metric: &recordsv1alpha1.AnomalousMetric{Name: name, Value: value, Percentile95: p95, Runs: 40}})
	}
	access := func(kind, target string) string {
		return anomalyMessage(&store.Anomaly{Access: &recordsv1alpha1.AnomalousAccess{Kind: kind, Target: target}})
	}
	for got, want := range map[string]string{
		metric("costMicros", 900_000, 110_000): "Cost: $0.90, 8.2 times the 95th percentile of the agent's last 40 runs ($0.11)",
		metric("durationMs", 310_000, 60_000):  "Duration: 5m10s, 5.2 times the 95th percentile of the agent's last 40 runs (1m0s)",
		access("Host", "pastebin.com"):         "First connection to host pastebin.com in the agent's recent history",
		access("Program", "/usr/bin/nc"):       "First execution of program /usr/bin/nc in the agent's recent history",
		access("File", "/etc/shadow"):          "First access to file /etc/shadow in the agent's recent history",
		metric("denials", 7, 0):                "Denials: 7, while the 95th percentile of the agent's last 40 runs is 0",
	} {
		if got != want {
			t.Errorf("message = %q, want %q", got, want)
		}
	}
}

func TestAnomaliesAPI(t *testing.T) {
	st := testAnomalies()
	mux := http.NewServeMux()
	(&RecordsAPI{Users: groupUsers{}, Access: &AccessAuthorizer{Reviews: &rbac{allowed: map[string]bool{
		"alice list anomalies team-a/":    true,
		"alice list anomalies /":          true,
		"alice get anomalies team-a/an1":  true,
		"alice get anomalies team-a/none": true,
	}}}, Anomalies: st, Now: func() time.Time { return now }}).Register(mux)
	ns := p + "/namespaces/team-a/anomalies"

	list := decode[recordsv1alpha1.AnomalyList](t, apiGet(mux, "alice",
		ns+"?labelSelector=kap.dev/agent%3Dtriage&fieldSelector=type%3DNewAccess,run%3Drun-1&since=1h&limit=10"))
	want := store.AnomalyQuery{Namespace: "team-a", Agent: "triage", Run: "run-1", Type: recordsv1alpha1.AnomalyNewAccess,
		Since: now.Add(-time.Hour), Limit: 10}
	if st.query != want {
		t.Errorf("query = %+v, want %+v", st.query, want)
	}
	if len(list.Items) != 2 || list.Continue != "more" || list.Items[0].Name != "an1" || list.Items[0].Labels[recordsv1alpha1.AgentLabel] != "triage" ||
		list.Items[0].Access.Target != "tickets/close_all" || !strings.Contains(list.Items[1].Message, "6.7 times") {
		t.Errorf("list = %+v", list)
	}
	got := decode[recordsv1alpha1.Anomaly](t, apiGet(mux, "alice", ns+"/an1"))
	if got.Kind != "Anomaly" || got.Run != "run-1" || got.Type != recordsv1alpha1.AnomalyNewAccess {
		t.Errorf("anomaly = %+v", got)
	}
	table := decode[metav1.Table](t, apiGet(mux, "alice", p+"/anomalies", "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io"))
	if len(table.Rows) != 2 || table.Rows[0].Cells[2] != "NewAccess" || table.Rows[0].Cells[4] != "5m" {
		t.Errorf("table rows = %+v", table.Rows)
	}

	for path, status := range map[string]int{
		ns + "?fieldSelector=type%3DOther":        http.StatusBadRequest,
		ns + "?fieldSelector=type%21%3DNewAccess": http.StatusBadRequest,
		ns + "?fieldSelector=agent%3Dtriage":      http.StatusBadRequest,
		ns + "?limit=-1":                          http.StatusBadRequest,
		ns + "?since=yesterday":                   http.StatusBadRequest,
		ns + "?continue=bad":                      http.StatusGone,
		ns + "?watch=true":                        http.StatusMethodNotAllowed,
		ns + "/none":                              http.StatusNotFound,
		p + "/namespaces/team-b/anomalies":        http.StatusForbidden,
	} {
		if w := apiGet(mux, "alice", path); w.Code != status {
			t.Errorf("GET %s: status = %d %s, want %d", path, w.Code, w.Body, status)
		}
	}
}
