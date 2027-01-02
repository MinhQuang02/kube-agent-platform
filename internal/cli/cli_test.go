package cli

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

const records = "/apis/records.kap.dev/v1beta1"

var started = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

// fakeAPI serves the parts of the Kubernetes API and the records API that
// the plugin uses.
type fakeAPI struct {
	t       *testing.T
	mu      sync.Mutex
	queries []string
	patches []string
	chain   []audit.Record
	cps     []audit.Checkpoint
	pubPEM  string
	deny    bool
	// delegated are the runs that descend from run-1; namespaced refuses to
	// list them in all namespaces.
	delegated  []recordsv1beta1.Run
	namespaced bool
	// agent and revisions are served by the kap.dev API.
	agent     *kapv1beta1.Agent
	revisions []kapv1beta1.AgentRevision
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(pub)
	f := &fakeAPI{t: t, pubPEM: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))}
	var prev audit.Hash
	for i := int64(1); i <= 3; i++ {
		data, _ := json.Marshal(event.Step{ID: fmt.Sprintf("s%d", i), Kind: event.KindModelCall, RunID: "run-1"})
		hash, err := audit.RecordHash(prev, i, data)
		if err != nil {
			t.Fatal(err)
		}
		f.chain = append(f.chain, audit.Record{Seq: i, PrevHash: prev, Hash: hash, StepTime: started, Data: data})
		prev = hash
	}
	cp := audit.Checkpoint{Namespace: "team-a", Agent: "triage", Seq: 3, Hash: prev, Time: started.Add(time.Minute)}
	cp.Sign(key)
	f.cps = []audit.Checkpoint{cp}
	return f
}

// changeAgent changes the served agent. Requests that a command gave up on may
// still be served.
func (f *fakeAPI) changeAgent(change func(*kapv1beta1.Agent)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agent = f.agent.DeepCopy()
	change(f.agent)
}

func (f *fakeAPI) currentAgent() *kapv1beta1.Agent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.agent
}

