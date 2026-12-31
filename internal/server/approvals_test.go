package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/approval"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// memApprovals is an in-memory ApprovalStore with the semantics of the
// PostgreSQL store.
type memApprovals struct {
	mu   sync.Mutex
	now  func() time.Time
	seq  int
	all  []*store.Approval
	keys map[string]string
}

func (m *memApprovals) key(req *store.ApprovalRequest) string {
	return strings.Join([]string{req.Namespace, req.Agent, req.Run, req.ToolServer, req.Tool, string(req.Arguments)}, "\x00")
}

func (m *memApprovals) settled(a *store.Approval) *store.Approval {
	c := *a
	if c.State == recordsv1alpha1.ApprovalPending && !m.now().Before(c.ExpiresAt) {
		c.State = recordsv1alpha1.ApprovalExpired
		at := c.ExpiresAt
		c.DecidedAt = &at
	}
	return &c
}

func (m *memApprovals) find(ns, id string) *store.Approval {
	for _, a := range m.all {
		if a.Namespace == ns && a.ID == id {
			return a
		}
	}
	return nil
}

func (m *memApprovals) RequestApproval(_ context.Context, req store.ApprovalRequest) (*store.Approval, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.keys == nil {
		m.keys = map[string]string{}
	}
	if id, ok := m.keys[m.key(&req)]; ok {
		a := m.settled(m.find(req.Namespace, id))
		if a.UsedAt == nil && m.now().Before(a.ExpiresAt) && a.State != recordsv1alpha1.ApprovalExpired &&
			a.State != recordsv1alpha1.ApprovalCanceled {
			return a, false, nil
		}
	}
	m.seq++
	now := m.now()
	a := &store.Approval{Namespace: req.Namespace, ID: fmt.Sprintf("ap%d", m.seq), Agent: req.Agent, Run: req.Run, User: req.User, Pod: req.Pod,
		ServiceAccount: req.ServiceAccount, ToolServer: req.ToolServer, Tool: req.Tool, Arguments: req.Arguments,
		Rules: req.Rules, Timeout: req.Timeout, State: recordsv1alpha1.ApprovalPending, CreatedAt: now, ExpiresAt: now.Add(req.Timeout)}
	m.all = append(m.all, a)
	m.keys[m.key(&req)] = a.ID
	c := *a
	return &c, true, nil
}

func (m *memApprovals) GetApproval(_ context.Context, ns, id string) (*store.Approval, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.find(ns, id)
	if a == nil {
		return nil, store.ErrApprovalNotFound
	}
	return m.settled(a), nil
}

func (m *memApprovals) ListApprovals(_ context.Context, q store.ApprovalQuery) (store.ApprovalPage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if q.Cursor == "bad" {
		return store.ApprovalPage{}, store.ErrInvalidCursor
	}
	page := store.ApprovalPage{Approvals: []store.Approval{}}
	for i := len(m.all) - 1; i >= 0; i-- {
		a := m.settled(m.all[i])
		if (q.Namespace == "" || a.Namespace == q.Namespace) && (q.Agent == "" || a.Agent == q.Agent) &&
			(q.State == "" || a.State == q.State) {
			page.Approvals = append(page.Approvals, *a)
		}
	}
	return page, nil
}

func (m *memApprovals) update(ns, id string, ok func(*store.Approval) bool, apply func(*store.Approval), errUnchanged error) (*store.Approval, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.find(ns, id)
	if a == nil {
		return nil, store.ErrApprovalNotFound
	}
	if !ok(m.settled(a)) {
		return m.settled(a), errUnchanged
	}
	apply(a)
	c := *a
	return &c, nil
}

func (m *memApprovals) DecideApproval(_ context.Context, ns, id string, approve bool, reviewer, reason string) (*store.Approval, error) {
	return m.update(ns, id, func(a *store.Approval) bool { return a.State == recordsv1alpha1.ApprovalPending }, func(a *store.Approval) {
		now := m.now()
		a.State, a.Reviewer, a.Reason, a.DecidedAt = recordsv1alpha1.ApprovalDenied, reviewer, reason, &now
		if approve {
			a.State, a.ExpiresAt = recordsv1alpha1.ApprovalApproved, now.Add(a.Timeout)
		}
	}, store.ErrApprovalNotPending)
}

