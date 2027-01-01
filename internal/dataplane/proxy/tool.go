package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"strings"
	"time"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/mcp"
	"github.com/MinhQuang02/kube-agent-platform/internal/oidc"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// serveTool governs a request to the MCP endpoint of a tool server.
//
// Every tools/call request is authorized and counted against the limits of its
// run; a denied call is answered by the proxy with a tool result that reports
// the reason. tools/list results are filtered to the granted tools. All other
// messages, and GET and DELETE requests that manage streams and sessions, are
// relayed unchanged once the agent is known to be allowed to use the server.
func (p *Proxy) serveTool(w http.ResponseWriter, r *http.Request) {
	start := p.now()
	s := p.cfg.Load()
	if s == nil {
		http.Error(w, "the data plane is not configured yet", http.StatusServiceUnavailable)
		return
	}
	name := r.PathValue("server")
	srv := s.ToolServers[name]
	access := p.serverAccess(s, name, srv)
	if !staysBelow(r.PathValue("path")) {
		writeRPC(w, http.StatusBadRequest, codeBadRequest,
			mcp.ErrorResponse(nil, mcp.CodeInvalidRequest, "the path must stay below the URL of the tool server"))
		return
	}

	if r.Method != http.MethodPost {
		if r.Method != http.MethodGet && r.Method != http.MethodDelete {
			// A tool server may not check the method of a request that carries a
			// tool call.
			w.Header().Set("Allow", "GET, POST, DELETE")
			writeRPC(w, http.StatusMethodNotAllowed, codeBadRequest,
				mcp.ErrorResponse(nil, mcp.CodeInvalidRequest, "the MCP transport uses GET, POST and DELETE requests only"))
			return
		}
		if !access.Allowed {
			writeRPC(w, http.StatusForbidden, codeDenied, mcp.ErrorResponse(nil, mcp.CodeInvalidRequest, access.Reason))
			return
		}
		p.forwardSession(w, r, s, srv, nil, nil)
		return
	}

	body, err := readBody(r, p.maxBody)
	if err != nil {
		writeRPC(w, http.StatusBadRequest, codeBadRequest, mcp.ErrorResponse(nil, mcp.CodeInvalidRequest, err.Error()))
		return
	}
	msgs, batch, err := mcp.ParseRequest(body)
	if err != nil {
		writeRPC(w, http.StatusBadRequest, codeBadRequest, mcp.ErrorResponse(nil, mcp.CodeParseError, err.Error()))
		return
	}
	calls, err := mcp.ToolCalls(msgs)
	if err != nil {
		writeRPC(w, http.StatusBadRequest, codeBadRequest, mcp.ErrorResponse(firstID(msgs), mcp.CodeInvalidRequest, err.Error()))
		return
	}
	if batch && len(calls) > 0 {
		writeRPC(w, http.StatusBadRequest, codeBadRequest, mcp.ErrorResponse(nil, mcp.CodeInvalidRequest, mcp.ErrBatchNotSupported.Error()))
		return
	}

	if len(calls) == 0 {
		if !access.Allowed {
			writeRPC(w, http.StatusForbidden, codeDenied, mcp.ErrorResponse(firstID(msgs), mcp.CodeInvalidRequest, access.Reason))
			return
		}
		p.forwardSession(w, r, s, srv, body, msgs)
		return
	}
	p.serveToolCall(w, r, s, srv, body, &calls[0], access, start)
}

// forwardSession relays a request that is not a tool call.
func (p *Proxy) forwardSession(w http.ResponseWriter, r *http.Request, s *config.Snapshot, srv *config.ToolServer, body []byte, msgs []mcp.Message) {
	token, denial, err := p.sessionUserToken(r, s, srv)
	switch {
	case denial != nil:
		writeRPC(w, http.StatusForbidden, codeUserRequired, mcp.ErrorResponse(firstID(msgs), mcp.CodeInvalidRequest, denial.Reason))
		return
	case err != nil:
		writeRPC(w, http.StatusServiceUnavailable, codeIdentityUnavailable, mcp.ErrorResponse(firstID(msgs), mcp.CodeInternalError, noUserToken))
		return
	}
	p.forwardTool(w, r, s, srv, body, toolExchange{listIDs: mcp.ToolsListIDs(msgs), userToken: token})
}

