package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/duration"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

const (
	resourceApprovals   = "approvals"
	subresourceApproval = "approval"
	// maxDecisionReason bounds the reason of a reviewer's decision.
	maxDecisionReason = 1024
)

// registerApprovals adds the routes of approvals:
//
//	GET /approvals                                          list approvals (all namespaces)
//	GET /namespaces/{namespace}/approvals                   list approvals
//	GET /namespaces/{namespace}/approvals/{name}            get approvals
//	PUT /namespaces/{namespace}/approvals/{name}/approval   update approvals/approval
func (a *RecordsAPI) registerApprovals(mux *http.ServeMux) {
	p := RecordsPrefix
	mux.HandleFunc("GET "+p+"/"+resourceApprovals, a.listApprovals)
	mux.HandleFunc("GET "+p+"/namespaces/{namespace}/"+resourceApprovals, a.listApprovals)
	mux.HandleFunc("GET "+p+"/namespaces/{namespace}/"+resourceApprovals+"/{name}", a.getApproval)
	mux.HandleFunc("PUT "+p+"/namespaces/{namespace}/"+resourceApprovals+"/{name}/"+subresourceApproval, a.decideApproval)
}

func (a *RecordsAPI) listApprovals(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	q := r.URL.Query()
	if watch := q.Get("watch"); watch == "true" || watch == "1" {
		writeStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed, "watching approvals is not supported")
		return
	}
	if !a.authorize(w, r, authorizationv1.ResourceAttributes{Namespace: ns, Verb: "list", Resource: resourceApprovals}) ||
		unavailable(w, a.Approvals != nil) {
		return
	}
	query := store.ApprovalQuery{Namespace: ns, Cursor: q.Get("continue"), Limit: store.MaxPageSize}
	if v := q.Get("labelSelector"); v != "" {
		agent, err := agentFromSelector(v)
		if err != nil {
			writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, err.Error())
			return
		}
		query.Agent = agent
	}
	if v := q.Get("fieldSelector"); v != "" {
		state, err := approvalStateFromSelector(v)
		if err != nil {
			writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, err.Error())
			return
		}
		query.State = state
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "limit must be a non-negative integer")
			return
		}
		if n > 0 {
			query.Limit = min(n, store.MaxPageSize)
		}
	}
	page, err := a.Approvals.Store.ListApprovals(r.Context(), query)
	switch {
	case errors.Is(err, store.ErrInvalidCursor):
		writeStatus(w, http.StatusGone, metav1.StatusReasonExpired, "the continue token is invalid; restart the list")
		return
	case err != nil:
		a.log().Error("listing approvals failed", "namespace", ns, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "approvals could not be read")
		return
	}
	list := recordsv1alpha1.ApprovalList{
		TypeMeta: metav1.TypeMeta{Kind: "ApprovalList", APIVersion: recordsv1alpha1.GroupVersion.String()},
		ListMeta: metav1.ListMeta{Continue: page.Next},
		Items:    make([]recordsv1alpha1.Approval, 0, len(page.Approvals)),
	}
	for i := range page.Approvals {
		list.Items = append(list.Items, toApproval(&page.Approvals[i]))
	}
	if version, ok := tableVersion(r); ok {
		writeTable(w, approvalTable(version, list.Items, list.Continue, a.now()))
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// approvalStateFromSelector returns the state that a field selector selects,
// which is the only supported field selector.
func approvalStateFromSelector(s string) (recordsv1alpha1.ApprovalState, error) {
	sel, err := fields.ParseSelector(s)
	if err != nil {
		return "", fmt.Errorf("invalid field selector: %w", err)
	}
	reqs := sel.Requirements()
	if len(reqs) != 1 || reqs[0].Field != "status.state" || reqs[0].Operator == "!=" {
		return "", fmt.Errorf("unsupported field selector %q: only status.state=<state> is supported", s)
	}
	state := recordsv1alpha1.ApprovalState(reqs[0].Value)
	switch state {
	case recordsv1alpha1.ApprovalPending, recordsv1alpha1.ApprovalApproved, recordsv1alpha1.ApprovalDenied,
		recordsv1alpha1.ApprovalExpired, recordsv1alpha1.ApprovalCanceled:
		return state, nil
	}
	return "", fmt.Errorf("unknown approval state %q", reqs[0].Value)
}

func (a *RecordsAPI) getApproval(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	if !a.authorize(w, r, authorizationv1.ResourceAttributes{Namespace: ns, Verb: "get", Resource: resourceApprovals, Name: name}) ||
		unavailable(w, a.Approvals != nil) {
		return
	}
	ap, ok := a.readApproval(w, r, ns, name)
	if !ok {
		return
	}
	obj := toApproval(ap)
	if version, ok := tableVersion(r); ok {
		writeTable(w, approvalTable(version, []recordsv1alpha1.Approval{obj}, "", a.now()))
		return
	}
	writeJSON(w, http.StatusOK, obj)
}

func (a *RecordsAPI) readApproval(w http.ResponseWriter, r *http.Request, ns, name string) (*store.Approval, bool) {
	ap, err := a.Approvals.Store.GetApproval(r.Context(), ns, name)
	switch {
	case errors.Is(err, store.ErrApprovalNotFound):
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound,
			fmt.Sprintf("approvals.%s %q not found", recordsv1alpha1.GroupVersion.Group, name))
		return nil, false
	case err != nil:
		a.log().Error("reading an approval failed", "namespace", ns, "approval", name, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "the approval could not be read")
		return nil, false
	}
	return ap, true
}