func (m *memApprovals) UseApproval(_ context.Context, ns, id string) (*store.Approval, error) {
	return m.update(ns, id, func(a *store.Approval) bool {
		return a.State == recordsv1alpha1.ApprovalApproved && a.UsedAt == nil && m.now().Before(a.ExpiresAt)
	}, func(a *store.Approval) {
		now := m.now()
		a.UsedAt = &now
	}, store.ErrApprovalNotUsable)
}

func (m *memApprovals) CancelApproval(_ context.Context, ns, id, reason string) (*store.Approval, error) {
	return m.update(ns, id, func(a *store.Approval) bool { return a.State == recordsv1alpha1.ApprovalPending }, func(a *store.Approval) {
		now := m.now()
		a.State, a.Reason, a.DecidedAt = recordsv1alpha1.ApprovalCanceled, reason, &now
	}, store.ErrApprovalNotPending)
}

func (m *memApprovals) CancelApprovalsOfRuns(_ context.Context, ended []store.RunEnd, reason string) ([]store.Approval, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.Approval
	for _, a := range m.all {
		for _, e := range ended {
			if a.State == recordsv1alpha1.ApprovalPending && a.Namespace == e.Namespace && a.Agent == e.Agent && a.Run == e.Run && a.Pod == e.Pod {
				now := m.now()
				a.State, a.Reason, a.DecidedAt = recordsv1alpha1.ApprovalCanceled, reason, &now
				out = append(out, *a)
			}
		}
	}
	return out, nil
}

func (m *memApprovals) ExpireApprovals(context.Context) ([]store.Approval, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.Approval
	for _, a := range m.all {
		if a.State == recordsv1alpha1.ApprovalPending && !m.now().Before(a.ExpiresAt) {
			*a = *m.settled(a)
			out = append(out, *a)
		}
	}
	return out, nil
}

func (m *memApprovals) Approvals(_ context.Context, refs []store.ApprovalRef) ([]store.Approval, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.Approval
	for _, r := range refs {
		if a := m.find(r.Namespace, r.ID); a != nil {
			out = append(out, *m.settled(a))
		}
	}
	return out, nil
}

func (m *memApprovals) PendingApprovals(context.Context) ([]store.ApprovalCount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	counts := map[[2]string]int64{}
	for _, a := range m.all {
		if m.settled(a).State == recordsv1alpha1.ApprovalPending {
			counts[[2]string{a.Namespace, a.Agent}]++
		}
	}
	var out []store.ApprovalCount
	for k, n := range counts {
		out = append(out, store.ApprovalCount{Namespace: k[0], Agent: k[1], Pending: n})
	}
	return out, nil
}

// testClock is a settable clock.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func approvalObjects() []client.Object {
	objs := objects()
	objs = append(objs,
		&kapv1alpha1.AgentPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "approvals", Namespace: "team-a"},
			Spec: kapv1alpha1.AgentPolicySpec{Rules: []kapv1alpha1.PolicyRule{
				{Name: "close", Action: kapv1alpha1.RuleActionRequireApproval, Match: kapv1alpha1.RuleMatch{Tools: []string{"tickets/close"}},
					Message: "Closing tickets needs a second pair of eyes.",
					Approval: &kapv1alpha1.ApprovalSettings{Timeout: &metav1.Duration{Duration: 5 * time.Minute},
						Reviewers: []kapv1alpha1.Reviewer{{Kind: kapv1alpha1.ReviewerKindGroup, Name: "support-leads"}}}},
				{Name: "audit", Action: kapv1alpha1.RuleActionAudit},
			}},
		},
		&kapv1alpha1.AgentPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "second", Namespace: "team-a"},
			Spec: kapv1alpha1.AgentPolicySpec{Rules: []kapv1alpha1.PolicyRule{
				{Name: "all-tools", Action: kapv1alpha1.RuleActionRequireApproval, Match: kapv1alpha1.RuleMatch{Tools: []string{"*"}}},
			}},
		},
		&kapv1alpha1.AgentPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "dry", Namespace: "team-a"},
			Spec: kapv1alpha1.AgentPolicySpec{Mode: kapv1alpha1.PolicyModeDryRun, Rules: []kapv1alpha1.PolicyRule{
				{Name: "hold", Action: kapv1alpha1.RuleActionRequireApproval, Match: kapv1alpha1.RuleMatch{Tools: []string{"*"}}},
			}},
		},
		&kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "billing", Namespace: "team-a"},
			Spec:       kapv1alpha1.AgentSpec{Mode: kapv1alpha1.AgentModeService, Workload: kapv1alpha1.AgentWorkload{Selector: &metav1.LabelSelector{}}},
		},
	)
	return objs
}