// noUserToken is the answer to a request that failed because the identity
// provider could not be used.
const noUserToken = "the platform could not obtain a token of the user for the tool server"

func (p *Proxy) serveToolCall(w http.ResponseWriter, r *http.Request, s *config.Snapshot, srv *config.ToolServer,
	body []byte, call *mcp.ToolCall, access event.Decision, start time.Time) {
	name := r.PathValue("server")
	step := p.newStep(s, event.KindToolCall, start)
	step.Server, step.Tool = name, call.Name
	ref := p.resolveRun(r.Header, s)
	step.RunID = ref.id
	if ref.ephemeral {
		defer p.EndRun(ref.id)
	}
	if args, err := json.Marshal(call.Arguments); err == nil {
		step.Request = capture(s, args)
	}

	held := newHeldCall(w, r, call)
	deny := func(d event.Decision) {
		step.Decision = d
		code := codeDenied
		switch d.Source {
		case policy.SourceLimit:
			code = codeLimitExceeded
		case policy.SourceApproval:
			code = codeNotApproved
		case policy.SourceUser:
			code = codeUserRequired
		}
		held.respond(http.StatusOK, code, mcp.DeniedResult(call.ID, "The platform denied this tool call: "+d.Reason))
		p.emit(step, start)
	}
	if !access.Allowed {
		deny(access)
		return
	}
	rn, done := p.tracker.Begin(ref.id)
	defer done()
	d := policy.Authorize(s.Capabilities, s.Policies, policy.Input{
		Agent: s.Agent,
		Run:   p.runState(rn),
		Request: policy.Request{
			Operation: kapv1alpha1.OperationToolCall,
			Server:    name,
			Tool:      call.Name,
			Arguments: call.Arguments,
		},
	})
	var user *oidc.Token
	if srv.User != nil && (d.Allowed || d.Source == policy.SourceApproval) {
		// A reviewer is not asked about a call that cannot proceed.
		var denial *event.Decision
		if user, denial = p.userDenial(s, srv, ref); denial != nil {
			denial.Matches = d.Matches
			deny(*denial)
			return
		}
	}
	approved := false
	if !d.Allowed && d.Source == policy.SourceApproval && len(d.Approval) > 0 {
		if denial := p.awaitApproval(r, s, ref, rn, held, d, step); denial != nil {
			deny(*denial)
			return
		}
		approved = true
		d.Allowed, d.Source, d.Reason, d.Policy, d.Rule = true, "", "", "", ""
	}
	if !d.Allowed {
		deny(event.FromPolicy(d))
		return
	}
	step.Decision = event.FromPolicy(d)
	if err := p.tracker.AdmitToolCall(rn, name, call.Name, call.Arguments); err != nil {
		deny(limitDecision(err))
		return
	}
	userToken := ""
	if user != nil {
		token, denial, err := p.exchangeUser(r.Context(), s, user, srv.User.Target, "tool server "+srv.Name)
		switch {
		case denial != nil:
			denial.Matches = d.Matches
			deny(*denial)
			return
		case err != nil:
			step.StatusCode, step.Error = http.StatusServiceUnavailable, "token of the user unavailable: "+err.Error()
			held.respond(http.StatusServiceUnavailable, codeIdentityUnavailable, mcp.ErrorResponse(call.ID, mcp.CodeInternalError, noUserToken))
			p.emit(step, start)
			return
		}
		userToken = token
	}
	if approved {
		if denial := p.useApproval(r.Context(), step, d); denial != nil {
			deny(*denial)
			return
		}
	}

	var observer *mcp.ResultObserver
	out, finish := held.writer()
	p.forwardTool(out, r, s, srv, body, toolExchange{step: step, callID: call.ID, observer: &observer, run: ref.id, userToken: userToken})
	finish()
	if observer != nil {
		if out := observer.Outcome(); out.Found {
			step.ToolResultErr = out.Failed()
			if len(out.Error) > 0 {
				step.Response = capture(s, out.Error)
			} else {
				step.Response = capture(s, out.Result)
			}
		}
	}
	p.emit(step, start)
}

