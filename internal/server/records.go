package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/util/duration"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// RunStore reads recorded runs.
type RunStore interface {
	ListRuns(ctx context.Context, q store.RunQuery) (store.RunPage, error)
	GetRun(ctx context.Context, namespace, agent, id string) (*store.Run, error)
	Steps(ctx context.Context, r *store.Run, limit int) ([]event.Step, error)
}

// AuditStore reads audit chains.
type AuditStore interface {
	AuditRecords(ctx context.Context, namespace, agent string, from int64, limit int) ([]audit.Record, error)
	AuditCheckpoints(ctx context.Context, namespace, agent string) ([]audit.Checkpoint, error)
	RetainedSince(ctx context.Context) (time.Time, error)
}

// UserAuthenticator authenticates the users of the records API.
type UserAuthenticator interface {
	Authenticate(r *http.Request) (*User, error)
}

// RecordsAPI serves the records.kap.dev API: the recorded runs of agents and
// their audit chains. Requests are authorized with the cluster's RBAC rules
// for the API's resources, the same attributes the Kubernetes API server
// authorizes before it proxies them:
//
//	GET /runs                                              list runs (all namespaces)
//	GET /namespaces/{namespace}/runs                       list runs
//	GET /namespaces/{namespace}/runs/{run}                 get runs
//	GET /namespaces/{namespace}/agents/{agent}/runs        get agents/runs
//	GET /namespaces/{namespace}/agents/{agent}/runs/{run}  get agents/runs
//	POST /namespaces/{namespace}/runs/{run}/scores         create runs/scores
//	GET /namespaces/{namespace}/agents/{agent}/audit       get agents/audit
//	GET /steps                                             list steps (all namespaces)
//	GET /namespaces/{namespace}/steps                      list steps
//	GET /namespaces/{namespace}/agents/{agent}/steps       get agents/steps
//	GET /agentsummaries                                    list agentsummaries
//	GET /namespaces/{namespace}/agentsummaries             list agentsummaries
//	GET /namespaces/{namespace}/agentsummaries/{name}      get agentsummaries
//	GET /agentaccesses                                     list agentaccesses
//	GET /namespaces/{namespace}/agentaccesses              list agentaccesses
//	GET /namespaces/{namespace}/agentaccesses/{name}       get agentaccesses
//	GET /activityintervals                                 list activityintervals (all namespaces)
//	GET /namespaces/{namespace}/activityintervals          list activityintervals
//	GET /approvals                                         list approvals (all namespaces)
//	GET /namespaces/{namespace}/approvals                  list approvals
//	GET /namespaces/{namespace}/approvals/{name}           get approvals
//	PUT /namespaces/{namespace}/approvals/{name}/approval  update approvals/approval
//	GET /anomalies                                         list anomalies (all namespaces)
//	GET /namespaces/{namespace}/anomalies                  list anomalies
//	GET /namespaces/{namespace}/anomalies/{name}           get anomalies
//	POST /namespaces/{namespace}/policysimulations         create policysimulations, list steps
type RecordsAPI struct {
	Users  UserAuthenticator
	Access *AccessAuthorizer
	// Agents reads the platform's objects, governed pods and RBAC objects.
	Agents client.Reader
	// Runs, Steps, Audit, Fleet and AccessUse are nil if recording is not
	// configured.
	Runs      RunStore
	Steps     StepStore
	Audit     AuditStore
	Fleet     FleetStore
	AccessUse AccessStore
	// AccessPeriod is the observation period of access graphs;
	// DefaultAccessPeriod if zero.
	AccessPeriod time.Duration
	// Approvals serves approvals; nil if recording is not configured.
	Approvals *Approvals
	// Scores records the scores of runs; nil if recording is not configured.
	Scores *Scores
	// Anomalies serves anomalies; nil if recording is not configured.
	Anomalies AnomalyStore
	// Simulations evaluates policies against recorded steps; nil if recording is
	// not configured.
	Simulations *Simulations
	Logger      *slog.Logger
	Now         func() time.Time
}

