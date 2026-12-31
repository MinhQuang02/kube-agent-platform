package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// clock is a settable time source for tests.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func approvalRequest(run, args string) ApprovalRequest {
	return ApprovalRequest{
		Namespace: "team-a", Agent: "triage", Run: run, Pod: "triage-0", ServiceAccount: "triage",
		ToolServer: "payments", Tool: "refund", Arguments: json.RawMessage(args), Timeout: 10 * time.Minute,
		Rules: []recordsv1alpha1.ApprovalRule{{Policy: "finance", Rule: "large-refunds", Message: "Refunds need approval.",
			Reviewers: []kapv1alpha1.Reviewer{{Kind: kapv1alpha1.ReviewerKindGroup, Name: "finance"}}}},
	}
}

func TestRequestApprovalJoinsTheSameCall(t *testing.T) {
	c := &clock{now: base}
	s := testStore(t, c.Now)
	ctx := context.Background()

	a, created, err := s.RequestApproval(ctx, approvalRequest("run-1", `{"amount": 250, "order": "A-1"}`))
	if err != nil || !created {
		t.Fatalf("RequestApproval() = %v, %v, %v", a, created, err)
	}
	if a.State != recordsv1alpha1.ApprovalPending || !a.ExpiresAt.Equal(base.Add(10*time.Minute)) || len(a.ID) != 16 {
		t.Fatalf("new approval = %+v", a)
	}
	var args map[string]any
	if err := json.Unmarshal(a.Arguments, &args); err != nil || args["order"] != "A-1" || args["amount"] != 250.0 {
		t.Errorf("arguments = %s, %v", a.Arguments, err)
	}
	if len(a.Rules) != 1 || a.Rules[0].Reviewers[0].Name != "finance" {
		t.Errorf("rules = %+v", a.Rules)
	}

	// The same call with its arguments in another order joins the request.
	same, created, err := s.RequestApproval(ctx, approvalRequest("run-1", `{"order": "A-1", "amount": 250}`))
	if err != nil || created || same.ID != a.ID {
		t.Fatalf("retry = %+v, created %v, %v; want the pending approval %s", same, created, err, a.ID)
	}
	for name, req := range map[string]ApprovalRequest{
		"other arguments": approvalRequest("run-1", `{"order": "A-1", "amount": 251}`),
		"other run":       approvalRequest("run-2", `{"order": "A-1", "amount": 250}`),
	} {
		other, created, err := s.RequestApproval(ctx, req)
		if err != nil || !created || other.ID == a.ID {
			t.Errorf("%s: got %+v, created %v, %v; want a new approval", name, other, created, err)
		}
	}
}