// decideApproval records a reviewer's decision. The body is the Approval with
// status.state set to Approved or Denied and an optional status.reason, like
// the approval subresource of certificate signing requests.
func (a *RecordsAPI) decideApproval(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	attrs := authorizationv1.ResourceAttributes{Namespace: ns, Verb: "update", Resource: resourceApprovals,
		Subresource: subresourceApproval, Name: name}
	user, ok := a.authorizeUser(w, r, attrs)
	if !ok || unavailable(w, a.Approvals != nil) {
		return
	}
	var body recordsv1alpha1.Approval
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "invalid approval: "+err.Error())
		return
	}
	if body.Name != "" && body.Name != name {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "metadata.name does not match the approval")
		return
	}
	state := body.Status.State
	if state != recordsv1alpha1.ApprovalApproved && state != recordsv1alpha1.ApprovalDenied {
		writeStatus(w, http.StatusUnprocessableEntity, metav1.StatusReasonInvalid, "status.state must be Approved or Denied")
		return
	}
	if len(body.Status.Reason) > maxDecisionReason {
		writeStatus(w, http.StatusUnprocessableEntity, metav1.StatusReasonInvalid,
			fmt.Sprintf("status.reason is limited to %d bytes", maxDecisionReason))
		return
	}
	ap, ok := a.readApproval(w, r, ns, name)
	if !ok {
		return
	}
	if reason := ineligibleReviewer(user, ap); reason != "" {
		writeStatus(w, http.StatusForbidden, metav1.StatusReasonForbidden,
			fmt.Sprintf("approvals.%s %q is forbidden: %s", recordsv1alpha1.GroupVersion.Group, name, reason))
		return
	}
	ctx := r.Context()
	decided, err := a.Approvals.Store.DecideApproval(ctx, ns, name, state == recordsv1alpha1.ApprovalApproved, user.Name, body.Status.Reason)
	switch {
	case errors.Is(err, store.ErrApprovalNotPending):
		writeStatus(w, http.StatusConflict, metav1.StatusReasonConflict,
			fmt.Sprintf("approvals.%s %q is %s and can no longer be decided", recordsv1alpha1.GroupVersion.Group, name, decided.State))
		return
	case err != nil:
		a.log().Error("deciding an approval failed", "namespace", ns, "approval", name, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "the decision could not be recorded")
		return
	}
	a.log().Info("approval decided", "namespace", ns, "approval", name, "agent", decided.Agent, "state", decided.State)
	a.Approvals.changed(ctx, decided)
	writeJSON(w, http.StatusOK, toApproval(decided))
}

// ineligibleReviewer returns why a user may not decide an approval, or "" if
// they may. The agent's own service account may never decide, and every rule
// that lists reviewers must list the user or one of their groups.
func ineligibleReviewer(u *User, ap *store.Approval) string {
	if ap.ServiceAccount != "" && u.Name == "system:serviceaccount:"+ap.Namespace+":"+ap.ServiceAccount {
		return "the agent's service account cannot decide its own tool calls"
	}
	for _, rule := range ap.Rules {
		if len(rule.Reviewers) == 0 {
			continue
		}
		if !slices.ContainsFunc(rule.Reviewers, func(rv kapv1alpha1.Reviewer) bool {
			return (rv.Kind == kapv1alpha1.ReviewerKindUser && rv.Name == u.Name) ||
				(rv.Kind == kapv1alpha1.ReviewerKindGroup && slices.Contains(u.Groups, rv.Name))
		}) {
			return fmt.Sprintf("user %q is not a reviewer of policy %s rule %q", u.Name, rule.Policy, rule.Rule)
		}
	}
	return ""
}