// Register adds the API's routes to mux.
func (a *RecordsAPI) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+recordsGroupPath, a.group)
	handleRecords(mux, "GET", "", a.resources)
	handleRecords(mux, "GET", "/runs", a.listRuns)
	handleRecords(mux, "GET", "/namespaces/{namespace}/runs", a.listRuns)
	handleRecords(mux, "GET", "/namespaces/{namespace}/runs/{run}", a.getRun)
	handleRecords(mux, "GET", "/namespaces/{namespace}/agents/{agent}/runs", a.listRuns)
	handleRecords(mux, "GET", "/namespaces/{namespace}/agents/{agent}/runs/{run}", a.getRun)
	handleRecords(mux, "GET", "/namespaces/{namespace}/agents/{agent}/audit", a.auditChain)
	handleRecords(mux, "GET", "/"+resourceSteps, a.listSteps)
	handleRecords(mux, "GET", "/namespaces/{namespace}/"+resourceSteps, a.listSteps)
	handleRecords(mux, "GET", "/namespaces/{namespace}/agents/{agent}/"+subresourceSteps, a.listSteps)
	handleRecords(mux, "GET", "/"+resourceSummaries, a.listSummaries)
	handleRecords(mux, "GET", "/namespaces/{namespace}/"+resourceSummaries, a.listSummaries)
	handleRecords(mux, "GET", "/namespaces/{namespace}/"+resourceSummaries+"/{name}", a.getSummary)
	handleRecords(mux, "GET", "/"+resourceAccesses, a.listAccesses)
	handleRecords(mux, "GET", "/namespaces/{namespace}/"+resourceAccesses, a.listAccesses)
	handleRecords(mux, "GET", "/namespaces/{namespace}/"+resourceAccesses+"/{name}", a.getAccess)
	a.registerScores(mux)
	a.registerApprovals(mux)
	a.registerAnomalies(mux)
	a.registerActivity(mux)
	a.registerSimulations(mux)
	mux.HandleFunc(recordsGroupPath+"/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed,
				"the records API supports only reads, the scores of runs, the decisions of approvals and policy simulations")
			return
		}
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound, "the server could not find the requested resource")
	})
}

const (
	resourceRuns   = "runs"
	resourceAgents = "agents"
	subresourceRun = "runs"
	subresourceAud = "audit"
)

func (a *RecordsAPI) group(w http.ResponseWriter, _ *http.Request) {
	versions := make([]metav1.GroupVersionForDiscovery, 0, len(recordsVersions))
	for _, v := range recordsVersions {
		versions = append(versions, metav1.GroupVersionForDiscovery{GroupVersion: recordsv1beta1.GroupVersion.Group + "/" + v, Version: v})
	}
	writeJSON(w, http.StatusOK, metav1.APIGroup{
		TypeMeta:         metav1.TypeMeta{Kind: "APIGroup", APIVersion: "v1"},
		Name:             recordsv1beta1.GroupVersion.Group,
		Versions:         versions,
		PreferredVersion: versions[0],
	})
}

func (a *RecordsAPI) resources(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, metav1.APIResourceList{
		TypeMeta:     metav1.TypeMeta{Kind: "APIResourceList", APIVersion: "v1"},
		GroupVersion: recordsv1beta1.GroupVersion.Group + "/" + recordsVersion(r),
		APIResources: []metav1.APIResource{
			{Name: resourceRuns, SingularName: "run", Namespaced: true, Kind: "Run", Verbs: []string{"get", "list"}},
			{Name: resourceRuns + "/" + subresourceScores, Namespaced: true, Kind: "RunScore", Verbs: []string{"create"}},
			{Name: resourceAgents + "/" + subresourceRun, Namespaced: true, Kind: "Run", Verbs: []string{"get"}},
			{Name: resourceAgents + "/" + subresourceAud, Namespaced: true, Kind: "AuditChain", Verbs: []string{"get"}},
			{Name: resourceSummaries, SingularName: "agentsummary", Namespaced: true, Kind: "AgentSummary", Verbs: []string{"get", "list"}},
			{Name: resourceAccesses, SingularName: "agentaccess", Namespaced: true, Kind: "AgentAccess", Verbs: []string{"get", "list"}},
			{Name: resourceSteps, SingularName: "step", Namespaced: true, Kind: "Step", Verbs: []string{"list"}},
			{Name: resourceAgents + "/" + subresourceSteps, Namespaced: true, Kind: "StepList", Verbs: []string{"get"}},
			{Name: resourceApprovals, SingularName: "approval", Namespaced: true, Kind: "Approval", Verbs: []string{"get", "list"}},
			{Name: resourceApprovals + "/" + subresourceApproval, Namespaced: true, Kind: "Approval", Verbs: []string{"update"}},
			{Name: resourceAnomalies, SingularName: "anomaly", Namespaced: true, Kind: "Anomaly", Verbs: []string{"get", "list"}},
			{Name: resourceActivity, SingularName: "activityinterval", Namespaced: true, Kind: "ActivityInterval", Verbs: []string{"list"}},
			{Name: resourceSimulations, SingularName: "policysimulation", Namespaced: true, Kind: "PolicySimulation", Verbs: []string{"create"}},
		},
	})
}