// serverAccess decides whether the agent may use a tool server at all.
func (p *Proxy) serverAccess(s *config.Snapshot, name string, srv *config.ToolServer) event.Decision {
	if srv == nil || !s.Capabilities.GrantsServer(name) {
		return event.Decision{Source: policy.SourceCapability, Reason: fmt.Sprintf("tool server %q is not granted to the agent", name)}
	}
	if d, denied := p.stateDenial(s); denied {
		return d
	}
	return event.Decision{Allowed: true}
}

// toolExchange carries the state of one relayed MCP request.
type toolExchange struct {
	// listIDs are the ids of tools/list requests whose results are filtered.
	listIDs map[string]bool
	// step and callID are set for a tools/call request.
	step   *event.Step
	callID json.RawMessage
	// observer receives the response of the tools/call request; it is set by
	// forwardTool once the response arrives.
	observer **mcp.ResultObserver
	// run is the run of a tools/call request.
	run string
	// userToken is the token of the user on whose behalf the request is made, if
	// any.
	userToken string
}

func (p *Proxy) forwardTool(w http.ResponseWriter, r *http.Request, s *config.Snapshot, srv *config.ToolServer,
	body []byte, x toolExchange) {
	target := *srv.URL
	if extra := strings.TrimPrefix(r.PathValue("path"), "/"); extra != "" {
		target.Path = srv.URL.Path + "/" + extra
	}
	target.RawQuery = r.URL.RawQuery
	allowed := func(tool string) bool { return s.Capabilities.GrantsTool(srv.Name, tool) }

	var identityToken string
	if srv.IdentityHeader != "" {
		token, err := p.identityToken(r, s, srv, x)
		if err != nil {
			p.log.Warn("no identity token for a tool server", "server", srv.Name, "error", err)
			if x.step != nil {
				x.step.Error = "identity token unavailable: " + err.Error()
				x.step.StatusCode = http.StatusServiceUnavailable
			}
			writeRPC(w, http.StatusServiceUnavailable, codeIdentityUnavailable,
				mcp.ErrorResponse(x.callID, mcp.CodeInternalError, "the platform could not obtain an identity token for the tool server"))
			return
		}
		identityToken = token
	}

	rp := &httputil.ReverseProxy{
		Transport: p.transport,
		// Event streams and responses of unknown length are flushed as they
		// arrive; other responses are written at once.
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = &target
			pr.Out.Host = target.Host
			prepareOutbound(pr.Out.Header)
			if srv.Credential != "" {
				pr.Out.Header.Set("Authorization", "Bearer "+srv.Credential)
			}
			if identityToken != "" {
				setToken(pr.Out.Header, srv.IdentityHeader, identityToken)
			}
			if srv.User != nil {
				setToken(pr.Out.Header, srv.User.Header, x.userToken)
			}
			// Requests other than POST carry no message, and are relayed
			// without a body.
			replaceBody(pr.Out, body)
		},
		ModifyResponse: func(resp *http.Response) error {
			if x.step != nil {
				x.step.StatusCode = resp.StatusCode
			}
			if resp.StatusCode != http.StatusOK {
				return nil
			}
			stream := isEventStream(resp.Header)
			if len(x.listIDs) > 0 {
				if stream {
					resp.Body = newStreamFilter(resp.Body, x.listIDs, allowed)
					resp.ContentLength = -1
					resp.Header.Del("Content-Length")
				} else if err := filterToolList(resp, x.listIDs, allowed); err != nil {
					return err
				}
			}
			if x.observer != nil {
				o := mcp.NewResultObserver(x.callID, stream)
				*x.observer = o
				resp.Body = teeBody(resp.Body, o)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			if x.step != nil {
				x.step.Error = err.Error()
				x.step.StatusCode = http.StatusBadGateway
			}
			writeRPC(w, http.StatusBadGateway, codeUpstream, mcp.ErrorResponse(x.callID, mcp.CodeInternalError, "the tool server could not be reached"))
		},
	}
	rp.ServeHTTP(w, r)
}

