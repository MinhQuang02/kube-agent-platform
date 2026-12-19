package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

type fakeAccess struct {
	rows  []store.Access
	since []time.Time
	err   error
}

func (f *fakeAccess) AccessSince(_ context.Context, ns, agent string, since time.Time) ([]store.Access, error) {
	f.since = append(f.since, since)
	if f.err != nil {
		return nil, f.err
	}
	var out []store.Access
	for i := range f.rows {
		if r := &f.rows[i]; (ns == "" || r.Namespace == ns) && (agent == "" || r.Agent == agent) {
			out = append(out, *r)
		}
	}
	return out, nil
}

func accessObjects() []client.Object {
	old := metav1.NewTime(now.Add(-30 * 24 * time.Hour))
	return []client.Object{
		&kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "triage", CreationTimestamp: old},
			Spec: kapv1alpha1.AgentSpec{
				Mode:     kapv1alpha1.AgentModeService,
				Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{}},
				Models:   []kapv1alpha1.ModelAccess{{Provider: "openai", Allow: []string{"gpt-5*"}}},
				Tools:    []kapv1alpha1.ToolAccess{{Server: "tickets"}},
				Egress:   &kapv1alpha1.EgressSpec{AllowedHosts: []string{"*.example.com"}},
			},
			Status: kapv1alpha1.AgentStatus{ServiceAccountName: "kap-agent-triage"},
		},
		&kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "billing", CreationTimestamp: old},
			Spec: kapv1alpha1.AgentSpec{
				Mode:     kapv1alpha1.AgentModeTask,
				Workload: kapv1alpha1.AgentWorkload{Selector: &metav1.LabelSelector{}},
				Models:   []kapv1alpha1.ModelAccess{{Provider: "openai", Allow: []string{"o3"}}},
			},
		},
		&kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-b", Name: "writer", CreationTimestamp: old},
			Spec: kapv1alpha1.AgentSpec{Mode: kapv1alpha1.AgentModeScheduled,
				Egress: &kapv1alpha1.EgressSpec{AllowedHosts: []string{"docs.example.com"}}},
		},
		&kapv1alpha1.ModelProvider{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "openai"},
			Spec: kapv1alpha1.ModelProviderSpec{Type: kapv1alpha1.ProviderTypeOpenAI,
				CredentialsRef: &kapv1alpha1.SecretKeyReference{Name: "openai-key", Key: "apiKey"}},
		},
		&kapv1alpha1.ToolServer{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "tickets"},
			Spec:       kapv1alpha1.ToolServerSpec{URL: "http://tickets/mcp"},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "billing-1", Labels: map[string]string{kapv1alpha1.LabelAgent: "billing"}},
			Spec: corev1.PodSpec{ServiceAccountName: "billing", Volumes: []corev1.Volume{
				{Name: "db", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "billing-db"}}},
			}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "billing-0", Labels: map[string]string{kapv1alpha1.LabelAgent: "billing"}},
			Spec: corev1.PodSpec{ServiceAccountName: "old", Volumes: []corev1.Volume{
				{Name: "db", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "old-db"}}},
			}},
			Status: corev1.PodStatus{Phase: corev1.PodSucceeded},
		},
		&rbacv1.Role{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "secrets"},
			Rules:      []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get", "list"}}},
		},
		&rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "triage-secrets"},
			Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: "kap-agent-triage", Namespace: "team-a"}},
			RoleRef:    rbacv1.RoleRef{Kind: "Role", Name: "secrets"},
		},
	}
}

func newAccessAPI(t *testing.T, use AccessStore) (*http.ServeMux, *rbac) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(accessObjects()...).Build()
	access := &rbac{allowed: map[string]bool{
		"alice list agentaccesses /":              true,
		"alice list agentaccesses team-a/":        true,
		"alice get agentaccesses team-a/triage":   true,
		"alice get agentaccesses team-a/missing":  true,
		"bob get agentaccesses team-a/billing":    true,
		"carol list agentaccesses team-b/":        true,
		"carol get agentaccesses team-b/writer":   true,
		"carol list agentsummaries team-b/":       true,
		"carol get agentsummaries team-b/writer":  true,
		"alice get agentaccesses team-a/Bad_Name": true,
	}}
	mux := http.NewServeMux()
	api := &RecordsAPI{Users: fakeUsers{}, Access: &AccessAuthorizer{Reviews: access}, Agents: c,
		AccessPeriod: 7 * 24 * time.Hour, Now: func() time.Time { return now }}
	if use != nil {
		api.AccessUse = use
	}
	api.Register(mux)
	return mux, access
}