func (a *RecordsAPI) log() *slog.Logger {
	if a.Logger != nil {
		return a.Logger
	}
	return slog.Default()
}

func (a *RecordsAPI) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// authorize authenticates the request and checks that the user may perform
// the action described by attrs. It writes the error response and returns
// false if not.
func (a *RecordsAPI) authorize(w http.ResponseWriter, r *http.Request, attrs authorizationv1.ResourceAttributes) bool {
	_, ok := a.authorizeUser(w, r, attrs)
	return ok
}

// authorizeUser is authorize that also returns the authenticated user.
func (a *RecordsAPI) authorizeUser(w http.ResponseWriter, r *http.Request, attrs authorizationv1.ResourceAttributes) (*User, bool) {
	if attrs.Namespace != "" {
		if msgs := validation.IsDNS1123Label(attrs.Namespace); len(msgs) > 0 {
			writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "invalid namespace: "+strings.Join(msgs, "; "))
			return nil, false
		}
	}
	if attrs.Resource == resourceAgents || ((attrs.Resource == resourceSummaries || attrs.Resource == resourceAccesses) && attrs.Name != "") {
		if msgs := validation.IsDNS1123Subdomain(attrs.Name); len(msgs) > 0 {
			writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "invalid agent name: "+strings.Join(msgs, "; "))
			return nil, false
		}
	}
	user, err := a.Users.Authenticate(r)
	if err != nil {
		if errors.Is(err, ErrUnauthenticated) {
			writeStatus(w, http.StatusUnauthorized, metav1.StatusReasonUnauthorized, err.Error())
		} else {
			a.log().Error("authenticating API request failed", "error", err)
			writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "the request could not be authenticated")
		}
		return nil, false
	}
	attrs.Group, attrs.Version = recordsv1beta1.GroupVersion.Group, recordsVersion(r)
	allowed, err := a.Access.Allowed(r.Context(), user, attrs)
	if err != nil {
		a.log().Error("authorizing API request failed", "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "the request could not be authorized")
		return nil, false
	}
	if !allowed {
		writeStatus(w, http.StatusForbidden, metav1.StatusReasonForbidden, forbiddenMessage(user, attrs))
		return nil, false
	}
	return user, true
}

// forbiddenMessage describes a denied request like the Kubernetes API server.
func forbiddenMessage(u *User, attrs authorizationv1.ResourceAttributes) string {
	resource := attrs.Resource
	if attrs.Subresource != "" {
		resource += "/" + attrs.Subresource
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s.%s", attrs.Resource, attrs.Group)
	if attrs.Name != "" {
		fmt.Fprintf(&b, " %q", attrs.Name)
	}
	fmt.Fprintf(&b, " is forbidden: User %q cannot %s resource %q in API group %q", u.Name, attrs.Verb, resource, attrs.Group)
	if attrs.Namespace != "" {
		fmt.Fprintf(&b, " in the namespace %q", attrs.Namespace)
	} else {
		b.WriteString(" at the cluster scope")
	}
	return b.String()
}

// unavailable writes the response for a request that needs recording when it
// is not configured, and returns true in that case.
func unavailable(w http.ResponseWriter, configured bool) bool {
	if !configured {
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "run recording is not configured on this server")
	}
	return !configured
}