// identityToken returns the identity token of a request to a tool server: for
// a tool call, of the call's run; otherwise of the request's run, if it belongs
// to one.
func (p *Proxy) identityToken(r *http.Request, s *config.Snapshot, srv *config.ToolServer, x toolExchange) (string, error) {
	if p.tokens == nil {
		return "", errors.New("identity tokens are not available without the platform server")
	}
	run := x.run
	if x.step == nil {
		if ref := p.resolveRun(r.Header, s); !ref.ephemeral {
			run = ref.id
		}
	}
	return p.tokens.Token(r.Context(), srv.Name, run)
}

func filterToolList(resp *http.Response, ids map[string]bool, allowed func(string) bool) error {
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	_ = resp.Body.Close()
	if err != nil {
		return err
	}
	filtered := mcp.RewriteJSON(body, ids, allowed)
	resp.Body = io.NopCloser(bytes.NewReader(filtered))
	resp.ContentLength = int64(len(filtered))
	resp.Header.Set("Content-Length", fmt.Sprint(len(filtered)))
	return nil
}

// streamFilter relays an event stream through an SSERewriter. Read returns
// data as soon as an event is complete, so streaming latency is preserved.
type streamFilter struct {
	src io.ReadCloser
	rw  *mcp.SSERewriter
	out bytes.Buffer
	buf []byte
	eof bool
}

func newStreamFilter(src io.ReadCloser, ids map[string]bool, allowed func(string) bool) *streamFilter {
	f := &streamFilter{src: src, buf: make([]byte, 32<<10)}
	f.rw = mcp.NewSSERewriter(&f.out, ids, allowed)
	return f
}

func (f *streamFilter) Read(p []byte) (int, error) {
	for f.out.Len() == 0 {
		if f.eof {
			return 0, io.EOF
		}
		n, err := f.src.Read(f.buf)
		if n > 0 {
			if _, werr := f.rw.Write(f.buf[:n]); werr != nil {
				return 0, werr
			}
		}
		switch {
		case err == io.EOF:
			f.eof = true
			if ferr := f.rw.Flush(); ferr != nil {
				return 0, ferr
			}
		case err != nil:
			return 0, err
		}
	}
	return f.out.Read(p)
}

func (f *streamFilter) Close() error { return f.src.Close() }

func firstID(msgs []mcp.Message) json.RawMessage {
	for i := range msgs {
		if len(msgs[i].ID) > 0 {
			return msgs[i].ID
		}
	}
	return nil
}

// Values of the X-Kap-Error header, shared with the model proxy.
const (
	codeDenied        = "kap_denied"
	codeLimitExceeded = "kap_run_limit_exceeded"
	codeBadRequest    = "kap_bad_request"
	codeUpstream      = "kap_upstream_error"
	// codeBusy reports that the pod works on as many runs as it may.
	codeBusy = "kap_busy"
	// codeIdentityUnavailable reports that an identity could not be verified, or
	// that no token could be obtained for a server that requires one.
	codeIdentityUnavailable = "kap_identity_unavailable"
	// codeUnauthenticated reports an inbound request without a valid token of a
	// user.
	codeUnauthenticated = "kap_unauthenticated"
	// codeUserRequired reports a request that the agent may only make on behalf
	// of a user, and that has none or one for whom the agent may not act.
	codeUserRequired = "kap_user_required"
	// codeNotApproved reports a tool call that required approval and was
	// not approved.
	codeNotApproved = "kap_not_approved"
)

func writeRPC(w http.ResponseWriter, status int, code string, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Kap-Error", code)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
