package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/approval"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/mcp"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/run"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// Approvals requests and tracks the approval of held tool calls.
type Approvals interface {
	// Request asks for the approval of a tool call, or returns the approval
	// of the same call that is in effect.
	Request(ctx context.Context, req approval.Request) (approval.Status, error)
	// Wait returns the approval once it is no longer pending or after wait.
	Wait(ctx context.Context, id string, wait time.Duration) (approval.Status, error)
	// Use marks an approved call as executed; it fails if the approval
	// cannot be used.
	Use(ctx context.Context, id string) (approval.Status, error)
	// Cancel cancels a pending approval.
	Cancel(ctx context.Context, id, reason string) error
}

const (
	// approvalPoll is how long one read of a pending approval waits for a
	// decision.
	approvalPoll = 25 * time.Second
	// approvalCheck is how often a held call checks that its run and agent
	// may still issue requests.
	approvalCheck = 500 * time.Millisecond
	// approvalKeepalive is how often a held call that is answered with an
	// event stream receives a comment, so that idle timeouts do not close it.
	approvalKeepalive = 15 * time.Second
	// approvalRetry is the delay between failed reads of an approval.
	approvalRetry = time.Second
)

// errAgentGone reports that the agent closed a held request.
var errAgentGone = errors.New("the agent stopped waiting for the approval")

// heldCall is a tool call held for approval. Once the call has waited, its
// response is an event stream if the agent accepts one, so that comments and
// progress notifications keep the request alive while a reviewer decides.
type heldCall struct {
	w         http.ResponseWriter
	rc        *http.ResponseController
	call      *mcp.ToolCall
	acceptSSE bool
	streaming bool
	progress  int
}

func newHeldCall(w http.ResponseWriter, r *http.Request, call *mcp.ToolCall) *heldCall {
	return &heldCall{w: w, rc: http.NewResponseController(w), call: call, acceptSSE: acceptsEventStream(r.Header)}
}

func acceptsEventStream(h http.Header) bool {
	for _, v := range h.Values("Accept") {
		for part := range strings.SplitSeq(v, ",") {
			mediaType, _, _ := strings.Cut(strings.TrimSpace(part), ";")
			if strings.EqualFold(strings.TrimSpace(mediaType), "text/event-stream") {
				return true
			}
		}
	}
	return false
}

// keepalive tells the agent that the call is still held. It starts the event
// stream on the first call.
func (h *heldCall) keepalive(id string) {
	if !h.acceptSSE {
		return
	}
	if !h.streaming {
		h.w.Header().Set("Content-Type", "text/event-stream")
		h.w.Header().Set("Cache-Control", "no-cache")
		h.w.Header().Set("X-Kap-Approval", id)
		h.w.WriteHeader(http.StatusOK)
		h.streaming = true
	}
	_, _ = fmt.Fprintf(h.w, ": waiting for approval %s\n\n", id)
	if len(h.call.ProgressToken) > 0 {
		h.progress++
		h.event(mcp.ProgressNotification(h.call.ProgressToken, h.progress, "Waiting for a reviewer to approve the tool call ("+id+")"))
	}
	_ = h.rc.Flush()
}

// event writes a JSON-RPC message as an event of the stream.
func (h *heldCall) event(msg []byte) {
	_, _ = fmt.Fprintf(h.w, "event: message\ndata: %s\n\n", bytes.TrimSpace(msg))
	_ = h.rc.Flush()
}

// respond writes the response of the call: as an event if the stream started,
// otherwise as a JSON body with the given status and error code.
func (h *heldCall) respond(status int, code string, msg []byte) {
	if h.streaming {
		h.event(msg)
		return
	}
	writeRPC(h.w, status, code, msg)
}

// writer returns the writer that forwards the tool server's response: the
// response writer itself, or one that converts the response into an event of
// the stream that already started.
func (h *heldCall) writer() (http.ResponseWriter, func()) {
	if !h.streaming {
		return h.w, func() {}
	}
	sw := &streamWriter{held: h, header: http.Header{}}
	return sw, sw.finish
}

