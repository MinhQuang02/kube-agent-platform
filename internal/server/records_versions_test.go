package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
)

const earlier = "/apis/records.kap.dev/v1alpha1"

// Clients of the deprecated version get the same data, named in their version, with a
// warning.
func TestRecordsEarlierVersion(t *testing.T) {
	mux, access, _, _ := newRecordsAPI(t)
	for path, kind := range map[string]string{
		"/namespaces/team-a/runs":                       "RunList",
		"/namespaces/team-a/runs/run-1":                 "Run",
		"/namespaces/team-a/agents/triage/runs/run-1":   "Run",
		"/namespaces/team-a/agents/triage/audit":        "AuditChain",
		"/namespaces/team-a/agents/triage/audit?from=3": "AuditChain",
	} {
		access.apiVersion = ""
		current := apiGet(mux, "alice", p+path)
		access.apiVersion = "v1alpha1"
		old := apiGet(mux, "alice", earlier+path)
		if current.Code != http.StatusOK || old.Code != http.StatusOK {
			t.Fatalf("%s: %d in the current version, %d in the earlier one: %s", path, current.Code, old.Code, old.Body)
		}
		if got := decode[metav1.TypeMeta](t, old); got.APIVersion != "records.kap.dev/v1alpha1" || got.Kind != kind {
			t.Errorf("%s: type = %+v", path, got)
		}
		if got, want := old.Body.String(), strings.ReplaceAll(current.Body.String(), "records.kap.dev/v1beta1", "records.kap.dev/v1alpha1"); got != want {
			t.Errorf("%s differs by more than the version:\n%s\n%s", path, got, want)
		}
		want := `299 - "records.kap.dev/v1alpha1 is deprecated; use records.kap.dev/v1beta1"`
		if got := old.Header().Get("Warning"); got != want {
			t.Errorf("%s: warning = %q, want %q", path, got, want)
		}
		if got := current.Header().Get("Warning"); got != "" {
			t.Errorf("%s: warning %q in the current version", path, got)
		}
	}
}

func TestRecordsEarlierVersionDiscovery(t *testing.T) {
	mux, _, _, _ := newRecordsAPI(t)
	w := apiGet(mux, "", earlier)
	list := decode[metav1.APIResourceList](t, w)
	if list.GroupVersion != "records.kap.dev/v1alpha1" || len(list.APIResources) == 0 {
		t.Errorf("resources = %+v", list)
	}
	if got := w.Header().Get("Warning"); got != "" {
		t.Errorf("discovery warns: %q", got)
	}
	group := decode[metav1.APIGroup](t, apiGet(mux, "", "/apis/records.kap.dev"))
	if len(group.Versions) != 2 || group.Versions[1].Version != "v1alpha1" {
		t.Errorf("versions = %+v, want both", group.Versions)
	}
	if w := apiGet(mux, "alice", "/apis/records.kap.dev/v1/runs"); w.Code != http.StatusNotFound {
		t.Errorf("a version that is not served: %d", w.Code)
	}
}

// Objects may be shared between requests, so a request in the earlier version must not
// change them.
func TestWriteRecordKeepsTheOriginal(t *testing.T) {
	version := recordsv1beta1.GroupVersion.String()
	list := &recordsv1beta1.AgentSummaryList{
		TypeMeta: metav1.TypeMeta{Kind: "AgentSummaryList", APIVersion: version},
		Items:    []recordsv1beta1.AgentSummary{{TypeMeta: metav1.TypeMeta{Kind: "AgentSummary", APIVersion: version}}},
	}
	mux := http.NewServeMux()
	handleRecords(mux, http.MethodGet, "/agentsummaries", func(w http.ResponseWriter, r *http.Request) {
		writeRecord(w, r, http.StatusOK, list)
	})
	var got recordsv1beta1.AgentSummaryList
	if err := json.Unmarshal(apiGet(mux, "", earlier+"/agentsummaries").Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.APIVersion != "records.kap.dev/v1alpha1" || got.Items[0].APIVersion != "records.kap.dev/v1alpha1" {
		t.Errorf("versions = %s and %s", got.APIVersion, got.Items[0].APIVersion)
	}
	if list.APIVersion != version || list.Items[0].APIVersion != version {
		t.Errorf("the original changed to %s and %s", list.APIVersion, list.Items[0].APIVersion)
	}
}