type approvalEnv struct {
	clock     *testClock
	store     *memApprovals
	approvals *Approvals
	sidecar   http.Handler
	api       *http.ServeMux
	recorder  *events.FakeRecorder
	reg       *prometheus.Registry
}

func newApprovalEnv(t *testing.T) *approvalEnv {
	t.Helper()
	clock := &testClock{t: now}
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(approvalObjects()...).Build()
	st := &memApprovals{now: clock.Now}
	recorder := events.NewFakeRecorder(20)
	a := &Approvals{Store: st, Reader: c, Recorder: recorder, PollInterval: 10 * time.Millisecond, ExpiryInterval: 10 * time.Millisecond}
	reg := prometheus.NewRegistry()
	a.RegisterMetrics(reg)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = a.Start(ctx) }()

	auth := staticAuth{
		"agent": {Namespace: "team-a", ServiceAccount: "kap-agent-triage", PodName: "triage-abc", PodUID: "uid-1"},
	}
	access := &rbac{allowed: map[string]bool{
		"lead list approvals team-a/":                                                        true,
		"lead get approvals team-a/ap1":                                                      true,
		"lead update approvals/approval team-a/ap1":                                          true,
		"lead update approvals/approval team-a/ap2":                                          true,
		"intern update approvals/approval team-a/ap1":                                        true,
		"system:serviceaccount:team-a:kap-agent-triage update approvals/approval team-a/ap1": true,
	}}
	api := http.NewServeMux()
	(&RecordsAPI{Users: groupUsers{"lead": {"support-leads"}}, Access: &AccessAuthorizer{Reviews: access},
		Approvals: a, Now: clock.Now}).Register(api)
	return &approvalEnv{clock: clock, store: st, approvals: a, sidecar: a.SidecarHandler(auth, &PodVerifier{Reader: c}),
		api: api, recorder: recorder, reg: reg}
}

// groupUsers authenticates the user named by the X-Test-User header with the
// groups it lists for them.
type groupUsers map[string][]string

func (g groupUsers) Authenticate(r *http.Request) (*User, error) {
	name := r.Header.Get("X-Test-User")
	if name == "" {
		return nil, fmt.Errorf("%w: no user", ErrUnauthenticated)
	}
	return &User{Name: name, Groups: g[name]}, nil
}