func (a *RecordsAPI) listRuns(w http.ResponseWriter, r *http.Request) {
	ns, agent := r.PathValue("namespace"), r.PathValue("agent")
	q := r.URL.Query()
	if watch := q.Get("watch"); watch == "true" || watch == "1" {
		writeStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed, "watching runs is not supported")
		return
	}
	attrs := authorizationv1.ResourceAttributes{Namespace: ns, Verb: "list", Resource: resourceRuns}
	if agent != "" {
		attrs = authorizationv1.ResourceAttributes{Namespace: ns, Verb: "get", Resource: resourceAgents, Subresource: subresourceRun, Name: agent}
	}
	if !a.authorize(w, r, attrs) || unavailable(w, a.Runs != nil) {
		return
	}
	query := store.RunQuery{Namespace: ns, Agent: agent, Cursor: q.Get("continue"), Limit: store.MaxPageSize}
	empty := false
	if v := q.Get("labelSelector"); v != "" {
		selected, err := agentFromSelector(v)
		if err != nil {
			writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, err.Error())
			return
		}
		if agent != "" && selected != "" && selected != agent {
			empty = true
		} else if selected != "" {
			query.Agent = selected
		}
	}
	if err := selectRuns(&query, q.Get("fieldSelector")); err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, err.Error())
		return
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
	if v := q.Get("since"); v != "" {
		since, err := a.parseSince(v)
		if err != nil {
			writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, err.Error())
			return
		}
		query.Since = since
	}
	list := recordsv1beta1.RunList{
		TypeMeta: metav1.TypeMeta{Kind: "RunList", APIVersion: recordsv1beta1.GroupVersion.String()},
		Items:    []recordsv1beta1.Run{},
	}
	if !empty {
		page, err := a.Runs.ListRuns(r.Context(), query)
		switch {
		case errors.Is(err, store.ErrInvalidCursor):
			writeStatus(w, http.StatusGone, metav1.StatusReasonExpired, "the continue token is invalid; restart the list")
			return
		case err != nil:
			a.log().Error("listing runs failed", "namespace", ns, "error", err)
			writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "runs could not be read")
			return
		}
		list.Continue = page.Next
		for i := range page.Runs {
			list.Items = append(list.Items, toRun(&page.Runs[i]))
		}
	}
	if version, ok := tableVersion(r); ok {
		writeTable(w, runTable(version, list.Items, list.Continue, a.now()))
		return
	}
	writeRecord(w, r, http.StatusOK, list)
}

func (a *RecordsAPI) getRun(w http.ResponseWriter, r *http.Request) {
	ns, agent, id := r.PathValue("namespace"), r.PathValue("agent"), r.PathValue("run")
	attrs := authorizationv1.ResourceAttributes{Namespace: ns, Verb: "get", Resource: resourceRuns, Name: id}
	if agent != "" {
		attrs = authorizationv1.ResourceAttributes{Namespace: ns, Verb: "get", Resource: resourceAgents, Subresource: subresourceRun, Name: agent}
	}
	if !a.authorize(w, r, attrs) || unavailable(w, a.Runs != nil) {
		return
	}
	limit := store.MaxPageSize
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > store.MaxPageSize {
			writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "limit must be between 1 and "+strconv.Itoa(store.MaxPageSize))
			return
		}
		limit = n
	}
	run, err := a.Runs.GetRun(r.Context(), ns, agent, id)
	if errors.Is(err, store.ErrNotFound) {
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound, fmt.Sprintf("runs.%s %q not found", recordsv1beta1.GroupVersion.Group, id))
		return
	}
	if err != nil {
		a.log().Error("reading run failed", "namespace", ns, "agent", agent, "run", id, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "the run could not be read")
		return
	}
	obj := toRun(run)
	if version, ok := tableVersion(r); ok {
		writeTable(w, runTable(version, []recordsv1beta1.Run{obj}, "", a.now()))
		return
	}
	if agent != "" {
		steps, err := a.Runs.Steps(r.Context(), run, limit)
		if err != nil {
			a.log().Error("reading steps failed", "namespace", ns, "agent", agent, "run", id, "error", err)
			writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "the steps of the run could not be read")
			return
		}
		obj.Steps = steps
	}
	writeRecord(w, r, http.StatusOK, obj)
}

