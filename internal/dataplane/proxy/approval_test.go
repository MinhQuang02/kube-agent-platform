package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/approval"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// fakeApprovals is an approval service whose decisions the test sends.
type fakeApprovals struct {
	mu         sync.Mutex
	initial    approval.Status
	requestErr error
	useErr     error
	requests   []approval.Request
	used       []string
	canceled   []string
	decisions  chan approval.Status
	waiting    chan struct{}
}

func newFakeApprovals(initial recordsv1alpha1.ApprovalState) *fakeApprovals {
	return &fakeApprovals{
		initial:   approval.Status{ID: "ap-1", State: initial, ExpiresAt: time.Now().Add(time.Hour)},
		decisions: make(chan approval.Status, 1),
		waiting:   make(chan struct{}, 10),
	}
}

func (f *fakeApprovals) Request(_ context.Context, req approval.Request) (approval.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, req)
	return f.initial, f.requestErr
}

func (f *fakeApprovals) Wait(ctx context.Context, _ string, wait time.Duration) (approval.Status, error) {
	select {
	case f.waiting <- struct{}{}:
	default:
	}
	select {
	case st := <-f.decisions:
		return st, nil
	case <-ctx.Done():
		return approval.Status{}, ctx.Err()
	case <-time.After(wait):
		return f.initial, nil
	}
}

func (f *fakeApprovals) Use(_ context.Context, id string) (approval.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.useErr != nil {
		return approval.Status{ID: id, State: recordsv1alpha1.ApprovalExpired}, f.useErr
	}
	f.used = append(f.used, id)
	return approval.Status{ID: id, State: recordsv1alpha1.ApprovalApproved, Used: true}, nil
}

func (f *fakeApprovals) Cancel(_ context.Context, id, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.canceled = append(f.canceled, id+": "+reason)
	return nil
}

func (f *fakeApprovals) snapshot() (requests []approval.Request, used, canceled []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]approval.Request(nil), f.requests...), append([]string(nil), f.used...), append([]string(nil), f.canceled...)
}

func approvalBundle(mcpURL string) *config.Bundle {
	b := testBundle("http://llm.invalid", mcpURL)
	b.Policies = append(b.Policies, denyPolicy(kapv1alpha1.PolicyRule{
		Name: "review-searches", Action: kapv1alpha1.RuleActionRequireApproval,
		Match:   kapv1alpha1.RuleMatch{Tools: []string{"tickets/search_*"}},
		Message: "Searches need a reviewer.",
	}))
	return b
}

func jsonOnly(runID string) http.Header {
	h := mcpHeaders(runID, false)
	h.Set("Accept", "application/json")
	return h
}

// serveAsync serves a request in the background and returns its recorder
// once the handler returns.
func serveAsync(ctx context.Context, h http.Handler, body string, header http.Header) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/tickets", strings.NewReader(body))
		for k, vs := range header {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		done <- w
	}()
	return done
}

func await(t *testing.T, done <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case w := <-done:
		return w
	case <-time.After(10 * time.Second):
		t.Fatal("the held call did not complete")
		return nil
	}
}

func waitUntilWaiting(t *testing.T, f *fakeApprovals) {
	t.Helper()
	select {
	case <-f.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("the call did not wait for a decision")
	}
}

func TestHeldToolCallApproved(t *testing.T) {
	srv := fakeMCP(t)
	f := newFakeApprovals(recordsv1alpha1.ApprovalPending)
	p, rec := newTestProxy(t, approvalBundle(srv.URL), func(o *Options) { o.Approvals = f })

	done := serveAsync(context.Background(), p.Handler(), toolCall(1, "search_tickets", `{"q": "login", "limit": 10}`), jsonOnly("run-1"))
	waitUntilWaiting(t, f)
	if len(srv.received()) != 0 {
		t.Fatal("the held call reached the tool server before it was approved")
	}
	f.decisions <- approval.Status{ID: "ap-1", State: recordsv1alpha1.ApprovalApproved, Reviewer: "alice", Reason: "fine"}
	w := await(t, done)

	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("response = %d %v %s", w.Code, w.Header(), w.Body)
	}
	if text, isErr := toolResult(t, w.Body.String()); text != "ran search_tickets" || isErr {
		t.Errorf("result = %q, isError = %v", text, isErr)
	}
	requests, used, _ := f.snapshot()
	if len(requests) != 1 || requests[0].Run != "run-1" || requests[0].ToolServer != "tickets" || requests[0].Tool != "search_tickets" ||
		string(requests[0].Arguments) != `{"q": "login", "limit": 10}` ||
		len(requests[0].Rules) != 1 || requests[0].Rules[0] != (policy.RuleRef{Policy: "team-a/guardrails", Rule: "review-searches"}) {
		t.Errorf("approval requests = %+v", requests)
	}
	if len(used) != 1 {
		t.Errorf("approval used %d times", len(used))
	}
	step := rec.last(t)
	if !step.Decision.Allowed || step.Approval == nil || step.Approval.ID != "ap-1" || step.Approval.State != "Approved" ||
		step.Approval.Reviewer != "alice" || step.Approval.Reason != "fine" {
		t.Errorf("step = %+v, approval %+v", step, step.Approval)
	}
	if len(step.Decision.Matches) != 1 || step.Decision.Matches[0].Rule != "review-searches" {
		t.Errorf("matches = %+v", step.Decision.Matches)
	}
}