func observedUse() *fakeAccess {
	last := now.Add(-time.Hour)
	return &fakeAccess{rows: []store.Access{
		{Namespace: "team-a", Agent: "triage", Kind: store.AccessModel, Target: "openai/gpt-5-mini", Allowed: 10, LastAllowed: &last},
		{Namespace: "team-a", Agent: "triage", Kind: store.AccessHost, Target: "evil.test", Denied: 4, LastDenied: &last},
		{Namespace: "team-b", Agent: "writer", Kind: store.AccessHost, Target: "docs.example.com", Allowed: 2, LastAllowed: &last},
	}}
}

func TestAccessGraphList(t *testing.T) {
	use := observedUse()
	mux, _ := newAccessAPI(t, use)
	w := apiGet(mux, "alice", p+"/agentaccesses")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	list := decode[recordsv1alpha1.AgentAccessList](t, w)
	if list.Kind != "AgentAccessList" || len(list.Items) != 3 || list.Items[0].Name != "billing" || list.Items[2].Name != "writer" {
		t.Fatalf("list = %+v", list)
	}
	// The observation period starts at the beginning of the UTC day.
	wantSince := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	if len(use.since) != 1 || !use.since[0].Equal(wantSince) {
		t.Errorf("observed since = %v", use.since)
	}

	billing, triage := list.Items[0], list.Items[1]
	// Only running pods count: the secret of the completed pod is not listed.
	if len(billing.Secrets) != 1 || billing.Secrets[0].Name != "billing-db" || len(billing.ServiceAccounts) != 1 ||
		billing.ServiceAccounts[0] != "billing" {
		t.Errorf("billing secrets = %+v, accounts = %v", billing.Secrets, billing.ServiceAccounts)
	}
	if triage.ObservedSince == nil || !triage.ObservedSince.Equal(wantSince) {
		t.Errorf("triage observed since = %v", triage.ObservedSince)
	}
	if len(triage.Models) != 1 || triage.Models[0].Allowed != 10 || triage.Tools[0].Grant != "tickets/*" ||
		triage.Tools[0].Endpoint != "http://tickets/mcp" || len(triage.Credentials) != 1 {
		t.Errorf("triage grants = %+v %+v %+v", triage.Models, triage.Tools, triage.Credentials)
	}
	if len(triage.Secrets) != 1 || triage.Secrets[0].Name != "*" || triage.Secrets[0].Namespace != "team-a" {
		t.Errorf("triage secrets = %+v", triage.Secrets)
	}
	types := map[string]int{}
	for _, f := range triage.Findings {
		types[f.Type]++
	}
	// Broad: all tools of tickets and all secrets of team-a. Unused: tools and
	// hosts. Denied: evil.test.
	if types[recordsv1alpha1.FindingBroadGrant] != 2 || types[recordsv1alpha1.FindingUnusedGrant] != 2 ||
		types[recordsv1alpha1.FindingDeniedAccess] != 1 {
		t.Errorf("triage findings = %+v", triage.Findings)
	}

	table := decode[metav1.Table](t, apiGet(mux, "alice", p+"/namespaces/team-a/agentaccesses",
		"Accept", "application/json;as=Table;v=v1;g=meta.k8s.io"))
	if len(table.Rows) != 2 || len(table.ColumnDefinitions) != 10 {
		t.Fatalf("table = %+v", table)
	}
	if cells := table.Rows[1].Cells; cells[0] != "triage" || cells[1] != float64(1) || cells[5] != float64(1) ||
		cells[6] != float64(2) || cells[7] != float64(2) || cells[8] != float64(1) {
		t.Errorf("triage cells = %v", cells)
	}
}

