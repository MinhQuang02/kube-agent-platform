package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// webhookReceiver records the notifications posted to it.
type webhookReceiver struct {
	*httptest.Server
	mu       sync.Mutex
	requests []receivedNotification
	// status returns the status of the response to the nth request to a path.
	status func(path string, n int) int
	got    chan struct{}
}

type receivedNotification struct {
	path   string
	header http.Header
	body   []byte
	notice ApprovalNotification
}

func newWebhookReceiver(t *testing.T) *webhookReceiver {
	t.Helper()
	wr := &webhookReceiver{got: make(chan struct{}, 100)}
	counts := map[string]int{}
	wr.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var n ApprovalNotification
		_ = json.Unmarshal(body, &n)
		wr.mu.Lock()
		counts[r.URL.Path]++
		count := counts[r.URL.Path]
		wr.requests = append(wr.requests, receivedNotification{path: r.URL.Path, header: r.Header.Clone(), body: body, notice: n})
		wr.mu.Unlock()
		status := http.StatusOK
		if wr.status != nil {
			status = wr.status(r.URL.Path, count)
		}
		if status == http.StatusFound {
			w.Header().Set("Location", "/elsewhere")
		}
		w.WriteHeader(status)
		wr.got <- struct{}{}
	}))
	t.Cleanup(wr.Close)
	return wr
}

// wait waits for n requests and returns all requests received.
func (wr *webhookReceiver) wait(t *testing.T, n int) []receivedNotification {
	t.Helper()
	for range n {
		select {
		case <-wr.got:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %d notifications", n)
		}
	}
	// Notifications that are not expected would arrive by now.
	time.Sleep(50 * time.Millisecond)
	wr.mu.Lock()
	defer wr.mu.Unlock()
	return append([]receivedNotification(nil), wr.requests...)
}

func webhookObjects(baseURL string) []client.Object {
	ref := func(key string) kapv1alpha1.SecretKeyReference {
		return kapv1alpha1.SecretKeyReference{Name: "hooks", Key: key}
	}
	signing := ref("signing-key")
	return []client.Object{
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "hooks", Namespace: "team-a"},
			Data: map[string][]byte{
				"leads":       []byte(baseURL + "/leads\n"),
				"audit":       []byte(baseURL + "/audit"),
				"signing-key": []byte("s3cret"),
				"not-a-url":   []byte("ftp://example.com/hook"),
			},
		},
		&kapv1alpha1.AgentPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "approvals", Namespace: "team-a"},
			Spec: kapv1alpha1.AgentPolicySpec{Rules: []kapv1alpha1.PolicyRule{{
				Name: "close", Action: kapv1alpha1.RuleActionRequireApproval,
				Match:   kapv1alpha1.RuleMatch{Tools: []string{"tickets/close"}},
				Message: "Closing tickets needs a second pair of eyes.",
				Approval: &kapv1alpha1.ApprovalSettings{Webhooks: []kapv1alpha1.ApprovalWebhook{
					{URLSecretRef: ref("leads"), SigningKeySecretRef: &signing, IncludeArguments: true},
					{URLSecretRef: ref("audit")},
					{URLSecretRef: ref("not-a-url")},
					{URLSecretRef: ref("missing")},
				}},
			}}},
		},
		&kapv1alpha1.AgentPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "second", Namespace: "team-a"},
			Spec: kapv1alpha1.AgentPolicySpec{Rules: []kapv1alpha1.PolicyRule{{
				Name: "all-tools", Action: kapv1alpha1.RuleActionRequireApproval,
				Match: kapv1alpha1.RuleMatch{Tools: []string{"*"}},
				Approval: &kapv1alpha1.ApprovalSettings{Webhooks: []kapv1alpha1.ApprovalWebhook{
					{URLSecretRef: ref("leads")},
				}},
			}}},
		},
	}
}

func newTestNotifier(t *testing.T, objs []client.Object) *ApprovalNotifier {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
	n := &ApprovalNotifier{
		Reader: c, Secrets: c,
		Client:  webhookClient(func(netip.Addr) bool { return false }),
		Retries: []time.Duration{time.Millisecond, time.Millisecond},
		Now:     func() time.Time { return now },
	}
	n.RegisterMetrics(prometheus.NewRegistry())
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = n.Start(ctx) }()
	return n
}

func heldApproval(id string, rules ...recordsv1alpha1.ApprovalRule) *store.Approval {
	return &store.Approval{
		Namespace: "team-a", ID: id, Agent: "triage", Run: "run-1", Pod: "triage-abc",
		ToolServer: "tickets", Tool: "close", Arguments: json.RawMessage(`{"ticket":"T-1"}`),
		Rules: rules, Timeout: 5 * time.Minute, State: recordsv1alpha1.ApprovalPending,
		CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
	}
}

var (
	closeRule = recordsv1alpha1.ApprovalRule{Policy: "approvals", Rule: "close", Message: "Closing tickets needs a second pair of eyes."}
	allRule   = recordsv1alpha1.ApprovalRule{Policy: "second", Rule: "all-tools"}
)