func run1() recordsv1beta1.Run {
	ended := started.Add(1500 * time.Millisecond)
	return recordsv1beta1.Run{
		TypeMeta:   metav1.TypeMeta{Kind: "Run", APIVersion: "records.kap.dev/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: "run-1", Namespace: "team-a"},
		Agent:      "triage", Mode: "Service", StartedAt: started, LastStepAt: ended, EndedAt: &ended,
		Summary: recordsv1beta1.RunSummary{Steps: 2, ModelCalls: 1, ToolCalls: 1, Denials: 1, InputTokens: 900, OutputTokens: 100, CostMicros: 3155},
	}
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.queries = append(f.queries, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	f.mu.Unlock()
	if f.deny {
		writeTestJSON(w, http.StatusForbidden, metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
			Status: metav1.StatusFailure, Reason: metav1.StatusReasonForbidden, Code: 403,
			Message: `runs.records.kap.dev is forbidden: User "bob" cannot list resource "runs"`})
		return
	}
	q := r.URL.Query()
	if sel := q.Get("fieldSelector"); strings.HasPrefix(sel, "origin.root.") {
		if f.namespaced && !strings.Contains(r.URL.Path, "/namespaces/") {
			writeTestJSON(w, http.StatusForbidden, metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
				Status: metav1.StatusFailure, Reason: metav1.StatusReasonForbidden, Code: 403})
			return
		}
		if sel != "origin.root.namespace=team-a,origin.root.agent=triage,origin.root.run=run-1" {
			f.t.Errorf("field selector = %s", sel)
		}
		writeTestJSON(w, http.StatusOK, recordsv1beta1.RunList{Items: f.delegated})
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET " + records + "/namespaces/team-a/runs", "GET " + records + "/runs":
		list := recordsv1beta1.RunList{TypeMeta: metav1.TypeMeta{Kind: "RunList", APIVersion: "records.kap.dev/v1beta1"}}
		if q.Get("continue") == "" {
			list.Items, list.Continue = []recordsv1beta1.Run{run1()}, "page-2"
		} else {
			second := run1()
			second.Name, second.Agent, second.EndedAt = "run-2", "billing", nil
			list.Items = []recordsv1beta1.Run{second}
		}
		writeTestJSON(w, http.StatusOK, list)
	case "GET " + records + "/namespaces/team-a/runs/run-1":
		writeTestJSON(w, http.StatusOK, run1())
	case "GET " + records + "/namespaces/team-a/steps", "GET " + records + "/steps", "GET " + records + "/namespaces/team-a/agents/triage/steps":
		list := recordsv1beta1.StepList{TypeMeta: metav1.TypeMeta{Kind: "StepList", APIVersion: "records.kap.dev/v1beta1"}}
		denied := event.Step{ID: "s2", Time: started.Add(time.Second), Kind: event.KindToolCall, Namespace: "team-a", Agent: "triage",
			RunID: "run-1", Server: "tickets", Tool: "close_ticket",
			Decision: event.Decision{Source: policy.SourcePolicy, Policy: "ticket-safety", Rule: "no-bulk-close"}}
		exec := event.Step{ID: "rt-1", Time: started, Kind: event.KindProcessExec, Namespace: "team-a", Agent: "triage",
			Pod: "triage-abc", Decision: event.Decision{Allowed: true}, Process: &event.Process{Binary: "/usr/bin/git", Arguments: "clone repo"}}
		list.Items = []recordsv1beta1.Step{{Step: denied}, {Step: exec}}
		writeTestJSON(w, http.StatusOK, list)
	case "GET " + records + "/namespaces/team-a/agents/triage/runs/run-1":
		run := run1()
		run.Steps = []event.Step{
			{Time: started, Kind: event.KindModelCall, Provider: "openai", Model: "gpt-4.1-mini", StatusCode: 200, DurationMS: 830,
				Usage: &event.Usage{InputTokens: 900, OutputTokens: 100, CostMicros: 3155}, Decision: event.Decision{Allowed: true}},
			{Time: started.Add(time.Second), Kind: event.KindToolCall, Server: "tickets", Tool: "close_ticket",
				Decision: event.Decision{Source: policy.SourcePolicy, Policy: "ticket-safety", Rule: "no-bulk-close", Reason: "bulk close requires review"}},
			{Time: started.Add(2 * time.Second), Kind: event.KindToolCall, Server: "tickets", Tool: "reopen_ticket", Decision: event.Decision{Allowed: true},
				Approval: &event.Approval{ID: "ap-1", State: "Approved", Reviewer: "alice", WaitMS: 95000}},
		}
		writeTestJSON(w, http.StatusOK, run)
	case "POST " + records + "/namespaces/team-a/runs/run-1/scores":
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.patches = append(f.patches, r.Header.Get("Content-Type")+" "+string(body))
		f.mu.Unlock()
		writeTestJSON(w, http.StatusCreated, json.RawMessage(body))
	case "GET /apis/kap.dev/v1beta1/namespaces/team-a/agentpolicies/guardrails":
		writeTestJSON(w, http.StatusOK, kapv1beta1.AgentPolicy{
			TypeMeta:   metav1.TypeMeta{Kind: "AgentPolicy", APIVersion: "kap.dev/v1beta1"},
			ObjectMeta: metav1.ObjectMeta{Name: "guardrails", Namespace: "team-a"},
			Spec:       kapv1beta1.AgentPolicySpec{Rules: []kapv1beta1.PolicyRule{{Name: "from-the-cluster", Action: kapv1beta1.RuleActionDeny}}},
		})
	case "POST " + records + "/namespaces/team-a/policysimulations":
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.patches = append(f.patches, r.Header.Get("Content-Type")+" "+string(body))
		f.mu.Unlock()
		writeTestJSON(w, http.StatusCreated, recordsv1beta1.PolicySimulation{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a"}, Status: testSimulation()})
	case "GET " + records + "/namespaces/team-a/approvals", "GET " + records + "/approvals":
		writeTestJSON(w, http.StatusOK, recordsv1beta1.ApprovalList{
			TypeMeta: metav1.TypeMeta{Kind: "ApprovalList", APIVersion: "records.kap.dev/v1beta1"},
			Items:    []recordsv1beta1.Approval{testApproval(recordsv1beta1.ApprovalPending)},
		})
	case "GET " + records + "/namespaces/team-a/anomalies", "GET " + records + "/anomalies":
		writeTestJSON(w, http.StatusOK, recordsv1beta1.AnomalyList{Items: []recordsv1beta1.Anomaly{{
			ObjectMeta: metav1.ObjectMeta{Name: "an-1", Namespace: "team-a", CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour))},
			Agent:      "triage", Run: "run-1", Type: recordsv1beta1.AnomalyNewAccess, Message: "First use of tool tickets/close_all in the agent's recent history",
		}}})
	case "GET " + records + "/namespaces/team-a/activityintervals", "GET " + records + "/activityintervals":
		writeTestJSON(w, http.StatusOK, recordsv1beta1.ActivityIntervalList{Items: []recordsv1beta1.ActivityInterval{
			{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a"}, Start: started, Activity: recordsv1beta1.Activity{
				RunsEnded: 4, Steps: 31, Denials: 2, InputTokens: 900, OutputTokens: 100, CostMicros: 1_250_000}},
			{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a"}, Start: started.Add(2 * time.Hour), Activity: recordsv1beta1.Activity{
				RunsEnded: 1, Steps: 9, InputTokens: 50, CostMicros: 30_000}},
		}})
	case "GET " + records + "/namespaces/team-a/approvals/ap-1":
		writeTestJSON(w, http.StatusOK, testApproval(recordsv1beta1.ApprovalPending))
	case "PUT " + records + "/namespaces/team-a/approvals/ap-1/approval":
		var body recordsv1beta1.Approval
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.patches = append(f.patches, r.Header.Get("Content-Type")+" "+string(body.Status.State)+" "+body.Status.Reason)
		f.mu.Unlock()
		decided := testApproval(body.Status.State)
		decided.Status.Reviewer, decided.Status.Reason = "alice", body.Status.Reason
		writeTestJSON(w, http.StatusOK, decided)
	case "PUT " + records + "/namespaces/team-a/approvals/ap-2/approval":
		writeTestJSON(w, http.StatusConflict, metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
			Status: metav1.StatusFailure, Reason: metav1.StatusReasonConflict, Code: 409,
			Message: `approvals.records.kap.dev "ap-2" is Expired and can no longer be decided`})
	case "GET " + records + "/namespaces/team-a/agents/triage/audit":
		page := recordsv1beta1.AuditChain{
			TypeMeta:   metav1.TypeMeta{Kind: "AuditChain", APIVersion: "records.kap.dev/v1beta1"},
			ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: "team-a"},
		}
		switch {
		case len(f.chain) == 0:
		case q.Get("from") == "":
			page.Records, page.Checkpoints, page.Next = f.chain[:2], f.cps, 3
		default:
			page.Records = f.chain[2:]
		}
		writeTestJSON(w, http.StatusOK, page)
	case "GET /api/v1/namespaces/kap-system/configmaps/" + certs.AuditPublicKeysConfigMapName:
		writeTestJSON(w, http.StatusOK, corev1.ConfigMap{
			TypeMeta:   metav1.TypeMeta{Kind: "ConfigMap", APIVersion: "v1"},
			ObjectMeta: metav1.ObjectMeta{Name: certs.AuditPublicKeysConfigMapName, Namespace: "kap-system"},
			Data:       map[string]string{"key.pem": f.pubPEM},
		})
	case "GET /apis/kap.dev/v1beta1/namespaces/team-a/agents/triage":
		writeTestJSON(w, http.StatusOK, f.currentAgent())
	case "GET /apis/kap.dev/v1beta1/namespaces/team-a/agentrevisions":
		writeTestJSON(w, http.StatusOK, kapv1beta1.AgentRevisionList{
			TypeMeta: metav1.TypeMeta{Kind: "AgentRevisionList", APIVersion: "kap.dev/v1beta1"}, Items: f.revisions})
	case "PATCH /apis/kap.dev/v1beta1/namespaces/team-a/agents/triage":
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.patches = append(f.patches, r.Header.Get("Content-Type")+" "+string(body))
		f.mu.Unlock()
		agent := kapv1beta1.Agent{TypeMeta: metav1.TypeMeta{Kind: "Agent", APIVersion: "kap.dev/v1beta1"},
			ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: "team-a"}}
		writeTestJSON(w, http.StatusOK, agent)
	default:
		writeTestJSON(w, http.StatusNotFound, metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
			Status: metav1.StatusFailure, Reason: metav1.StatusReasonNotFound, Code: 404, Message: "not found: " + r.URL.Path})
	}
}