func TestHeldToolCallStreamsWhileWaiting(t *testing.T) {
	for _, upstreamStream := range []bool{false, true} {
		t.Run(map[bool]string{false: "json response", true: "event stream response"}[upstreamStream], func(t *testing.T) {
			srv := fakeMCP(t)
			f := newFakeApprovals(recordsv1alpha1.ApprovalPending)
			p, _ := newTestProxy(t, approvalBundle(srv.URL), func(o *Options) { o.Approvals = f })

			body := `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search_tickets","arguments":{},"_meta":{"progressToken":"tok"}}}`
			done := serveAsync(context.Background(), p.Handler(), body, mcpHeaders("run-1", upstreamStream))
			waitUntilWaiting(t, f)
			f.decisions <- approval.Status{ID: "ap-1", State: recordsv1alpha1.ApprovalApproved, Reviewer: "alice"}
			w := await(t, done)

			out := w.Body.String()
			if w.Header().Get("Content-Type") != "text/event-stream" || w.Header().Get("X-Kap-Approval") != "ap-1" {
				t.Fatalf("headers = %v", w.Header())
			}
			if !strings.HasPrefix(out, ": waiting for approval ap-1\n\n") ||
				!strings.Contains(out, `"method":"notifications/progress","params":{"message":"Waiting for a reviewer`) ||
				!strings.Contains(out, `"progressToken":"tok"`) {
				t.Errorf("stream does not start with a keepalive and a progress notification:\n%s", out)
			}
			if !strings.Contains(out, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":4,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"ran search_tickets\"}]") {
				t.Errorf("stream does not end with the tool result:\n%s", out)
			}
		})
	}
}

func TestHeldToolCallNotApproved(t *testing.T) {
	tests := []struct {
		name   string
		status approval.Status
		want   string
	}{
		{"denied", approval.Status{ID: "ap-1", State: recordsv1alpha1.ApprovalDenied, Reviewer: "alice", Reason: "wrong project"},
			"Reviewer alice denied this tool call (approval ap-1): wrong project"},
		{"expired", approval.Status{ID: "ap-1", State: recordsv1alpha1.ApprovalExpired}, "no reviewer decided this tool call in time"},
		{"canceled", approval.Status{ID: "ap-1", State: recordsv1alpha1.ApprovalCanceled, Reason: "agent suspended"},
			"approval ap-1 was canceled: agent suspended"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := fakeMCP(t)
			f := newFakeApprovals(recordsv1alpha1.ApprovalPending)
			p, rec := newTestProxy(t, approvalBundle(srv.URL), func(o *Options) { o.Approvals = f })
			done := serveAsync(context.Background(), p.Handler(), toolCall(1, "search_tickets", `{}`), jsonOnly("run-1"))
			waitUntilWaiting(t, f)
			f.decisions <- tt.status
			w := await(t, done)
			if w.Header().Get("X-Kap-Error") != "kap_not_approved" {
				t.Errorf("X-Kap-Error = %q", w.Header().Get("X-Kap-Error"))
			}
			if text, isErr := toolResult(t, w.Body.String()); !isErr || !strings.Contains(text, tt.want) {
				t.Errorf("result = %q, isError = %v, want %q", text, isErr, tt.want)
			}
			if len(srv.received()) != 0 {
				t.Error("a call that was not approved reached the tool server")
			}
			step := rec.last(t)
			if step.Decision.Allowed || step.Decision.Source != policy.SourceApproval || step.Approval.State != string(tt.status.State) {
				t.Errorf("step decision = %+v, approval %+v", step.Decision, step.Approval)
			}
		})
	}
}

func TestToolCallWithApprovalInEffect(t *testing.T) {
	srv := fakeMCP(t)
	f := newFakeApprovals(recordsv1alpha1.ApprovalApproved)
	p, _ := newTestProxy(t, approvalBundle(srv.URL), func(o *Options) { o.Approvals = f })
	w := serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(1, "search_tickets", `{}`), mcpHeaders("run-1", false))
	if w.Header().Get("Content-Type") != "application/json" {
		t.Errorf("a call approved before it was held was answered with %q", w.Header().Get("Content-Type"))
	}
	if text, _ := toolResult(t, w.Body.String()); text != "ran search_tickets" {
		t.Errorf("result = %q", text)
	}

	f.initial = approval.Status{ID: "ap-1", State: recordsv1alpha1.ApprovalDenied, Reason: "no"}
	w = serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(2, "search_tickets", `{}`), mcpHeaders("run-1", false))
	if text, isErr := toolResult(t, w.Body.String()); !isErr || !strings.Contains(text, "denied") {
		t.Errorf("result of a call denied before = %q", text)
	}
	if len(srv.received()) != 1 {
		t.Errorf("tool server received %d calls, want 1", len(srv.received()))
	}
}