func (a *RecordsAPI) auditChain(w http.ResponseWriter, r *http.Request) {
	ns, agent := r.PathValue("namespace"), r.PathValue("agent")
	attrs := authorizationv1.ResourceAttributes{Namespace: ns, Verb: "get", Resource: resourceAgents, Subresource: subresourceAud, Name: agent}
	if !a.authorize(w, r, attrs) || unavailable(w, a.Audit != nil) {
		return
	}
	q := r.URL.Query()
	var from int64
	if v := q.Get("from"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "from must be a non-negative sequence number")
			return
		}
		from = n
	}
	limit := store.MaxPageSize
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > store.MaxPageSize {
			writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "limit must be between 1 and "+strconv.Itoa(store.MaxPageSize))
			return
		}
		limit = n
	}
	ctx := r.Context()
	out := recordsv1beta1.AuditChain{
		TypeMeta:   metav1.TypeMeta{Kind: "AuditChain", APIVersion: recordsv1beta1.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{Name: agent, Namespace: ns},
	}
	var err error
	if out.Records, err = a.Audit.AuditRecords(ctx, ns, agent, from, limit+1); err == nil {
		if len(out.Records) > limit {
			out.Next = out.Records[limit].Seq
			out.Records = out.Records[:limit]
		}
		if from == 0 {
			out.Checkpoints, err = a.Audit.AuditCheckpoints(ctx, ns, agent)
		}
	}
	if err == nil {
		out.RetainedSince, err = a.Audit.RetainedSince(ctx)
	}
	if err != nil {
		a.log().Error("exporting the audit chain failed", "namespace", ns, "agent", agent, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "the audit chain could not be read")
		return
	}
	if out.Records == nil {
		out.Records = []audit.Record{}
	}
	writeRecord(w, r, http.StatusOK, out)
}

// agentFromSelector returns the agent that a label selector selects, which is
// the only supported selector.
func agentFromSelector(s string) (string, error) {
	sel, err := labels.Parse(s)
	if err != nil {
		return "", fmt.Errorf("invalid label selector: %w", err)
	}
	reqs, _ := sel.Requirements()
	agent := ""
	for _, req := range reqs {
		values := req.Values().UnsortedList()
		op := req.Operator()
		if req.Key() != recordsv1beta1.AgentLabel || len(values) != 1 ||
			(op != selection.Equals && op != selection.DoubleEquals && op != selection.In) {
			return "", fmt.Errorf("unsupported label selector %q: only %s=<agent> is supported", s, recordsv1beta1.AgentLabel)
		}
		if agent != "" && agent != values[0] {
			return "", fmt.Errorf("label selector %q selects more than one agent", s)
		}
		agent = values[0]
	}
	return agent, nil
}

// selectRuns applies a field selector of runs, which selects the runs that calls
// of other agents started by their parent or root run, the runs of a user and
// those of a revision.
func selectRuns(query *store.RunQuery, selector string) error {
	sel, err := fields.ParseSelector(selector)
	if err != nil {
		return fmt.Errorf("invalid field selector: %w", err)
	}
	targets := map[string]*string{
		"origin.root.namespace":   &query.Root.Namespace,
		"origin.root.agent":       &query.Root.Agent,
		"origin.root.run":         &query.Root.Run,
		"origin.parent.namespace": &query.Parent.Namespace,
		"origin.parent.agent":     &query.Parent.Agent,
		"origin.parent.run":       &query.Parent.Run,
		"user":                    &query.User.Any,
		"user.issuer":             &query.User.Issuer,
		"user.subject":            &query.User.Subject,
		"revision":                &query.Revision,
	}
	for _, req := range sel.Requirements() {
		target, ok := targets[req.Field]
		switch {
		case !ok:
			return fmt.Errorf("field selector %q is not supported; use revision, user, user.issuer, user.subject, or origin.root or origin.parent with .namespace, .agent or .run", req.Field)
		case req.Operator != selection.Equals && req.Operator != selection.DoubleEquals:
			return fmt.Errorf("field selector %q: only = and == are supported", req.Field)
		case req.Value == "":
			return fmt.Errorf("field selector %q requires a value", req.Field)
		case *target != "" && *target != req.Value:
			return fmt.Errorf("field selector %q is given more than once", req.Field)
		}
		*target = req.Value
	}
	return nil
}