func byPath(reqs []receivedNotification) map[string]receivedNotification {
	m := map[string]receivedNotification{}
	for i := range reqs {
		m[reqs[i].path] = reqs[i]
	}
	return m
}

func TestApprovalNotifications(t *testing.T) {
	wr := newWebhookReceiver(t)
	n := newTestNotifier(t, webhookObjects(wr.URL))

	n.Notify(ReasonApprovalRequested, heldApproval("ap1", closeRule))
	got := byPath(wr.wait(t, 2))
	if len(got) != 2 {
		t.Fatalf("notified %v", got)
	}
	leads, audit := got["/leads"], got["/audit"]

	if leads.header.Get("Content-Type") != "application/json" || leads.header.Get(WebhookIDHeader) != "ap1.ApprovalRequested" {
		t.Errorf("headers = %v", leads.header)
	}
	ts := leads.header.Get(WebhookTimestampHeader)
	if want := "v1=" + WebhookSignature([]byte("s3cret"), ts, leads.body); ts == "" || leads.header.Get(WebhookSignatureHeader) != want {
		t.Errorf("signature %q at %q, want %q", leads.header.Get(WebhookSignatureHeader), ts, want)
	}
	if audit.header.Get(WebhookSignatureHeader) != "" || audit.header.Get(WebhookTimestampHeader) != "" {
		t.Errorf("unsigned webhook got %v", audit.header)
	}

	nt := leads.notice
	if nt.ID != "ap1.ApprovalRequested" || nt.Type != ReasonApprovalRequested || !nt.Time.Equal(now) ||
		nt.Approval.Name != "ap1" || nt.Approval.Namespace != "team-a" || nt.Approval.Kind != "Approval" ||
		nt.Approval.Status.State != recordsv1alpha1.ApprovalPending {
		t.Errorf("notification = %+v", nt)
	}
	for _, want := range []string{"tickets/close", "agent triage in namespace team-a", "run-1", "second pair of eyes",
		"kubectl kap approve ap1 -n team-a", "kubectl kap deny ap1 -n team-a", "2026-"} {
		if !strings.Contains(nt.Text, want) {
			t.Errorf("text %q does not contain %q", nt.Text, want)
		}
	}
	if string(leads.notice.Approval.Spec.Arguments) != `{"ticket":"T-1"}` {
		t.Errorf("arguments to a webhook that includes them = %s", leads.notice.Approval.Spec.Arguments)
	}
	if audit.notice.Approval.Spec.Arguments != nil || strings.Contains(string(audit.body), "T-1") {
		t.Errorf("arguments were sent to a webhook that omits them: %s", audit.body)
	}

	// The URL and the key with an invalid URL or no Secret key fail.
	if v := testutil.ToFloat64(n.deliveries.WithLabelValues("failed")); v != 2 {
		t.Errorf("failed = %v, want 2", v)
	}
	if v := testutil.ToFloat64(n.deliveries.WithLabelValues("delivered")); v != 2 {
		t.Errorf("delivered = %v, want 2", v)
	}
}

func TestApprovalNotificationsOfSharedWebhooks(t *testing.T) {
	wr := newWebhookReceiver(t)
	n := newTestNotifier(t, webhookObjects(wr.URL))

	// Both rules name the leads webhook; it is notified once, without the
	// arguments that the second rule omits.
	n.Notify(ReasonApprovalRequested, heldApproval("ap2", closeRule, allRule))
	got := wr.wait(t, 2)
	if len(got) != 2 {
		t.Fatalf("%d notifications", len(got))
	}
	if leads := byPath(got)["/leads"]; leads.notice.Approval.Spec.Arguments != nil {
		t.Errorf("arguments = %s", leads.notice.Approval.Spec.Arguments)
	}
}

func TestApprovalNotificationTexts(t *testing.T) {
	ap := heldApproval("ap1", closeRule)
	ap.Reviewer, ap.Reason = "alice", "verified"
	for reason, want := range map[string]string{
		ReasonApprovalApproved: "alice approved tool call tickets/close of agent triage in namespace team-a (approval ap1): verified.",
		ReasonApprovalDenied:   "alice denied tool call tickets/close of agent triage in namespace team-a (approval ap1): verified.",
		ReasonApprovalExpired:  "Tool call tickets/close of agent triage in namespace team-a was not decided within 5m0s and was denied (approval ap1).",
		ReasonApprovalCanceled: "Approval ap1 of tool call tickets/close of agent triage in namespace team-a was canceled: verified.",
	} {
		if got := notificationText(reason, ap); got != want {
			t.Errorf("%s: %q, want %q", reason, got, want)
		}
	}
}