func TestAccessGraphReverseQueries(t *testing.T) {
	mux, _ := newAccessAPI(t, observedUse())
	for selector, want := range map[string][]string{
		"reaches.host=docs.example.com":                    {"team-a/triage", "team-b/writer"},
		"uses.host=docs.example.com":                       {"team-b/writer"},
		"reaches.model=openai/o3":                          {"team-a/billing"},
		"reaches.modelProvider=openai":                     {"team-a/billing", "team-a/triage"},
		"reaches.secret=team-a/billing-db":                 {"team-a/billing", "team-a/triage"},
		"reaches.secret=openai-key":                        {"team-a/billing", "team-a/triage"},
		"reaches.tool=tickets/close":                       {"team-a/triage"},
		"reaches.host!=docs.example.com":                   {"team-a/billing"},
		"metadata.namespace=team-b":                        {"team-b/writer"},
		"uses.model=openai/gpt-5-mini,uses.host=evil.test": {},
	} {
		list := decode[recordsv1alpha1.AgentAccessList](t, apiGet(mux, "alice", p+"/agentaccesses?fieldSelector="+url.QueryEscape(selector)))
		var got []string
		for _, a := range list.Items {
			got = append(got, a.Namespace+"/"+a.Name)
		}
		if len(got) != len(want) {
			t.Errorf("%s: %v, want %v", selector, got, want)
			continue
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%s: %v, want %v", selector, got, want)
				break
			}
		}
	}

	// Pages count the matching graphs only.
	first := decode[recordsv1alpha1.AgentAccessList](t, apiGet(mux, "alice",
		p+"/agentaccesses?limit=1&fieldSelector="+url.QueryEscape("reaches.host=docs.example.com")))
	if len(first.Items) != 1 || first.Items[0].Name != "triage" || first.Continue == "" {
		t.Fatalf("first page = %+v", first)
	}
	second := decode[recordsv1alpha1.AgentAccessList](t, apiGet(mux, "alice",
		p+"/agentaccesses?limit=1&continue="+first.Continue+"&fieldSelector="+url.QueryEscape("reaches.host=docs.example.com")))
	if len(second.Items) != 1 || second.Items[0].Name != "writer" || second.Continue != "" {
		t.Errorf("second page = %+v", second)
	}

	if w := apiGet(mux, "alice", p+"/agentaccesses?fieldSelector=spec.mode%3DTask"); w.Code != http.StatusBadRequest {
		t.Errorf("unsupported field: %d", w.Code)
	}
}

func TestAccessGraphGet(t *testing.T) {
	use := observedUse()
	mux, _ := newAccessAPI(t, use)
	w := apiGet(mux, "alice", p+"/namespaces/team-a/agentaccesses/triage")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	if a := decode[recordsv1alpha1.AgentAccess](t, w); a.Name != "triage" || len(a.Observed) != 2 {
		t.Errorf("access = %+v", a)
	}
	for path, code := range map[string]int{
		"/namespaces/team-a/agentaccesses/missing":  http.StatusNotFound,
		"/namespaces/team-a/agentaccesses/Bad_Name": http.StatusBadRequest,
	} {
		if w := apiGet(mux, "alice", p+path); w.Code != code {
			t.Errorf("%s: %d, want %d", path, w.Code, code)
		}
	}
}

func TestAccessGraphWithoutRecording(t *testing.T) {
	mux, _ := newAccessAPI(t, nil)
	a := decode[recordsv1alpha1.AgentAccess](t, apiGet(mux, "carol", p+"/namespaces/team-b/agentaccesses/writer"))
	if a.ObservedSince != nil || len(a.Observed) != 0 || len(a.Findings) != 0 || len(a.Hosts) != 1 {
		t.Errorf("access = %+v", a)
	}
	table := decode[metav1.Table](t, apiGet(mux, "carol", p+"/namespaces/team-b/agentaccesses",
		"Accept", "application/json;as=Table;v=v1;g=meta.k8s.io"))
	if cells := table.Rows[0].Cells; cells[7] != nil || cells[8] != nil {
		t.Errorf("cells = %v", cells)
	}
}

func TestAccessGraphAuthorizationAndFailures(t *testing.T) {
	mux, _ := newAccessAPI(t, &fakeAccess{err: errors.New("database is down")})
	for _, tt := range []struct {
		user, path string
		code       int
	}{
		{"", p + "/agentaccesses", http.StatusUnauthorized},
		{"bob", p + "/namespaces/team-a/agentaccesses", http.StatusForbidden},
		{"carol", p + "/namespaces/team-a/agentaccesses/triage", http.StatusForbidden},
		{"bob", p + "/namespaces/team-a/agentaccesses/billing", http.StatusServiceUnavailable},
		{"alice", p + "/agentaccesses?watch=true", http.StatusMethodNotAllowed},
	} {
		if w := apiGet(mux, tt.user, tt.path); w.Code != tt.code {
			t.Errorf("%s %s: status = %d, want %d: %s", tt.user, tt.path, w.Code, tt.code, w.Body)
		}
	}
}