func toRun(r *store.Run) recordsv1beta1.Run {
	return recordsv1beta1.Run{
		TypeMeta: metav1.TypeMeta{Kind: "Run", APIVersion: recordsv1beta1.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{
			Name:              r.ID,
			Namespace:         r.Namespace,
			CreationTimestamp: metav1.NewTime(r.StartedAt),
			Labels:            map[string]string{recordsv1beta1.AgentLabel: r.Agent},
		},
		Agent:      r.Agent,
		Mode:       r.Mode,
		Revision:   r.Revision,
		StartedAt:  r.StartedAt,
		LastStepAt: r.LastStepAt,
		EndedAt:    r.EndedAt,
		Origin:     r.Origin,
		User:       r.User,
		Scores:     toScores(r.Scores),
		Summary: recordsv1beta1.RunSummary{
			Steps:             r.Steps,
			ModelCalls:        r.ModelCalls,
			ToolCalls:         r.ToolCalls,
			AgentCalls:        r.AgentCalls,
			EgressConnections: r.Egress,
			Denials:           r.Denials,
			Errors:            r.Errors,
			ToolErrors:        r.ToolErrors,
			InputTokens:       r.InputTokens,
			OutputTokens:      r.OutputTokens,
			CostMicros:        r.CostMicros,
			RuntimeEvents:     r.RuntimeEvents,
		},
	}
}

// tableVersion reports whether the client accepts the Table format, as
// kubectl get does, and in which version of the meta.k8s.io API.
func tableVersion(r *http.Request) (string, bool) {
	for _, part := range strings.Split(r.Header.Get("Accept"), ",") {
		mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(part))
		if err != nil || mediaType != "application/json" || params["as"] != "Table" || params["g"] != "meta.k8s.io" {
			continue
		}
		if v := params["v"]; v == "v1" || v == "v1beta1" {
			return v, true
		}
	}
	return "", false
}

func runTable(version string, runs []recordsv1beta1.Run, cont string, now time.Time) *metav1.Table {
	t := &metav1.Table{
		TypeMeta: metav1.TypeMeta{Kind: "Table", APIVersion: "meta.k8s.io/" + version},
		ListMeta: metav1.ListMeta{Continue: cont},
		ColumnDefinitions: []metav1.TableColumnDefinition{
			{Name: "Name", Type: "string", Format: "name", Description: "The run ID."},
			{Name: "Agent", Type: "string", Description: "The agent that executed the run."},
			{Name: "Status", Type: "string", Description: "Running, or Ended once the run reported its end."},
			{Name: "Steps", Type: "integer", Description: "Recorded steps."},
			{Name: "Denials", Type: "integer", Description: "Denied requests."},
			{Name: "Tokens", Type: "integer", Description: "Input and output tokens of model calls."},
			{Name: "Cost", Type: "string", Description: "Cost of model calls in US dollars."},
			{Name: "Duration", Type: "string", Description: "Time from the first to the last step."},
			{Name: "Age", Type: "string", Description: "Time since the run started."},
			{Name: "Caller", Type: "string", Priority: 1, Description: "The agent whose call started the run."},
			{Name: "User", Type: "string", Priority: 1, Description: "The user that the run acted for."},
			{Name: "Revision", Type: "string", Priority: 1, Description: "The revision of the agent that executed the run."},
		},
		Rows: []metav1.TableRow{},
	}
	for i := range runs {
		run := &runs[i]
		status, end := "Running", run.LastStepAt
		if run.EndedAt != nil {
			status, end = "Ended", *run.EndedAt
		}
		meta, _ := json.Marshal(metav1.PartialObjectMetadata{
			TypeMeta:   metav1.TypeMeta{Kind: "PartialObjectMetadata", APIVersion: "meta.k8s.io/" + version},
			ObjectMeta: run.ObjectMeta,
		})
		s := run.Summary
		caller := "-"
		if o := run.Origin; o != nil {
			caller = o.Parent.Namespace + "/" + o.Parent.Agent
		}
		t.Rows = append(t.Rows, metav1.TableRow{
			Cells: []any{
				run.Name, run.Agent, status, s.Steps, s.Denials, s.InputTokens + s.OutputTokens,
				"$" + money.Micros(s.CostMicros).String(),
				duration.HumanDuration(max(end.Sub(run.StartedAt), 0)),
				duration.HumanDuration(now.Sub(run.StartedAt)),
				caller,
				userCell(run.User),
				orDash(run.Revision),
			},
			Object: runtime.RawExtension{Raw: meta},
		})
	}
	return t
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// userCell returns the name of a user, or the subject if the user has none.
func userCell(u *event.User) string {
	if u == nil {
		return "-"
	}
	return u.DisplayName()
}

func writeTable(w http.ResponseWriter, t *metav1.Table) {
	w.Header().Set("Content-Type", "application/json;as=Table;v="+strings.TrimPrefix(t.APIVersion, "meta.k8s.io/")+";g=meta.k8s.io")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(t)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeStatus writes an error as a Kubernetes Status, which kubectl and
// client libraries display.
func writeStatus(w http.ResponseWriter, code int, reason metav1.StatusReason, msg string) {
	writeJSON(w, code, metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status:   metav1.StatusFailure,
		Message:  msg,
		Reason:   reason,
		Code:     int32(code),
	})
}