func TestApprovalNotificationRetries(t *testing.T) {
	wr := newWebhookReceiver(t)
	wr.status = func(path string, n int) int {
		switch {
		case path == "/leads" && n == 1:
			return http.StatusServiceUnavailable
		case path == "/leads" && n == 2:
			return http.StatusTooManyRequests
		case path == "/audit":
			return http.StatusBadRequest
		}
		return http.StatusOK
	}
	n := newTestNotifier(t, webhookObjects(wr.URL))
	n.Notify(ReasonApprovalDenied, heldApproval("ap1", closeRule))

	// The leads webhook succeeds at the third attempt; a client error is
	// not retried.
	got := wr.wait(t, 4)
	counts := map[string]int{}
	for i := range got {
		counts[got[i].path]++
		if id := got[i].header.Get(WebhookIDHeader); id != "ap1.ApprovalDenied" {
			t.Errorf("id = %q", id)
		}
	}
	if counts["/leads"] != 3 || counts["/audit"] != 1 {
		t.Errorf("attempts = %v", counts)
	}
	waitFor(t, func() bool { return testutil.ToFloat64(n.deliveries.WithLabelValues("delivered")) == 1 })
	if v := testutil.ToFloat64(n.deliveries.WithLabelValues("failed")); v != 3 {
		t.Errorf("failed = %v, want 3", v)
	}
}

func TestApprovalNotificationsDoNotReachLocalAddresses(t *testing.T) {
	wr := newWebhookReceiver(t)
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(webhookObjects(wr.URL)...).Build()
	n := &ApprovalNotifier{Reader: c, Secrets: c, Retries: []time.Duration{}}
	n.init()
	target := webhookTarget{url: wr.URL + "/leads"}
	retry, err := n.attempt(context.Background(), target, "ap1.ApprovalRequested", []byte(`{}`))
	if err == nil || !strings.Contains(err.Error(), "not allowed") || strings.Contains(err.Error(), wr.URL) {
		t.Errorf("attempt to a loopback address: retry %v, error %v", retry, err)
	}

	for addr, blocked := range map[string]bool{
		"127.0.0.1": true, "::1": true, "169.254.169.254": true, "fe80::1": true, "fd00:ec2::254": true,
		"0.0.0.0": true, "224.0.0.251": true,
		"10.96.0.10": false, "192.168.1.20": false, "203.0.113.7": false, "2001:db8::1": false,
	} {
		if got := blockedWebhookAddr(netip.MustParseAddr(addr)); got != blocked {
			t.Errorf("blocked(%s) = %v", addr, got)
		}
	}
}

func TestApprovalNotificationsDoNotFollowRedirects(t *testing.T) {
	wr := newWebhookReceiver(t)
	wr.status = func(string, int) int { return http.StatusFound }
	n := newTestNotifier(t, nil)
	retry, err := n.attempt(context.Background(), webhookTarget{url: wr.URL + "/leads"}, "id", []byte(`{}`))
	if err == nil || retry {
		t.Errorf("redirect: retry %v, error %v", retry, err)
	}
	if got := wr.wait(t, 1); len(got) != 1 {
		t.Errorf("%d requests, want 1", len(got))
	}
}

func TestApprovalNotificationQueueDrops(t *testing.T) {
	n := &ApprovalNotifier{}
	n.RegisterMetrics(prometheus.NewRegistry())
	for range notificationQueue + 3 {
		n.Notify(ReasonApprovalRequested, heldApproval("ap1", closeRule))
	}
	if v := testutil.ToFloat64(n.deliveries.WithLabelValues("dropped")); v != 3 {
		t.Errorf("dropped = %v, want 3", v)
	}
	var none *ApprovalNotifier
	none.Notify(ReasonApprovalRequested, heldApproval("ap1", closeRule))
}

// TestApprovalsNotify checks that requests and decisions are notified.
func TestApprovalsNotify(t *testing.T) {
	e := newApprovalEnv(t)
	n := &ApprovalNotifier{}
	n.init()
	e.approvals.Notifier = n

	_, st := e.sidecarDo(t, http.MethodPost, "/v1/sidecar/approvals", closeRequest("T-1"))
	// A retry joins the pending approval and is not notified again.
	e.sidecarDo(t, http.MethodPost, "/v1/sidecar/approvals", closeRequest("T-1"))
	if w := e.decide("lead", "team-a", st.ID, recordsv1alpha1.ApprovalApproved, "fine"); w.Code != http.StatusOK {
		t.Fatalf("decide: %d %s", w.Code, w.Body)
	}
	var got []string
	for len(n.queue) > 0 {
		nt := <-n.queue
		got = append(got, nt.reason+" "+nt.approval.ID+" "+string(nt.approval.State))
		if len(nt.approval.Rules) != 2 || nt.approval.Rules[0].Policy != "approvals" {
			t.Errorf("rules = %+v", nt.approval.Rules)
		}
	}
	want := []string{"ApprovalRequested " + st.ID + " Pending", "ApprovalApproved " + st.ID + " Approved"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("notified %q, want %q", got, want)
	}
}

// waitFor waits until cond holds.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