func (e *approvalEnv) sidecarDo(t *testing.T, method, path string, body any) (*httptest.ResponseRecorder, approval.Status) {
	t.Helper()
	var r *http.Request
	if body != nil {
		data, _ := json.Marshal(body)
		r = httptest.NewRequest(method, path, bytes.NewReader(data))
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	r.Header.Set("Authorization", "Bearer agent")
	w := httptest.NewRecorder()
	e.sidecar.ServeHTTP(w, r)
	var st approval.Status
	_ = json.Unmarshal(w.Body.Bytes(), &st)
	return w, st
}

func (e *approvalEnv) decide(user, ns, id string, state recordsv1alpha1.ApprovalState, reason string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(recordsv1alpha1.Approval{
		ObjectMeta: metav1.ObjectMeta{Name: id, Namespace: ns},
		Status:     recordsv1alpha1.ApprovalStatus{State: state, Reason: reason},
	})
	r := httptest.NewRequest(http.MethodPut, p+"/namespaces/"+ns+"/approvals/"+id+"/approval", bytes.NewReader(body))
	r.Header.Set("X-Test-User", user)
	w := httptest.NewRecorder()
	e.api.ServeHTTP(w, r)
	return w
}

func closeRequest(ticket string) approval.Request {
	return approval.Request{Run: "run-1", ToolServer: "tickets", Tool: "close", Arguments: json.RawMessage(`{"ticket":"` + ticket + `"}`),
		Rules: []policy.RuleRef{{Policy: "team-a/approvals", Rule: "close"}, {Policy: "team-a/second", Rule: "all-tools"}}}
}

func TestApprovalRequestAndJoin(t *testing.T) {
	e := newApprovalEnv(t)
	w, st := e.sidecarDo(t, http.MethodPost, approval.Path, closeRequest("T-1"))
	if w.Code != http.StatusOK || st.State != recordsv1alpha1.ApprovalPending || st.ID != "ap1" {
		t.Fatalf("request = %d %s", w.Code, w.Body)
	}
	if !st.ExpiresAt.Equal(now.Add(5 * time.Minute)) {
		t.Errorf("expiresAt = %s, want the shortest rule timeout", st.ExpiresAt)
	}
	a, _ := e.store.GetApproval(context.Background(), "team-a", "ap1")
	if a.Agent != "triage" || a.Pod != "triage-abc" || a.ServiceAccount != "kap-agent-triage" || len(a.Rules) != 2 ||
		a.Rules[0].Policy != "approvals" || a.Rules[0].Reviewers[0].Name != "support-leads" {
		t.Errorf("recorded approval = %+v", a)
	}
	select {
	case ev := <-e.recorder.Events:
		if !strings.Contains(ev, ReasonApprovalRequested) || !strings.Contains(ev, "second pair of eyes") {
			t.Errorf("event = %q", ev)
		}
	default:
		t.Error("no event recorded")
	}
	if got := testutil.ToFloat64(e.approvals.requests.WithLabelValues("team-a", "triage")); got != 1 {
		t.Errorf("requests metric = %v", got)
	}
	if n := testutil.CollectAndCount(e.reg, "kap_approvals_pending"); n != 1 {
		t.Errorf("pending approvals series = %d, want 1", n)
	}

	// A retry joins the pending approval without another event.
	if _, st := e.sidecarDo(t, http.MethodPost, approval.Path, closeRequest("T-1")); st.ID != "ap1" {
		t.Errorf("retry = %+v", st)
	}
	if len(e.recorder.Events) != 0 {
		t.Errorf("retry recorded an event: %q", <-e.recorder.Events)
	}
}

func TestApprovalsNameTheUser(t *testing.T) {
	e := newApprovalEnv(t)
	req := closeRequest("T-1")
	req.User = &event.User{Issuer: "https://login", Subject: "u-1", Name: "alice@example.com"}
	if w, _ := e.sidecarDo(t, http.MethodPost, approval.Path, req); w.Code != http.StatusOK {
		t.Fatalf("request = %d %s", w.Code, w.Body)
	}
	a, err := e.store.GetApproval(context.Background(), "team-a", "ap1")
	if err != nil {
		t.Fatal(err)
	}
	if obj := toApproval(a); obj.Spec.User == nil || *obj.Spec.User != *req.User {
		t.Errorf("user = %+v", obj.Spec.User)
	}
	for name, user := range map[string]*event.User{"no subject": {Issuer: "https://login"}, "long name": {Subject: "u-1", Name: strings.Repeat("a", maxApprovalUser)}} {
		req.User = user
		if w, _ := e.sidecarDo(t, http.MethodPost, approval.Path, req); w.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d", name, w.Code)
		}
	}
}

func TestApprovalRequestRules(t *testing.T) {
	e := newApprovalEnv(t)
	for name, rules := range map[string][]policy.RuleRef{
		"dry-run policy":   {{Policy: "team-a/dry", Rule: "hold"}},
		"not an approval":  {{Policy: "team-a/approvals", Rule: "audit"}},
		"unknown rule":     {{Policy: "team-a/approvals", Rule: "gone"}},
		"unknown policy":   {{Policy: "team-a/gone", Rule: "close"}},
		"other namespace":  {{Policy: "team-b/approvals", Rule: "close"}},
		"policy not a key": {{Policy: "approvals", Rule: "close"}},
	} {
		t.Run(name, func(t *testing.T) {
			req := closeRequest("T-1")
			req.Rules = rules
			if w, _ := e.sidecarDo(t, http.MethodPost, approval.Path, req); w.Code != http.StatusConflict {
				t.Errorf("status = %d %s, want 409", w.Code, w.Body)
			}
		})
	}
	invalid := closeRequest("T-1")
	invalid.Tool = ""
	if w, _ := e.sidecarDo(t, http.MethodPost, approval.Path, invalid); w.Code != http.StatusBadRequest {
		t.Errorf("request without a tool: status = %d", w.Code)
	}
	r := httptest.NewRequest(http.MethodPost, approval.Path, strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	e.sidecar.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated request: status = %d", w.Code)
	}
}