func TestHeldToolCallCanceledWhenRunStops(t *testing.T) {
	srv := fakeMCP(t)
	f := newFakeApprovals(recordsv1alpha1.ApprovalPending)
	b := approvalBundle(srv.URL)
	p, rec := newTestProxy(t, b, func(o *Options) { o.Approvals = f })
	done := serveAsync(context.Background(), p.Handler(), toolCall(1, "search_tickets", `{}`), jsonOnly("run-1"))
	waitUntilWaiting(t, f)

	b.StoppedRuns = map[string]string{"run-1": "operator review"}
	p.Update(buildSnapshot(t, b))
	w := await(t, done)
	if text, isErr := toolResult(t, w.Body.String()); !isErr || !strings.Contains(text, "run run-1 was stopped: operator review") {
		t.Errorf("result = %q", text)
	}
	if _, _, canceled := f.snapshot(); len(canceled) != 1 || !strings.Contains(canceled[0], "ap-1: run run-1 was stopped") {
		t.Errorf("canceled = %v", canceled)
	}
	if step := rec.last(t); step.Approval.State != "Canceled" {
		t.Errorf("approval = %+v", step.Approval)
	}
}

func TestHeldToolCallLeftByTheAgent(t *testing.T) {
	srv := fakeMCP(t)
	f := newFakeApprovals(recordsv1alpha1.ApprovalPending)
	p, rec := newTestProxy(t, approvalBundle(srv.URL), func(o *Options) { o.Approvals = f })
	ctx, cancel := context.WithCancel(context.Background())
	done := serveAsync(ctx, p.Handler(), toolCall(1, "search_tickets", `{}`), jsonOnly("run-1"))
	waitUntilWaiting(t, f)
	cancel()
	await(t, done)

	step := rec.last(t)
	if step.Decision.Allowed || !strings.Contains(step.Decision.Reason, "stopped waiting") || step.Approval.State != "Pending" {
		t.Errorf("step decision = %+v, approval %+v", step.Decision, step.Approval)
	}
	if _, _, canceled := f.snapshot(); len(canceled) != 0 {
		t.Errorf("an approval the agent may retry was canceled: %v", canceled)
	}
}

func TestHeldToolCallFailsClosed(t *testing.T) {
	srv := fakeMCP(t)
	tests := []struct {
		name      string
		approvals func() Approvals
		want      string
	}{
		{"no approval service", func() Approvals { return nil }, "cannot be approved without the platform server"},
		{"request fails", func() Approvals {
			f := newFakeApprovals(recordsv1alpha1.ApprovalPending)
			f.requestErr = errors.New("server unavailable")
			return f
		}, "could not be requested: server unavailable"},
		{"use fails", func() Approvals {
			f := newFakeApprovals(recordsv1alpha1.ApprovalApproved)
			f.useErr = errors.New("expired")
			return f
		}, "can no longer be used"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, _ := newTestProxy(t, approvalBundle(srv.URL), func(o *Options) { o.Approvals = tt.approvals() })
			w := serve(p.Handler(), http.MethodPost, "/mcp/tickets", toolCall(1, "search_tickets", `{}`), mcpHeaders("run-1", false))
			if text, isErr := toolResult(t, w.Body.String()); !isErr || !strings.Contains(text, tt.want) {
				t.Errorf("result = %q, want %q", text, tt.want)
			}
		})
	}
	if len(srv.received()) != 0 {
		t.Error("a call that was not approved reached the tool server")
	}
}

func TestAcceptsEventStream(t *testing.T) {
	for accept, want := range map[string]bool{
		"application/json, text/event-stream": true,
		"text/event-stream;q=0.9":             true,
		"application/json":                    false,
		"*/*":                                 false,
		"":                                    false,
	} {
		if got := acceptsEventStream(http.Header{"Accept": {accept}}); got != want {
			t.Errorf("acceptsEventStream(%q) = %v", accept, got)
		}
	}
}

func TestHeldToolCallKeepsItsRun(t *testing.T) {
	srv := fakeMCP(t)
	f := newFakeApprovals(recordsv1alpha1.ApprovalPending)
	p, rec := newTestProxy(t, approvalBundle(srv.URL), func(o *Options) { o.Approvals = f })
	done := serveAsync(context.Background(), p.Handler(), toolCall(1, "search_tickets", `{}`), jsonOnly("run-1"))
	waitUntilWaiting(t, f)

	// A negative idle period expires every run that may expire.
	p.ExpireRuns(-time.Second)
	if steps := rec.all(); len(steps) != 0 {
		t.Fatalf("the run ended while a call was held: %+v", steps)
	}
	f.decisions <- approval.Status{ID: "ap-1", State: recordsv1alpha1.ApprovalApproved, Reviewer: "alice"}
	await(t, done)
	p.ExpireRuns(-time.Second)
	if s := rec.last(t); s.Kind != event.KindRunEnded || s.RunID != "run-1" || s.RunUsage.ToolCalls != 1 {
		t.Errorf("run end = %+v", s)
	}
}