// awaitApproval holds a tool call that RequireApproval rules matched until a
// reviewer decides it. It returns nil when the call may proceed, with the
// approval used; otherwise the decision that denies it. The step records the
// approval.
func (p *Proxy) awaitApproval(r *http.Request, s *config.Snapshot, ref runRef, rn *run.Run, held *heldCall,
	d policy.Decision, step *event.Step) *event.Decision {
	if p.approvals == nil {
		return &event.Decision{Source: policy.SourceApproval, Policy: d.Policy, Rule: d.Rule, Matches: d.Matches,
			Reason: d.Reason + "; the tool call cannot be approved without the platform server"}
	}
	deny := func(reason string) *event.Decision {
		return &event.Decision{Source: policy.SourceApproval, Policy: d.Policy, Rule: d.Rule, Matches: d.Matches, Reason: reason}
	}
	ctx := r.Context()
	start := p.now()
	req := approval.Request{ToolServer: step.Server, Tool: step.Tool, Arguments: held.call.RawArguments, Rules: d.Approval}
	if !ref.ephemeral {
		req.Run, req.User = ref.id, eventUser(p.inbound.user(ref.id))
	}
	st, err := p.approvals.Request(ctx, req)
	if err != nil {
		p.log.Warn("requesting an approval failed", "server", step.Server, "tool", step.Tool, "error", err)
		return deny(d.Reason + "; the approval could not be requested: " + err.Error())
	}
	step.Approval = &event.Approval{ID: st.ID}
	defer func() {
		step.Approval.State = string(st.State)
		step.Approval.Reviewer, step.Approval.Reason = st.Reviewer, st.Reason
		step.Approval.WaitMS = p.now().Sub(start).Milliseconds()
	}()

	if st.State == recordsv1alpha1.ApprovalPending {
		held.keepalive(st.ID)
		st, err = p.waitForDecision(ctx, s, ref, rn, held, st)
		switch {
		case errors.Is(err, errAgentGone):
			return deny(fmt.Sprintf("%s: approval %s is pending", errAgentGone, st.ID))
		case err != nil:
			return deny(err.Error())
		}
	}

	switch st.State {
	case recordsv1alpha1.ApprovalApproved:
	case recordsv1alpha1.ApprovalDenied:
		return deny(fmt.Sprintf("%s denied this tool call (approval %s)%s", reviewerName(st.Reviewer), st.ID, reasonSuffix(st.Reason)))
	case recordsv1alpha1.ApprovalExpired:
		return deny(fmt.Sprintf("no reviewer decided this tool call in time (approval %s expired)", st.ID))
	case recordsv1alpha1.ApprovalCanceled:
		return deny(fmt.Sprintf("approval %s was canceled%s", st.ID, reasonSuffix(st.Reason)))
	default:
		return deny(fmt.Sprintf("approval %s is %s", st.ID, st.State))
	}
	if st.Used {
		return deny(fmt.Sprintf("approval %s was already used by another call", st.ID))
	}
	return nil
}

// useApproval marks the approval of a call that passed the run's limits as
// executed. Each approval allows a single execution.
func (p *Proxy) useApproval(ctx context.Context, step *event.Step, d policy.Decision) *event.Decision {
	st, err := p.approvals.Use(ctx, step.Approval.ID)
	if err == nil {
		return nil
	}
	reason := fmt.Sprintf("approval %s could not be used: %v", step.Approval.ID, err)
	if st.ID != "" {
		reason = fmt.Sprintf("approval %s can no longer be used: it is %s", st.ID, st.State)
		if st.Used {
			reason = fmt.Sprintf("approval %s was already used by another call", st.ID)
		}
	}
	return &event.Decision{Source: policy.SourceApproval, Policy: d.Policy, Rule: d.Rule, Matches: d.Matches, Reason: reason}
}