func toApproval(ap *store.Approval) recordsv1alpha1.Approval {
	obj := recordsv1alpha1.Approval{
		TypeMeta: metav1.TypeMeta{Kind: "Approval", APIVersion: recordsv1alpha1.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{
			Name:              ap.ID,
			Namespace:         ap.Namespace,
			CreationTimestamp: metav1.NewTime(ap.CreatedAt),
			Labels:            map[string]string{recordsv1alpha1.AgentLabel: ap.Agent},
		},
		Spec: recordsv1alpha1.ApprovalSpec{
			Agent:            ap.Agent,
			Run:              ap.Run,
			User:             ap.User,
			Pod:              ap.Pod,
			ToolServer:       ap.ToolServer,
			Tool:             ap.Tool,
			Arguments:        ap.Arguments,
			ArgumentsOmitted: ap.ArgumentsOmitted,
			Rules:            ap.Rules,
			Timeout:          metav1.Duration{Duration: ap.Timeout},
		},
		Status: recordsv1alpha1.ApprovalStatus{
			State:     ap.State,
			ExpiresAt: metav1.NewTime(ap.ExpiresAt),
			Reviewer:  ap.Reviewer,
			Reason:    ap.Reason,
		},
	}
	if obj.Spec.Rules == nil {
		obj.Spec.Rules = []recordsv1alpha1.ApprovalRule{}
	}
	if ap.DecidedAt != nil {
		t := metav1.NewTime(*ap.DecidedAt)
		obj.Status.DecidedAt = &t
	}
	if ap.UsedAt != nil {
		t := metav1.NewTime(*ap.UsedAt)
		obj.Status.UsedAt = &t
	}
	return obj
}

func approvalTable(version string, items []recordsv1alpha1.Approval, cont string, now time.Time) *metav1.Table {
	t := &metav1.Table{
		TypeMeta: metav1.TypeMeta{Kind: "Table", APIVersion: "meta.k8s.io/" + version},
		ListMeta: metav1.ListMeta{Continue: cont},
		ColumnDefinitions: []metav1.TableColumnDefinition{
			{Name: "Name", Type: "string", Format: "name", Description: "The approval ID."},
			{Name: "Agent", Type: "string", Description: "The agent that issued the tool call."},
			{Name: "Tool", Type: "string", Description: "The tool server and tool."},
			{Name: "State", Type: "string", Description: "Pending, Approved, Denied, Expired or Canceled."},
			{Name: "Reviewer", Type: "string", Description: "The user who decided the call."},
			{Name: "Expires", Type: "string", Description: "Time until a pending call expires or an approved call can no longer be executed."},
			{Name: "Age", Type: "string", Description: "Time since the call was held."},
			{Name: "Run", Type: "string", Priority: 1, Description: "The run of the tool call."},
			{Name: "Reason", Type: "string", Priority: 1, Description: "The reason of the decision."},
			{Name: "User", Type: "string", Priority: 1, Description: "The user that the run acts for."},
		},
		Rows: []metav1.TableRow{},
	}
	for i := range items {
		ap := &items[i]
		expires := "-"
		if ap.Status.UsedAt == nil && (ap.Status.State == recordsv1alpha1.ApprovalPending || ap.Status.State == recordsv1alpha1.ApprovalApproved) {
			expires = duration.HumanDuration(max(ap.Status.ExpiresAt.Sub(now), 0))
		}
		reviewer := ap.Status.Reviewer
		if reviewer == "" {
			reviewer = "-"
		}
		state := string(ap.Status.State)
		if ap.Status.UsedAt != nil {
			state += " (used)"
		}
		meta, _ := json.Marshal(metav1.PartialObjectMetadata{
			TypeMeta:   metav1.TypeMeta{Kind: "PartialObjectMetadata", APIVersion: "meta.k8s.io/" + version},
			ObjectMeta: ap.ObjectMeta,
		})
		t.Rows = append(t.Rows, metav1.TableRow{
			Cells: []any{ap.Name, ap.Spec.Agent, ap.Spec.ToolServer + "/" + ap.Spec.Tool, state, reviewer, expires,
				duration.HumanDuration(now.Sub(ap.CreationTimestamp.Time)), ap.Spec.Run, ap.Status.Reason, userCell(ap.Spec.User)},
			Object: runtime.RawExtension{Raw: meta},
		})
	}
	return t
}