func TestApprovalWaitIsWokenByDecision(t *testing.T) {
	e := newApprovalEnv(t)
	e.sidecarDo(t, http.MethodPost, approval.Path, closeRequest("T-1"))

	done := make(chan approval.Status, 1)
	go func() {
		_, st := e.sidecarDo(t, http.MethodGet, approval.Path+"/ap1?wait=20s", nil)
		done <- st
	}()
	time.Sleep(50 * time.Millisecond)
	if w := e.decide("lead", "team-a", "ap1", recordsv1alpha1.ApprovalApproved, "looks right"); w.Code != http.StatusOK {
		t.Fatalf("decision = %d %s", w.Code, w.Body)
	}
	select {
	case st := <-done:
		if st.State != recordsv1alpha1.ApprovalApproved || st.Reviewer != "lead" || st.Reason != "looks right" {
			t.Fatalf("woken read = %+v", st)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting read was not woken by the decision")
	}

	if w, st := e.sidecarDo(t, http.MethodPost, approval.Path+"/ap1/use", nil); w.Code != http.StatusOK || !st.Used {
		t.Fatalf("use = %d %s", w.Code, w.Body)
	}
	if w, _ := e.sidecarDo(t, http.MethodPost, approval.Path+"/ap1/use", nil); w.Code != http.StatusConflict {
		t.Fatalf("second use = %d %s", w.Code, w.Body)
	}
	if got := testutil.ToFloat64(e.approvals.decisions.WithLabelValues("team-a", "triage", "Approved")); got != 1 {
		t.Errorf("decisions metric = %v", got)
	}
}

// A decision made on another replica reaches the waiting sidecar through the
// store.
func TestApprovalWaitSeesDecisionsOfOtherReplicas(t *testing.T) {
	e := newApprovalEnv(t)
	e.sidecarDo(t, http.MethodPost, approval.Path, closeRequest("T-1"))
	done := make(chan approval.Status, 1)
	go func() {
		_, st := e.sidecarDo(t, http.MethodGet, approval.Path+"/ap1?wait=20s", nil)
		done <- st
	}()
	time.Sleep(50 * time.Millisecond)
	if _, err := e.store.DecideApproval(context.Background(), "team-a", "ap1", false, "lead", "no"); err != nil {
		t.Fatal(err)
	}
	select {
	case st := <-done:
		if st.State != recordsv1alpha1.ApprovalDenied {
			t.Fatalf("woken read = %+v", st)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting read did not see the decision")
	}
}

func TestApprovalWaitReturnsAtTheDeadline(t *testing.T) {
	e := newApprovalEnv(t)
	e.sidecarDo(t, http.MethodPost, approval.Path, closeRequest("T-1"))
	start := time.Now()
	w, st := e.sidecarDo(t, http.MethodGet, approval.Path+"/ap1?wait=100ms", nil)
	if w.Code != http.StatusOK || st.State != recordsv1alpha1.ApprovalPending || time.Since(start) < 100*time.Millisecond {
		t.Fatalf("read = %d %+v after %s", w.Code, st, time.Since(start))
	}
	if len(e.approvals.waiters.refs()) != 0 {
		t.Errorf("waiters left behind: %v", e.approvals.waiters.refs())
	}
	if w, _ := e.sidecarDo(t, http.MethodGet, approval.Path+"/ap1?wait=soon", nil); w.Code != http.StatusBadRequest {
		t.Errorf("invalid wait: status = %d", w.Code)
	}
}

func TestApprovalsOfEndedRunsAreCanceled(t *testing.T) {
	e := newApprovalEnv(t)
	e.sidecarDo(t, http.MethodPost, approval.Path, closeRequest("T-1"))
	<-e.recorder.Events
	ap, err := e.store.GetApproval(context.Background(), "team-a", "ap1")
	if err != nil {
		t.Fatal(err)
	}
	step := event.Step{Kind: event.KindToolCall, Namespace: ap.Namespace, Agent: ap.Agent, RunID: ap.Run, Pod: ap.Pod}
	record := func() recordsv1alpha1.ApprovalState {
		t.Helper()
		if err := e.approvals.Record(context.Background(), []event.Step{step}); err != nil {
			t.Fatal(err)
		}
		ap, err := e.store.GetApproval(context.Background(), "team-a", "ap1")
		if err != nil {
			t.Fatal(err)
		}
		return ap.State
	}
	if state := record(); state != recordsv1alpha1.ApprovalPending {
		t.Fatalf("state after another step of the run = %s", state)
	}
	step.Kind = event.KindRunEnded
	if state := record(); state != recordsv1alpha1.ApprovalCanceled {
		t.Fatalf("state after the run ended = %s", state)
	}
	if ev := <-e.recorder.Events; !strings.Contains(ev, ReasonApprovalCanceled) || !strings.Contains(ev, "the run ended") {
		t.Errorf("event = %q", ev)
	}
}

func TestApprovalExpiryAndCancel(t *testing.T) {
	e := newApprovalEnv(t)
	e.sidecarDo(t, http.MethodPost, approval.Path, closeRequest("T-1"))
	e.sidecarDo(t, http.MethodPost, approval.Path, closeRequest("T-2"))
	<-e.recorder.Events
	<-e.recorder.Events

	if w, st := e.sidecarDo(t, http.MethodPost, approval.Path+"/ap2/cancel", approval.CancelRequest{Reason: "run stopped"}); w.Code != http.StatusOK ||
		st.State != recordsv1alpha1.ApprovalCanceled {
		t.Fatalf("cancel = %d %s", w.Code, w.Body)
	}
	if ev := <-e.recorder.Events; !strings.Contains(ev, ReasonApprovalCanceled) || !strings.Contains(ev, "run stopped") {
		t.Errorf("cancel event = %q", ev)
	}

	e.clock.Advance(5 * time.Minute)
	select {
	case ev := <-e.recorder.Events:
		if !strings.Contains(ev, ReasonApprovalExpired) || !strings.Contains(ev, "ap1") {
			t.Errorf("expiry event = %q", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the expired approval was not recorded")
	}
	if w := e.decide("lead", "team-a", "ap1", recordsv1alpha1.ApprovalApproved, ""); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), "is Expired") {
		t.Errorf("deciding an expired approval = %d %s", w.Code, w.Body)
	}
}

func TestApprovalsOfOtherAgentsAreHidden(t *testing.T) {
	e := newApprovalEnv(t)
	if _, _, err := e.store.RequestApproval(context.Background(), store.ApprovalRequest{Namespace: "team-a", Agent: "billing",
		ToolServer: "tickets", Tool: "close", Timeout: time.Minute}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{approval.Path + "/ap1", approval.Path + "/ap1/use", approval.Path + "/ap1/cancel"} {
		method := http.MethodPost
		if path == approval.Path+"/ap1" {
			method = http.MethodGet
		}
		if w, _ := e.sidecarDo(t, method, path, approval.CancelRequest{}); w.Code != http.StatusNotFound {
			t.Errorf("%s %s: status = %d", method, path, w.Code)
		}
	}
}

func TestApprovalDecisions(t *testing.T) {
	e := newApprovalEnv(t)
	e.sidecarDo(t, http.MethodPost, approval.Path, closeRequest("T-1"))

	tests := []struct {
		name   string
		user   string
		state  recordsv1alpha1.ApprovalState
		reason string
		status int
		want   string
	}{
		{"no RBAC permission", "mallory", recordsv1alpha1.ApprovalApproved, "", http.StatusForbidden, "cannot update resource"},
		{"not a listed reviewer", "intern", recordsv1alpha1.ApprovalApproved, "", http.StatusForbidden, "not a reviewer of policy approvals rule"},
		{"the agent itself", "system:serviceaccount:team-a:kap-agent-triage", recordsv1alpha1.ApprovalApproved, "", http.StatusForbidden, "own tool calls"},
		{"invalid state", "lead", recordsv1alpha1.ApprovalExpired, "", http.StatusUnprocessableEntity, "Approved or Denied"},
		{"reason too long", "lead", recordsv1alpha1.ApprovalDenied, strings.Repeat("x", 2000), http.StatusUnprocessableEntity, "limited"},
		{"missing approval", "lead", recordsv1alpha1.ApprovalDenied, "", http.StatusNotFound, "not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id := "ap1"
			if tt.status == http.StatusNotFound {
				id = "ap2"
			}
			w := e.decide(tt.user, "team-a", id, tt.state, tt.reason)
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
				t.Errorf("decision = %d %s, want %d containing %q", w.Code, w.Body, tt.status, tt.want)
			}
		})
	}

	w := e.decide("lead", "team-a", "ap1", recordsv1alpha1.ApprovalDenied, "wrong ticket")
	got := decode[recordsv1alpha1.Approval](t, w)
	if w.Code != http.StatusOK || got.Status.State != recordsv1alpha1.ApprovalDenied || got.Status.Reviewer != "lead" ||
		got.Status.DecidedAt == nil {
		t.Fatalf("denial = %d %s", w.Code, w.Body)
	}
	if w := e.decide("lead", "team-a", "ap1", recordsv1alpha1.ApprovalApproved, ""); w.Code != http.StatusConflict {
		t.Errorf("second decision = %d %s", w.Code, w.Body)
	}
}

func TestApprovalsAPIReads(t *testing.T) {
	e := newApprovalEnv(t)
	e.sidecarDo(t, http.MethodPost, approval.Path, closeRequest("T-1"))

	list := decode[recordsv1alpha1.ApprovalList](t, apiGet(e.api, "lead", p+"/namespaces/team-a/approvals?fieldSelector=status.state%3DPending"))
	if len(list.Items) != 1 || list.Items[0].Name != "ap1" || list.Items[0].Spec.Tool != "close" ||
		list.Items[0].Labels[recordsv1alpha1.AgentLabel] != "triage" || list.Items[0].Spec.Timeout.Duration != 5*time.Minute {
		t.Fatalf("list = %+v", list)
	}
	if empty := decode[recordsv1alpha1.ApprovalList](t, apiGet(e.api, "lead", p+"/namespaces/team-a/approvals?fieldSelector=status.state%3DDenied")); len(empty.Items) != 0 {
		t.Errorf("denied approvals = %+v", empty.Items)
	}
	got := decode[recordsv1alpha1.Approval](t, apiGet(e.api, "lead", p+"/namespaces/team-a/approvals/ap1"))
	if string(got.Spec.Arguments) != `{"ticket":"T-1"}` || got.Spec.Run != "run-1" || got.Status.State != recordsv1alpha1.ApprovalPending {
		t.Errorf("approval = %+v", got)
	}
	table := decode[metav1.Table](t, apiGet(e.api, "lead", p+"/namespaces/team-a/approvals", "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io"))
	if len(table.Rows) != 1 || table.Rows[0].Cells[2] != "tickets/close" || table.Rows[0].Cells[3] != "Pending" || table.Rows[0].Cells[5] != "5m" {
		t.Errorf("table rows = %+v", table.Rows)
	}

	for path, status := range map[string]int{
		p + "/namespaces/team-a/approvals?fieldSelector=status.state%3DWaiting": http.StatusBadRequest,
		p + "/namespaces/team-a/approvals?fieldSelector=spec.tool%3Dclose":      http.StatusBadRequest,
		p + "/namespaces/team-a/approvals?continue=bad":                         http.StatusGone,
		p + "/namespaces/team-a/approvals?watch=true":                           http.StatusMethodNotAllowed,
		p + "/namespaces/team-b/approvals":                                      http.StatusForbidden,
		p + "/namespaces/team-a/approvals/missing":                              http.StatusForbidden,
	} {
		if w := apiGet(e.api, "lead", path); w.Code != status {
			t.Errorf("GET %s: status = %d %s, want %d", path, w.Code, w.Body, status)
		}
	}
}

func TestApprovalsUnavailableWithoutRecording(t *testing.T) {
	mux, _, _, _ := newRecordsAPI(t)
	if w := apiGet(mux, "alice", p+"/approvals"); w.Code != http.StatusForbidden && w.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d", w.Code)
	}
}