func TestApprovalLifecycle(t *testing.T) {
	c := &clock{now: base}
	s := testStore(t, c.Now)
	ctx := context.Background()
	a, _, err := s.RequestApproval(ctx, approvalRequest("run-1", `{"amount": 250}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UseApproval(ctx, "team-a", a.ID); !errors.Is(err, ErrApprovalNotUsable) {
		t.Fatalf("UseApproval() of a pending approval error = %v", err)
	}

	c.Advance(2 * time.Minute)
	approved, err := s.DecideApproval(ctx, "team-a", a.ID, true, "alice", "verified with the customer")
	if err != nil {
		t.Fatal(err)
	}
	if approved.State != recordsv1alpha1.ApprovalApproved || approved.Reviewer != "alice" ||
		!approved.DecidedAt.Equal(c.Now()) || !approved.ExpiresAt.Equal(c.Now().Add(10*time.Minute)) {
		t.Fatalf("approved = %+v; want the timeout to restart at the decision", approved)
	}
	if again, err := s.DecideApproval(ctx, "team-a", a.ID, false, "bob", ""); !errors.Is(err, ErrApprovalNotPending) ||
		again.State != recordsv1alpha1.ApprovalApproved {
		t.Fatalf("second decision = %+v, %v; want ErrApprovalNotPending", again, err)
	}

	// A retry of the call before it is used receives the approval.
	retry, created, err := s.RequestApproval(ctx, approvalRequest("run-1", `{"amount": 250}`))
	if err != nil || created || retry.ID != a.ID || retry.State != recordsv1alpha1.ApprovalApproved {
		t.Fatalf("retry = %+v, created %v, %v", retry, created, err)
	}
	used, err := s.UseApproval(ctx, "team-a", a.ID)
	if err != nil || used.UsedAt == nil {
		t.Fatalf("UseApproval() = %+v, %v", used, err)
	}
	if _, err := s.UseApproval(ctx, "team-a", a.ID); !errors.Is(err, ErrApprovalNotUsable) {
		t.Fatalf("second UseApproval() error = %v", err)
	}
	// Once used, the same call needs a new approval.
	next, created, err := s.RequestApproval(ctx, approvalRequest("run-1", `{"amount": 250}`))
	if err != nil || !created || next.ID == a.ID {
		t.Fatalf("call after use = %+v, created %v, %v", next, created, err)
	}
	if _, err := s.DecideApproval(ctx, "team-a", "missing", true, "alice", ""); !errors.Is(err, ErrApprovalNotFound) {
		t.Errorf("deciding a missing approval error = %v", err)
	}
}

func TestDeniedApprovalAnswersRetries(t *testing.T) {
	c := &clock{now: base}
	s := testStore(t, c.Now)
	ctx := context.Background()
	a, _, err := s.RequestApproval(ctx, approvalRequest("run-1", `{}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DecideApproval(ctx, "team-a", a.ID, false, "alice", "not this order"); err != nil {
		t.Fatal(err)
	}
	retry, created, err := s.RequestApproval(ctx, approvalRequest("run-1", ""))
	if err != nil || created || retry.State != recordsv1alpha1.ApprovalDenied || retry.Reason != "not this order" {
		t.Fatalf("retry after denial = %+v, created %v, %v", retry, created, err)
	}
	// After the original timeout, the call can be requested again.
	c.Advance(10 * time.Minute)
	again, created, err := s.RequestApproval(ctx, approvalRequest("run-1", ""))
	if err != nil || !created || again.ID == a.ID {
		t.Fatalf("request after the timeout = %+v, created %v, %v", again, created, err)
	}
}

func TestApprovalExpiry(t *testing.T) {
	c := &clock{now: base}
	s := testStore(t, c.Now)
	ctx := context.Background()
	a, _, err := s.RequestApproval(ctx, approvalRequest("run-1", `{}`))
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := s.RequestApproval(ctx, approvalRequest("run-2", `{}`))
	if err != nil {
		t.Fatal(err)
	}
	if counts, err := s.PendingApprovals(ctx); err != nil || len(counts) != 1 || counts[0].Pending != 2 {
		t.Fatalf("PendingApprovals() = %+v, %v", counts, err)
	}
	if _, err := s.CancelApproval(ctx, "team-a", other.ID, "run stopped"); err != nil {
		t.Fatal(err)
	}

	c.Advance(10 * time.Minute)
	// Reads report the expiry before it is recorded.
	got, err := s.GetApproval(ctx, "team-a", a.ID)
	if err != nil || got.State != recordsv1alpha1.ApprovalExpired || !got.DecidedAt.Equal(a.ExpiresAt) {
		t.Fatalf("GetApproval() after the timeout = %+v, %v", got, err)
	}
	if _, err := s.DecideApproval(ctx, "team-a", a.ID, true, "alice", ""); !errors.Is(err, ErrApprovalNotPending) {
		t.Fatalf("deciding an expired approval error = %v", err)
	}
	// A retry after the timeout gets a new approval; the overdue one is
	// left to ExpireApprovals, which reports it.
	retry, created, err := s.RequestApproval(ctx, approvalRequest("run-1", `{}`))
	if err != nil || !created || retry.ID == a.ID {
		t.Fatalf("RequestApproval() after the timeout = %+v, %v, %v", retry, created, err)
	}
	expired, err := s.ExpireApprovals(ctx)
	if err != nil || len(expired) != 1 || expired[0].ID != a.ID {
		t.Fatalf("ExpireApprovals() = %+v, %v; want only the overdue approval", expired, err)
	}
	if _, err := s.CancelApproval(ctx, "team-a", retry.ID, "run stopped"); err != nil {
		t.Fatal(err)
	}
	if expired, err := s.ExpireApprovals(ctx); err != nil || len(expired) != 0 {
		t.Fatalf("second ExpireApprovals() = %+v, %v", expired, err)
	}
	if counts, err := s.PendingApprovals(ctx); err != nil || len(counts) != 0 {
		t.Fatalf("PendingApprovals() after expiry = %+v, %v", counts, err)
	}
	canceled, err := s.GetApproval(ctx, "team-a", other.ID)
	if err != nil || canceled.State != recordsv1alpha1.ApprovalCanceled || canceled.Reason != "run stopped" {
		t.Fatalf("canceled approval = %+v, %v", canceled, err)
	}

	// Approvals are removed with the retention period.
	c.Advance(48 * time.Hour)
	if err := s.Maintain(ctx, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetApproval(ctx, "team-a", a.ID); !errors.Is(err, ErrApprovalNotFound) {
		t.Errorf("approval survived retention: %v", err)
	}
}

func TestCancelApprovalsOfRuns(t *testing.T) {
	c := &clock{now: base}
	s := testStore(t, c.Now)
	ctx := context.Background()
	request := func(change func(*ApprovalRequest)) string {
		t.Helper()
		r := approvalRequest("run-1", `{}`)
		change(&r)
		a, created, err := s.RequestApproval(ctx, r)
		if err != nil || !created {
			t.Fatalf("RequestApproval() = %v, %v", created, err)
		}
		return a.ID
	}
	ended := request(func(*ApprovalRequest) {})
	approved := request(func(r *ApprovalRequest) { r.Tool = "close" })
	if _, err := s.DecideApproval(ctx, "team-a", approved, true, "alice", ""); err != nil {
		t.Fatal(err)
	}
	request(func(r *ApprovalRequest) { r.Run = "run-2" })
	request(func(r *ApprovalRequest) { r.Run = "" })
	request(func(r *ApprovalRequest) { r.Agent = "other" })
	request(func(r *ApprovalRequest) { r.Tool, r.Pod = "cancel", "triage-1" })
	c.Advance(time.Minute)
	runs := []RunEnd{
		{Namespace: "team-a", Agent: "triage", Run: "run-1", Pod: "triage-0", Time: c.Now()},
		{Namespace: "team-b", Agent: "triage", Run: "run-2", Pod: "triage-0", Time: c.Now()},
		{Namespace: "team-a", Agent: "triage", Run: "", Pod: "triage-0", Time: c.Now()},
	}
	// The agent continued the run after the end that is reported late.
	c.Advance(time.Second)
	request(func(r *ApprovalRequest) { r.Tool = "reopen" })

	canceled, err := s.CancelApprovalsOfRuns(ctx, runs, "the run ended")
	if err != nil || len(canceled) != 1 || canceled[0].ID != ended || canceled[0].State != recordsv1alpha1.ApprovalCanceled ||
		canceled[0].Reason != "the run ended" || canceled[0].DecidedAt == nil {
		t.Fatalf("CancelApprovalsOfRuns() = %+v, %v; want only the pending approval of the ended run", canceled, err)
	}
	if again, err := s.CancelApprovalsOfRuns(ctx, runs, "the run ended"); err != nil || len(again) != 0 {
		t.Fatalf("second CancelApprovalsOfRuns() = %+v, %v", again, err)
	}
	if a, err := s.GetApproval(ctx, "team-a", approved); err != nil || a.State != recordsv1alpha1.ApprovalApproved {
		t.Errorf("decided approval = %+v, %v", a, err)
	}
	// A new request of the same call asks again.
	if _, created, err := s.RequestApproval(ctx, approvalRequest("run-1", `{}`)); err != nil || !created {
		t.Errorf("RequestApproval() after the cancellation = %v, %v", created, err)
	}
}

func TestListApprovals(t *testing.T) {
	c := &clock{now: base}
	s := testStore(t, c.Now)
	ctx := context.Background()
	var ids []string
	for i, run := range []string{"r1", "r2", "r3", "r4"} {
		req := approvalRequest(run, `{}`)
		if i == 3 {
			req.Namespace = "team-b"
		}
		a, _, err := s.RequestApproval(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, a.ID)
		c.Advance(time.Second)
	}
	if _, err := s.DecideApproval(ctx, "team-a", ids[1], false, "alice", ""); err != nil {
		t.Fatal(err)
	}

	page, err := s.ListApprovals(ctx, ApprovalQuery{Limit: 2})
	if err != nil || len(page.Approvals) != 2 || page.Approvals[0].ID != ids[3] || page.Next == "" {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	page, err = s.ListApprovals(ctx, ApprovalQuery{Limit: 2, Cursor: page.Next})
	if err != nil || len(page.Approvals) != 2 || page.Approvals[1].ID != ids[0] || page.Next != "" {
		t.Fatalf("second page = %+v, %v", page, err)
	}
	pending, err := s.ListApprovals(ctx, ApprovalQuery{Namespace: "team-a", Agent: "triage", State: recordsv1alpha1.ApprovalPending})
	if err != nil || len(pending.Approvals) != 2 || pending.Approvals[0].ID != ids[2] || pending.Approvals[1].ID != ids[0] {
		t.Fatalf("pending approvals of team-a = %+v, %v", pending, err)
	}
	denied, err := s.ListApprovals(ctx, ApprovalQuery{State: recordsv1alpha1.ApprovalDenied})
	if err != nil || len(denied.Approvals) != 1 || denied.Approvals[0].ID != ids[1] {
		t.Fatalf("denied approvals = %+v, %v", denied, err)
	}
	c.Advance(time.Hour)
	expired, err := s.ListApprovals(ctx, ApprovalQuery{State: recordsv1alpha1.ApprovalExpired})
	if err != nil || len(expired.Approvals) != 3 || expired.Approvals[0].State != recordsv1alpha1.ApprovalExpired {
		t.Fatalf("expired approvals = %+v, %v", expired, err)
	}
	if _, err := s.ListApprovals(ctx, ApprovalQuery{Cursor: "invalid"}); !errors.Is(err, ErrInvalidCursor) {
		t.Errorf("invalid cursor error = %v", err)
	}

	got, err := s.Approvals(ctx, []ApprovalRef{{"team-a", ids[1]}, {"team-b", ids[3]}, {"team-b", ids[0]}})
	if err != nil || len(got) != 2 {
		t.Fatalf("Approvals() = %+v, %v; want the two existing approvals", got, err)
	}
}

func TestApprovalArgumentLimits(t *testing.T) {
	c := &clock{now: base}
	s := testStore(t, c.Now)
	ctx := context.Background()
	large := `{"text": "` + strings.Repeat("x", MaxApprovalArguments) + `"}`
	a, _, err := s.RequestApproval(ctx, approvalRequest("run-1", large))
	if err != nil || a.Arguments != nil || !a.ArgumentsOmitted {
		t.Fatalf("large arguments = %d bytes, omitted %v, %v", len(a.Arguments), a.ArgumentsOmitted, err)
	}
	// Large arguments still identify the call.
	if same, created, err := s.RequestApproval(ctx, approvalRequest("run-1", large)); err != nil || created || same.ID != a.ID {
		t.Fatalf("retry with large arguments = %+v, created %v, %v", same, created, err)
	}
	if _, _, err := s.RequestApproval(ctx, approvalRequest("run-1", `{"a":`)); err == nil {
		t.Error("invalid arguments were accepted")
	}
}

func TestConcurrentApprovalRequestsCreateOne(t *testing.T) {
	c := &clock{now: base}
	s := testStore(t, c.Now)
	ctx := context.Background()
	var wg sync.WaitGroup
	ids := make([]string, 8)
	errs := make([]error, len(ids))
	for i := range ids {
		wg.Go(func() {
			a, _, err := s.RequestApproval(ctx, approvalRequest("run-1", `{"amount": 1}`))
			if err == nil {
				ids[i] = a.ID
			}
			errs[i] = err
		})
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Fatalf("concurrent requests returned %v, errors %v; want one approval", ids, errs)
		}
	}
}