func testSimulation() *recordsv1beta1.PolicySimulationStatus {
	triage := recordsv1beta1.SimulationCounts{Evaluated: 30, Denied: 3, Allowed: 1, Undetermined: 5}
	total := triage
	total.Evaluated = 40
	return &recordsv1beta1.PolicySimulationStatus{
		From: started.Add(-7 * 24 * time.Hour), To: started, Truncated: true, SimulationCounts: total,
		Rules:  []recordsv1beta1.SimulatedRule{{Name: "large", Action: kapv1beta1.RuleActionDeny, Matched: 4, Failed: 1, Undetermined: 5}},
		Agents: []recordsv1beta1.SimulatedAgent{{Name: "billing", SimulationCounts: recordsv1beta1.SimulationCounts{Evaluated: 10}}, {Name: "triage", SimulationCounts: triage}},
		Examples: []recordsv1beta1.SimulatedRequest{{Outcome: recordsv1beta1.SimulatedDenied, Rule: "large", Step: "s1", Time: started.Add(-2 * time.Hour),
			Agent: "triage", RunID: "run-1", Kind: event.KindToolCall, Target: "shop/refund"}},
	}
}

func testApproval(state recordsv1beta1.ApprovalState) recordsv1beta1.Approval {
	return recordsv1beta1.Approval{
		TypeMeta:   metav1.TypeMeta{Kind: "Approval", APIVersion: "records.kap.dev/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: "ap-1", Namespace: "team-a", CreationTimestamp: metav1.NewTime(started)},
		Spec: recordsv1beta1.ApprovalSpec{Agent: "triage", Run: "run-1", ToolServer: "tickets", Tool: "close_ticket",
			Arguments: json.RawMessage(`{"ticket":"T-9","bulk":true}`), Timeout: metav1.Duration{Duration: 30 * time.Minute},
			Rules: []recordsv1beta1.ApprovalRule{{Policy: "ticket-safety", Rule: "review-closes", Message: "Closing needs review.",
				Reviewers: []kapv1beta1.Reviewer{{Kind: kapv1beta1.ReviewerKindGroup, Name: "support-leads"}}}}},
		Status: recordsv1beta1.ApprovalStatus{State: state, ExpiresAt: metav1.NewTime(started.Add(30 * time.Minute))},
	}
}

func writeTestJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// setup starts the fake API and returns a function that runs the plugin
// against it.
func setup(t *testing.T) (*fakeAPI, func(args ...string) (int, string, string)) {
	t.Helper()
	api := newFakeAPI(t)
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	cfg := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: %s
users:
- name: test
  user:
    token: test-token
contexts:
- name: test
  context:
    cluster: test
    user: test
    namespace: team-a
current-context: test
`, srv.URL)
	if err := os.WriteFile(kubeconfig, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return api, func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := Execute(append(args, "--kubeconfig", kubeconfig), &out, &errOut)
		return code, out.String(), errOut.String()
	}
}

func TestListRuns(t *testing.T) {
	api, kap := setup(t)
	code, out, errOut := kap("runs", "--agent", "triage", "--since", "1h")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"NAME", "COST", "run-1", "triage", "Ended", "$0.003155", "1.5s", "run-2", "Running"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if q := api.queries[0]; !strings.Contains(q, "labelSelector=kap.dev%2Fagent%3Dtriage") || !strings.Contains(q, "since=1h") || !strings.Contains(q, "limit=50") {
		t.Errorf("query = %s", q)
	}
	if len(api.queries) != 2 || !strings.Contains(api.queries[1], "continue=page-2") {
		t.Errorf("pages were not followed: %v", api.queries)
	}

	_, out, _ = kap("runs", "-A", "--limit", "1", "-o", "json")
	var list recordsv1beta1.RunList
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list.Items) != 1 || list.Continue != "page-2" {
		t.Errorf("limited JSON list = %s, %v", out, err)
	}
	if q := api.queries[len(api.queries)-1]; !strings.HasPrefix(q, "GET "+records+"/runs?") || !strings.Contains(q, "limit=1") {
		t.Errorf("all-namespaces query = %s", q)
	}
	if _, out, _ := kap("runs", "-A"); !strings.HasPrefix(out, "NAMESPACE") {
		t.Errorf("all-namespaces table lacks the namespace column:\n%s", out)
	}
}

func TestShowRun(t *testing.T) {
	api, kap := setup(t)
	code, out, errOut := kap("runs", "show", "run-1")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{
		"Agent:     team-a/triage (Service)", "1 model call, 1 tool call, 0 egress connections", "Cost:      $0.003155",
		"+0.000s  ModelCall  openai/gpt-4.1-mini", "900/100 tokens, $0.003155, HTTP 200, 0.830s",
		"+1.000s  ToolCall   tickets/close_ticket", "denied (Policy ticket-safety/no-bulk-close)", "bulk close requires review",
		"tickets/reopen_ticket", "approved", "approval ap-1 approved by alice after 1m35s",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	// The agent was looked up by run ID first.
	if !strings.Contains(api.queries[0], records+"/namespaces/team-a/runs/run-1") {
		t.Errorf("queries = %v", api.queries)
	}

	_, out, _ = kap("runs", "show", "run-1", "--agent", "triage", "-o", "yaml")
	if !strings.Contains(out, "kind: Run") || !strings.Contains(out, "tool: close_ticket") {
		t.Errorf("YAML output:\n%s", out)
	}
	if code, _, errOut := kap("runs", "show", "missing"); code != 1 || !strings.Contains(errOut, "not found") {
		t.Errorf("missing run: exit %d: %s", code, errOut)
	}
}

func TestControlCommands(t *testing.T) {
	api, kap := setup(t)
	for _, tc := range []struct {
		args  []string
		out   string
		patch string
	}{
		{[]string{"runs", "stop", "run-1", "--reason", "loop"}, "run run-1 of agent team-a/triage stopped",
			`{"metadata":{"annotations":{"stop.kap.dev/run-1":"loop"}}}`},
		{[]string{"suspend", "triage"}, "agent team-a/triage suspended", `{"spec":{"suspend":true}}`},
		{[]string{"resume", "triage"}, "agent team-a/triage resumed", `{"spec":{"suspend":null}}`},
		{[]string{"quarantine", "triage", "--reason", "exfiltration"}, "agent team-a/triage quarantined",
			`{"spec":{"quarantine":{"reason":"exfiltration"}}}`},
		{[]string{"release", "triage"}, "agent team-a/triage released from quarantine", `{"spec":{"quarantine":null}}`},
	} {
		code, out, errOut := kap(tc.args...)
		if code != 0 || strings.TrimSpace(out) != tc.out {
			t.Errorf("%v: exit %d, %q, %s", tc.args, code, out, errOut)
			continue
		}
		last := api.patches[len(api.patches)-1]
		if last != "application/merge-patch+json "+tc.patch {
			t.Errorf("%v: patch = %s", tc.args, last)
		}
	}
	if code, _, errOut := kap("runs", "stop", "run/1", "--agent", "triage"); code != 1 || !strings.Contains(errOut, "cannot be stopped") {
		t.Errorf("invalid run ID: exit %d: %s", code, errOut)
	}
}

func TestAuditCommands(t *testing.T) {
	api, kap := setup(t)
	code, out, errOut := kap("audit", "verify", "triage")
	if code != 0 || !strings.Contains(out, "Audit chain of team-a/triage: verified") ||
		!strings.Contains(out, "1 to 3 (3 records)") || !strings.Contains(out, "latest attests record 3") {
		t.Fatalf("verify: exit %d:\n%s%s", code, out, errOut)
	}

	dir := t.TempDir()
	export := filepath.Join(dir, "triage.json")
	if code, out, errOut := kap("audit", "export", "triage", "-f", export); code != 0 || !strings.Contains(out, "exported 3 records") {
		t.Fatalf("export: exit %d: %s%s", code, out, errOut)
	}
	keys := filepath.Join(dir, "keys.pem")
	if err := os.WriteFile(keys, []byte(api.pubPEM), 0o600); err != nil {
		t.Fatal(err)
	}
	// An export verifies offline with keys kept outside the cluster.
	before := len(api.queries)
	if code, out, errOut := kap("audit", "verify", "-f", export, "--keys", keys); code != 0 || !strings.Contains(out, "verified") {
		t.Errorf("offline verify: exit %d: %s%s", code, out, errOut)
	}
	if len(api.queries) != before {
		t.Errorf("offline verification contacted the cluster: %v", api.queries[before:])
	}

	// A modified export fails.
	data, _ := os.ReadFile(export)
	tampered := strings.Replace(string(data), `"s2"`, `"s9"`, 1)
	if err := os.WriteFile(export, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ = kap("audit", "verify", "-f", export, "--keys", keys, "-o", "json")
	var report audit.Report
	if code != 1 || json.Unmarshal([]byte(out), &report) != nil || report.OK() {
		t.Errorf("tampered export: exit %d:\n%s", code, out)
	}

	// Records after the latest checkpoint are counted, and an empty chain is
	// not reported as verified.
	api.cps = nil
	if code, out, errOut := kap("audit", "verify", "triage"); code != 0 || !strings.Contains(out, "3 of the latest records") {
		t.Errorf("without checkpoints: exit %d:\n%s%s", code, out, errOut)
	}
	api.chain = nil
	if code, out, errOut := kap("audit", "verify", "triage"); code != 0 ||
		!strings.Contains(out, "team-a/triage: nothing to verify") || strings.Contains(out, "verified") {
		t.Errorf("empty chain: exit %d:\n%s%s", code, out, errOut)
	}

	if code, _, errOut := kap("audit", "verify"); code != 1 || !strings.Contains(errOut, "name an agent or an export") {
		t.Errorf("no target: exit %d: %s", code, errOut)
	}
}

func TestErrorsAndVersion(t *testing.T) {
	api, kap := setup(t)
	api.deny = true
	code, _, errOut := kap("runs")
	if code != 1 || !strings.Contains(errOut, `User "bob" cannot list resource "runs"`) {
		t.Errorf("forbidden: exit %d: %s", code, errOut)
	}
	if code, out, _ := kap("version"); code != 0 || !strings.HasPrefix(out, "kubectl-kap dev") {
		t.Errorf("version: exit %d: %s", code, out)
	}
	if code, _, errOut := kap("runs", "-o", "xml"); code != 1 || errOut == "" {
		t.Errorf("forbidden before output: exit %d", code)
	}
}

func TestPrintRunWithRuntimeEvents(t *testing.T) {
	started := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	proc := &event.Process{Container: "agent", Binary: "/usr/bin/curl", Arguments: "-sS " + strings.Repeat("x", 100), PID: 42,
		UID: 1000, Parent: "/bin/sh"}
	r := &recordsv1beta1.Run{
		ObjectMeta: metav1.ObjectMeta{Name: "pod-uid", Namespace: "team-a"},
		Agent:      "builder", Mode: "Task", StartedAt: started, LastStepAt: started.Add(3 * time.Second),
		Summary: recordsv1beta1.RunSummary{Steps: 1, RuntimeEvents: 3},
		Steps: []event.Step{
			{Time: started, Kind: event.KindProcessExec, Process: proc, Decision: event.Decision{Allowed: true}},
			{Time: started.Add(time.Second), Kind: event.KindNetworkConnect, Host: "2001:db8::1", Port: 443, Process: proc,
				Decision: event.Decision{Allowed: true}},
			{Time: started.Add(2 * time.Second), Kind: event.KindFileAccess, Path: "/var/run/secrets/app/key",
				Operation: event.FileRead, Process: proc, Decision: event.Decision{Allowed: true}},
		},
	}
	var out strings.Builder
	printRun(&out, r, started.Add(time.Minute))
	for _, want := range []string{
		"Runtime events:  3",
		"ProcessExec     /usr/bin/curl -sS xxx",
		"…  observed  container agent, pid 42, uid 1000, parent /bin/sh",
		"NetworkConnect  [2001:db8::1]:443",
		"by /usr/bin/curl, container agent",
		"FileAccess      /var/run/secrets/app/key",
		"read, by /usr/bin/curl",
		"Showing 3 of 4 steps.",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestListSteps(t *testing.T) {
	api, kap := setup(t)
	code, out, errOut := kap("steps", "--denied", "--kind", "ToolCall", "--run", "run-1", "--pod", "triage-abc", "--since", "1h")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{
		"AGENT    KIND          TARGET                    DECISION                                      RUN",
		"triage   ToolCall      tickets/close_ticket      denied (Policy ticket-safety/no-bulk-close)   run-1",
		"triage   ProcessExec   /usr/bin/git clone repo   observed                                      -",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	query := api.queries[0]
	for _, want := range []string{records + "/namespaces/team-a/steps?", "step.decision.allowed%3Dfalse", "step.kind%3DToolCall",
		"step.runID%3Drun-1", "step.pod%3Dtriage-abc", "since=1h", "limit=50"} {
		if !strings.Contains(query, want) {
			t.Errorf("query %s lacks %s", query, want)
		}
	}

	if code, _, errOut := kap("steps", "--agent", "triage"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if q := api.queries[1]; !strings.Contains(q, records+"/namespaces/team-a/agents/triage/steps?") {
		t.Errorf("agent query = %s", q)
	}
	_, out, _ = kap("steps", "-A", "--agent", "triage", "-o", "json")
	if q := api.queries[2]; !strings.Contains(q, records+"/steps?") || !strings.Contains(q, "labelSelector=kap.dev%2Fagent%3Dtriage") {
		t.Errorf("cluster query = %s", q)
	}
	if !strings.Contains(out, `"kind": "StepList"`) {
		t.Errorf("JSON output:\n%s", out)
	}
}

func TestApprovalCommands(t *testing.T) {
	api, kap := setup(t)
	code, out, errOut := kap("approvals", "--agent", "triage")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"NAME", "EXPIRES", "ap-1", "triage", "tickets/close_ticket", "Pending"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if q := api.queries[0]; !strings.Contains(q, "fieldSelector=status.state%3DPending") || !strings.Contains(q, "labelSelector=kap.dev%2Fagent%3Dtriage") {
		t.Errorf("query = %s", q)
	}
	if _, _, _ = kap("approvals", "-A", "--state", "all"); strings.Contains(api.queries[len(api.queries)-1], "fieldSelector") ||
		!strings.HasPrefix(api.queries[len(api.queries)-1], "GET "+records+"/approvals?") {
		t.Errorf("query of all states = %s", api.queries[len(api.queries)-1])
	}
	if code, _, errOut := kap("approvals", "--state", "Waiting"); code != 1 || !strings.Contains(errOut, "unknown state") {
		t.Errorf("unknown state: exit %d: %s", code, errOut)
	}

	_, out, _ = kap("approvals", "show", "ap-1")
	for _, want := range []string{"Approval:   ap-1", "Tool:       tickets/close_ticket", "State:      Pending",
		"ticket-safety/review-closes: Closing needs review.", "reviewers: group support-leads", `"ticket": "T-9"`} {
		if !strings.Contains(out, want) {
			t.Errorf("show output lacks %q:\n%s", want, out)
		}
	}

	code, out, errOut = kap("approve", "ap-1", "--reason", "checked")
	if code != 0 || !strings.Contains(out, "approval ap-1 of team-a/triage (tool call tickets/close_ticket) approved") {
		t.Fatalf("approve: exit %d: %s %s", code, out, errOut)
	}
	if _, out, _ = kap("deny", "ap-1", "--reason", "not now", "-o", "json"); !strings.Contains(out, `"state": "Denied"`) {
		t.Errorf("deny JSON output:\n%s", out)
	}
	if len(api.patches) != 2 || api.patches[0] != "application/json Approved checked" || api.patches[1] != "application/json Denied not now" {
		t.Errorf("decisions = %q", api.patches)
	}
	if code, _, errOut := kap("approve", "ap-2"); code != 1 || !strings.Contains(errOut, "can no longer be decided") {
		t.Errorf("conflict: exit %d: %s", code, errOut)
	}
}

func TestAnomaliesCommand(t *testing.T) {
	api, kap := setup(t)
	code, out, errOut := kap("anomalies", "--agent", "triage", "--type", "NewAccess", "--run", "run-1", "--since", "24h")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"AGE", "MESSAGE", "triage", "NewAccess", "run-1", "First use of tool tickets/close_all"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	for _, want := range []string{"fieldSelector=type%3DNewAccess%2Crun%3Drun-1", "labelSelector=kap.dev%2Fagent%3Dtriage", "since=24h", "limit=50"} {
		if q := api.queries[0]; !strings.Contains(q, want) {
			t.Errorf("query %s lacks %s", q, want)
		}
	}
	if _, out, _ = kap("anomalies", "-A"); !strings.Contains(out, "NAMESPACE") || !strings.Contains(out, "team-a") {
		t.Errorf("output of all namespaces:\n%s", out)
	}
	if code, _, errOut := kap("anomalies", "--type", "Other"); code != 1 || !strings.Contains(errOut, "unknown type") {
		t.Errorf("unknown type: exit %d: %s", code, errOut)
	}
}

func TestActivityCommand(t *testing.T) {
	api, kap := setup(t)
	code, out, errOut := kap("activity", "--agent", "triage")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	want := `START                  RUNS   STEPS   DENIALS   TOKENS   COST
2026-12-19 10:00 UTC   4      31      2         1000     $1.25
2026-12-19 12:00 UTC   1      9       0         50       $0.03
TOTAL                  5      40      2         1050     $1.28
`
	if out != want {
		t.Errorf("output =\n%s\nwant\n%s", out, want)
	}
	for _, want := range []string{"interval=Hour", "labelSelector=kap.dev%2Fagent%3Dtriage", "since=24h0m0s", "timeZone=UTC"} {
		if q := api.queries[0]; !strings.Contains(q, want) {
			t.Errorf("query %s lacks %s", q, want)
		}
	}

	// Longer periods are divided into days.
	_, out, _ = kap("activity", "-A", "--since", "720h", "--time-zone", "Europe/Berlin")
	if !strings.Contains(out, "NAMESPACE") || !strings.Contains(out, "team-a      2026-12-19 ") || strings.Contains(out, "10:00") {
		t.Errorf("output of all namespaces:\n%s", out)
	}
	if q := api.queries[len(api.queries)-1]; !strings.Contains(q, "interval=Day") || !strings.Contains(q, "timeZone=Europe%2FBerlin") {
		t.Errorf("query of a month = %s", q)
	}
	if code, _, errOut := kap("activity", "--interval", "week"); code != 1 || !strings.Contains(errOut, `unknown interval "week"`) {
		t.Errorf("unknown interval: exit %d: %s", code, errOut)
	}
}

func delegatedRun(namespace, agent, id string, parent event.RunRef, depth int) recordsv1beta1.Run {
	r := run1()
	r.Namespace, r.Agent, r.Name = namespace, agent, id
	r.StartedAt = started.Add(time.Duration(depth) * time.Second)
	r.Origin = &event.Origin{Parent: parent, Root: event.RunRef{Namespace: "team-a", Agent: "triage", Run: "run-1"}, Depth: depth}
	return r
}

func TestRunTree(t *testing.T) {
	api, kap := setup(t)
	root := event.RunRef{Namespace: "team-a", Agent: "triage", Run: "run-1"}
	planner := event.RunRef{Namespace: "team-b", Agent: "planner", Run: "p1"}
	api.delegated = []recordsv1beta1.Run{
		delegatedRun("team-b", "researcher", "r1", planner, 2),
		delegatedRun("team-a", "writer", "w1", root, 3),
		delegatedRun("team-b", "planner", "p1", root, 1),
	}
	code, out, errOut := kap("runs", "tree", "run-1")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	lines := strings.Split(out, "\n")
	for i, want := range []string{"AGENT", "team-a/triage ", "├─ team-b/planner ", "│  └─ team-b/researcher ", "└─ team-a/writer "} {
		if !strings.HasPrefix(lines[i], want) {
			t.Errorf("line %d = %q, want prefix %q", i, lines[i], want)
		}
	}
	if !strings.Contains(out, "Total: 4 runs, ") || strings.Contains(out, "may be missing") {
		t.Errorf("output:\n%s", out)
	}

	// Runs that cannot be read are shown by reference.
	api.namespaced, api.delegated = true, []recordsv1beta1.Run{delegatedRun("team-a", "writer", "w1", planner, 2)}
	_, out, _ = kap("runs", "tree", "run-1")
	for _, want := range []string{"└─ team-b/planner ", "Not readable", "   └─ team-a/writer ", "Total: 2 runs", "outside the team-a namespace may be missing"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	_, out, _ = kap("runs", "tree", "run-1", "-o", "json")
	var list recordsv1beta1.RunList
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list.Items) != 2 {
		t.Errorf("JSON = %s, %v", out, err)
	}
}

func TestPrintDelegatedRun(t *testing.T) {
	r := delegatedRun("team-b", "researcher", "r1", event.RunRef{Namespace: "team-b", Agent: "planner", Run: "p1"}, 2)
	r.Summary.AgentCalls = 1
	r.Steps = []event.Step{{Time: r.StartedAt, Kind: event.KindAgentCall, Peer: "team-c/writer", TaskState: "completed", PeerRun: "w9",
		Decision: event.Decision{Allowed: true}}}
	var out bytes.Buffer
	printRun(&out, &r, started.Add(time.Minute))
	for _, want := range []string{"team-b/planner, run p1", "team-a/triage, run run-1, 2 calls up", "1 agent call,", "team-c/writer", "task completed, run w9"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestRunsOfRevisions(t *testing.T) {
	api, kap := setup(t)
	if code, _, errOut := kap("runs", "--agent", "triage", "--revision", "triage-2", "--user", "alice"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if q := api.queries[0]; !strings.Contains(q, "fieldSelector="+url.QueryEscape("user=alice,revision=triage-2")) {
		t.Errorf("query = %s", q)
	}
	run := run1()
	run.Revision, run.Summary.Errors, run.Summary.ToolErrors = "triage-2", 2, 1
	var out strings.Builder
	printRun(&out, &run, started)
	for _, want := range []string{"Revision:", "triage-2", "2 failed calls, 1 tool result with an error"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestScoreRun(t *testing.T) {
	api, kap := setup(t)
	code, out, errOut := kap("runs", "score", "run-1", "helpfulness=0.8", "accuracy=1", "--comment", "polite")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "run run-1 scored 0.8 for helpfulness") || !strings.Contains(out, "run run-1 scored 1 for accuracy") {
		t.Errorf("output = %s", out)
	}
	if len(api.patches) != 2 || !strings.Contains(api.patches[0], `"name":"helpfulness","value":0.8,"comment":"polite"`) {
		t.Errorf("requests = %v", api.patches)
	}
	for _, arg := range []string{"accuracy", "accuracy=good", "accuracy=1.5", "accuracy=-1", "accuracy=NaN", "=1"} {
		if code, _, _ := kap("runs", "score", "run-1", "helpfulness=1", arg); code == 0 {
			t.Errorf("score %q was accepted", arg)
		}
	}
	if len(api.patches) != 2 {
		t.Errorf("a command with an invalid score recorded others: %v", api.patches)
	}

	run := run1()
	run.Scores = []recordsv1beta1.RunScore{{Name: "accuracy", Value: 0.25, Scorer: "alice", Comment: "wrong\x1b[2J ticket"}}
	var b strings.Builder
	printRun(&b, &run, started)
	for _, want := range []string{"SCORE", "accuracy", "0.25", "alice", `wrong\u001b[2J ticket`} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, b.String())
		}
	}
}

func TestRunsOfUsers(t *testing.T) {
	api, kap := setup(t)
	if code, _, errOut := kap("runs", "--user", "alice,ops=1"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if q := api.queries[0]; !strings.Contains(q, "fieldSelector="+url.QueryEscape(`user=alice\,ops\=1`)) {
		t.Errorf("query = %s", q)
	}

	run := run1()
	var out strings.Builder
	printRunTable(&out, []recordsv1beta1.Run{run}, false, started)
	if strings.Contains(out.String(), "USER") {
		t.Errorf("runs without users have a user column:\n%s", out.String())
	}
	run.User = &event.User{Issuer: "https://login", Subject: "u-1", Name: "alice\x1b[2J@example.com"}
	out.Reset()
	printRunTable(&out, []recordsv1beta1.Run{run, run1()}, false, started)
	printRun(&out, &run, started)
	for _, want := range []string{"USER", "(u-1), https://login"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Errorf("the name of the user controls the terminal: %q", out.String())
	}

	ap := testApproval(recordsv1beta1.ApprovalPending)
	ap.Spec.User = &event.User{Issuer: "https://login", Subject: "u-1"}
	out.Reset()
	printApproval(&out, &ap, started)
	if !strings.Contains(out.String(), "User:       u-1, https://login") {
		t.Errorf("approval:\n%s", out.String())
	}
}