// waitForDecision waits until the approval is no longer pending, the agent
// closes the request, or the run or agent can no longer issue requests, in
// which case the approval is canceled.
func (p *Proxy) waitForDecision(ctx context.Context, s *config.Snapshot, ref runRef, rn *run.Run, held *heldCall,
	st approval.Status) (approval.Status, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		st  approval.Status
		err error
	}
	results := make(chan result, 1)
	go func() {
		current := st
		for {
			next, err := p.approvals.Wait(ctx, current.ID, approvalPoll)
			switch {
			case ctx.Err() != nil:
				return
			case err != nil:
				// The approval stays pending on the server; reads are
				// retried until it expires.
				if p.now().After(current.ExpiresAt.Add(approvalPoll)) {
					results <- result{current, fmt.Errorf("the state of approval %s could not be read: %w", current.ID, err)}
					return
				}
				p.log.Warn("reading an approval failed", "approval", current.ID, "error", err)
				select {
				case <-ctx.Done():
					return
				case <-time.After(approvalRetry):
				}
			case next.State != recordsv1alpha1.ApprovalPending:
				results <- result{next, nil}
				return
			default:
				current = next
			}
		}
	}()

	check := time.NewTicker(approvalCheck)
	defer check.Stop()
	lastKeepalive := p.now()
	for {
		select {
		case res := <-results:
			return res.st, res.err
		case <-ctx.Done():
			return st, errAgentGone
		case <-check.C:
		}
		if reason := p.heldDenial(s, ref, rn); reason != "" {
			cancelCtx, cancelReq := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if err := p.approvals.Cancel(cancelCtx, st.ID, reason); err != nil {
				p.log.Warn("canceling an approval failed", "approval", st.ID, "error", err)
			}
			cancelReq()
			st.State = recordsv1alpha1.ApprovalCanceled
			st.Reason = reason
			return st, nil
		}
		if p.now().Sub(lastKeepalive) >= approvalKeepalive {
			held.keepalive(st.ID)
			lastKeepalive = p.now()
		}
	}
}

// heldDenial returns why a held call can no longer proceed: its run was
// stopped, or the agent was suspended, quarantined or locked down.
func (p *Proxy) heldDenial(s *config.Snapshot, ref runRef, rn *run.Run) string {
	if current := p.cfg.Load(); current != nil {
		s = current
	}
	if d, denied := p.stateDenial(s); denied {
		return d.Reason
	}
	if !ref.ephemeral {
		if reason := p.tracker.StopReason(rn); reason != "" {
			return "run " + ref.id + " was stopped: " + reason
		}
	}
	return ""
}

func reviewerName(reviewer string) string {
	if reviewer == "" {
		return "A reviewer"
	}
	return "Reviewer " + reviewer
}

func reasonSuffix(reason string) string {
	if reason == "" {
		return ""
	}
	return ": " + reason
}

// streamWriter forwards a tool server's response to an event stream that
// already started: an event stream is relayed as is, and a JSON response
// becomes one event.
type streamWriter struct {
	held     *heldCall
	header   http.Header
	status   int
	relay    bool
	buf      bytes.Buffer
	overflow bool
}

const maxStreamedResponse = 16 << 20

func (s *streamWriter) Header() http.Header { return s.header }

func (s *streamWriter) WriteHeader(status int) {
	if s.status != 0 {
		return
	}
	s.status = status
	s.relay = status == http.StatusOK && isEventStream(s.header)
}

func (s *streamWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.WriteHeader(http.StatusOK)
	}
	if s.relay {
		return s.held.w.Write(b)
	}
	if s.buf.Len()+len(b) > maxStreamedResponse {
		s.overflow = true
		return len(b), nil
	}
	return s.buf.Write(b)
}

func (s *streamWriter) Flush() {
	if s.relay {
		_ = s.held.rc.Flush()
	}
}

// finish writes a buffered JSON response as an event, or an error event if
// the response was not a JSON-RPC message.
func (s *streamWriter) finish() {
	if s.relay {
		_ = s.held.rc.Flush()
		return
	}
	body := bytes.TrimSpace(s.buf.Bytes())
	if !s.overflow && len(body) > 0 && json.Valid(body) {
		s.held.event(body)
		return
	}
	msg := fmt.Sprintf("the tool server responded with status %d", s.status)
	if s.overflow {
		msg = fmt.Sprintf("the tool server's response exceeds %d bytes", maxStreamedResponse)
	}
	s.held.event(mcp.ErrorResponse(s.held.call.ID, mcp.CodeInternalError, msg))
}
