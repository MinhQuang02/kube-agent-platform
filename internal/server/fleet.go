package server

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/duration"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// FleetStore reads the activity of agents.
type FleetStore interface {
	RecentActivity(ctx context.Context, namespace, agent string) ([]store.AgentActivity, error)
	ActivityIntervals(ctx context.Context, q store.ActivityQuery) ([]store.ActivityInterval, error)
}

const resourceSummaries = "agentsummaries"

// maxAgentPage is the size of a page of agent summaries or access graphs when
// the client sets no limit.
const maxAgentPage = 500

// agentCursor is the position after the last agent of a page.
type agentCursor struct {
	Namespace string `json:"n"`
	Name      string `json:"a"`
}

// parsePage reads the limit and continue parameters of a list of agents. It
// writes the error response and returns false if they are invalid.
func parsePage(w http.ResponseWriter, q url.Values) (int, *agentCursor, bool) {
	limit := maxAgentPage
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "limit must be a non-negative integer")
			return 0, nil, false
		}
		if n > 0 {
			limit = min(n, maxAgentPage)
		}
	}
	var after *agentCursor
	if v := q.Get("continue"); v != "" {
		after = &agentCursor{}
		raw, err := base64.RawURLEncoding.DecodeString(v)
		if err != nil || json.Unmarshal(raw, after) != nil {
			writeStatus(w, http.StatusGone, metav1.StatusReasonExpired, "the continue token is invalid; restart the list")
			return 0, nil, false
		}
	}
	return limit, after, true
}

// beyond reports whether an agent comes after the cursor in namespace and name
// order.
func (c *agentCursor) beyond(namespace, name string) bool {
	return c == nil || cmp.Or(cmp.Compare(namespace, c.Namespace), cmp.Compare(name, c.Name)) > 0
}

func (c agentCursor) String() string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// sortedAgents lists the agents of a namespace, or of all namespaces, that
// match a label selector, ordered by namespace and name.
func (a *RecordsAPI) sortedAgents(ctx context.Context, ns string, sel labels.Selector) ([]kapv1beta1.Agent, error) {
	agents := &kapv1beta1.AgentList{}
	if err := a.Agents.List(ctx, agents, client.InNamespace(ns), client.MatchingLabelsSelector{Selector: sel}); err != nil {
		return nil, err
	}
	slices.SortFunc(agents.Items, func(x, y kapv1beta1.Agent) int {
		return cmp.Or(cmp.Compare(x.Namespace, y.Namespace), cmp.Compare(x.Name, y.Name))
	})
	return agents.Items, nil
}

func (a *RecordsAPI) listSummaries(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	q := r.URL.Query()
	if watch := q.Get("watch"); watch == "true" || watch == "1" {
		writeStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed, "watching agent summaries is not supported")
		return
	}
	if !a.authorize(w, r, authorizationv1.ResourceAttributes{Namespace: ns, Verb: "list", Resource: resourceSummaries}) {
		return
	}
	labelSel, err := labels.Parse(q.Get("labelSelector"))
	if err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "invalid label selector: "+err.Error())
		return
	}
	fieldSel, err := fields.ParseSelector(q.Get("fieldSelector"))
	if err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "invalid field selector: "+err.Error())
		return
	}
	for _, req := range fieldSel.Requirements() {
		if req.Field != "metadata.name" && req.Field != "metadata.namespace" {
			writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest,
				fmt.Sprintf("field selector %q is not supported; use metadata.name or metadata.namespace", req.Field))
			return
		}
	}
	limit, after, ok := parsePage(w, q)
	if !ok {
		return
	}
	items, err := a.sortedAgents(r.Context(), ns, labelSel)
	if err != nil {
		a.log().Error("listing agents failed", "namespace", ns, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "agents could not be read")
		return
	}
	items = slices.DeleteFunc(items, func(ag kapv1beta1.Agent) bool {
		return !fieldSel.Matches(fields.Set{"metadata.name": ag.Name, "metadata.namespace": ag.Namespace}) ||
			!after.beyond(ag.Namespace, ag.Name)
	})

	activity, ok := a.activity(r.Context(), w, ns, "")
	if !ok {
		return
	}
	list := recordsv1beta1.AgentSummaryList{
		TypeMeta: metav1.TypeMeta{Kind: "AgentSummaryList", APIVersion: recordsv1beta1.GroupVersion.String()},
		Items:    []recordsv1beta1.AgentSummary{},
	}
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		list.Continue = agentCursor{Namespace: last.Namespace, Name: last.Name}.String()
	}
	for i := range items {
		list.Items = append(list.Items, toSummary(a.withRevisions(r.Context(), &items[i]), activity))
	}
	if version, ok := tableVersion(r); ok {
		writeTable(w, summaryTable(version, list.Items, list.Continue, a.now()))
		return
	}
	writeRecord(w, r, http.StatusOK, list)
}

func (a *RecordsAPI) getSummary(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	attrs := authorizationv1.ResourceAttributes{Namespace: ns, Verb: "get", Resource: resourceSummaries, Name: name}
	if !a.authorize(w, r, attrs) {
		return
	}
	agent := &kapv1beta1.Agent{}
	if err := a.Agents.Get(r.Context(), client.ObjectKey{Namespace: ns, Name: name}, agent); err != nil {
		if apierrors.IsNotFound(err) {
			writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound,
				fmt.Sprintf("%s.%s %q not found", resourceSummaries, recordsv1beta1.GroupVersion.Group, name))
			return
		}
		a.log().Error("reading agent failed", "namespace", ns, "agent", name, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "the agent could not be read")
		return
	}
	activity, ok := a.activity(r.Context(), w, ns, name)
	if !ok {
		return
	}
	summary := toSummary(a.withRevisions(r.Context(), agent), activity)
	if version, ok := tableVersion(r); ok {
		writeTable(w, summaryTable(version, []recordsv1beta1.AgentSummary{summary}, "", a.now()))
		return
	}
	writeRecord(w, r, http.StatusOK, summary)
}

// activity returns the recent activity of agents by namespace and name, or
// nil if recording is not configured. It writes the error response and
// returns false if the activity cannot be read.
func (a *RecordsAPI) activity(ctx context.Context, w http.ResponseWriter, ns, agent string) (map[client.ObjectKey]*store.AgentActivity, bool) {
	if a.Fleet == nil {
		return nil, true
	}
	all, err := a.Fleet.RecentActivity(ctx, ns, agent)
	if err != nil {
		a.log().Error("reading agent activity failed", "namespace", ns, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "agent activity could not be read")
		return nil, false
	}
	byAgent := make(map[client.ObjectKey]*store.AgentActivity, len(all))
	for i := range all {
		byAgent[client.ObjectKey{Namespace: all[i].Namespace, Name: all[i].Agent}] = &all[i]
	}
	return byAgent, true
}

// toSummary describes an agent with its activity. A nil activity map means
// that recording is not configured.
func toSummary(agent *kapv1beta1.Agent, activity map[client.ObjectKey]*store.AgentActivity) recordsv1beta1.AgentSummary {
	s := recordsv1beta1.AgentSummary{
		TypeMeta: metav1.TypeMeta{Kind: "AgentSummary", APIVersion: recordsv1beta1.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{
			Name:              agent.Name,
			Namespace:         agent.Namespace,
			UID:               agent.UID,
			Labels:            agent.Labels,
			Generation:        agent.Generation,
			CreationTimestamp: agent.CreationTimestamp,
		},
		Owner:       agent.Spec.Owner,
		Description: agent.Spec.Description,
		Mode:        string(agent.Spec.Mode),
		Workload:    recordsv1beta1.WorkloadAttached,
		State:       recordsv1beta1.StateActive,
		Ready:       meta.IsStatusConditionTrue(agent.Status.Conditions, kapv1beta1.ConditionReady),
		Pods:        agent.Status.Pods,
	}
	if agent.Spec.Workload.Template != nil {
		s.Workload = recordsv1beta1.WorkloadManaged
	}
	if agent.Status.Rollout != nil {
		s.Rollout = string(agent.Status.Rollout.Phase)
	}
	switch {
	case agent.Spec.Quarantine != nil:
		s.State = recordsv1beta1.StateQuarantined
	case agent.Spec.Suspend:
		s.State = recordsv1beta1.StateSuspended
	}
	for _, m := range agent.Spec.Models {
		s.Models = append(s.Models, grantPatterns(m.Provider, m.Allow)...)
	}
	for _, t := range agent.Spec.Tools {
		s.Tools = append(s.Tools, grantPatterns(t.Server, t.Allow)...)
	}
	for i := range agent.Spec.Agents {
		g := &agent.Spec.Agents[i]
		s.Agents = append(s.Agents, g.NamespaceOr(agent.Namespace)+"/"+g.Agent)
	}
	if agent.Spec.Egress != nil {
		s.Hosts = append(s.Hosts, agent.Spec.Egress.AllowedHosts...)
	}
	for _, slo := range agent.Spec.SLOs {
		s.SLOs = append(s.SLOs, slo.Name)
	}
	if activity == nil {
		return s
	}
	s.Last24Hours, s.Last7Days, s.Last30Days = &recordsv1beta1.Activity{}, &recordsv1beta1.Activity{}, &recordsv1beta1.Activity{}
	if act := activity[client.ObjectKeyFromObject(agent)]; act != nil {
		*s.Last24Hours, *s.Last7Days, *s.Last30Days = toActivity(act.Day), toActivity(act.Week), toActivity(act.Month)
		last := act.LastStepAt
		s.LastActivityTime = &last
	}
	return s
}

// grantPatterns lists the grants of a provider or tool server as
// owner/pattern, with * when all are granted.
func grantPatterns(owner string, allow []string) []string {
	if len(allow) == 0 {
		return []string{owner + "/*"}
	}
	out := make([]string, len(allow))
	for i, p := range allow {
		out[i] = owner + "/" + p
	}
	return out
}

func toActivity(a store.Activity) recordsv1beta1.Activity {
	return recordsv1beta1.Activity{
		RunsEnded:         a.RunsEnded,
		Steps:             a.Steps,
		ModelCalls:        a.ModelCalls,
		ToolCalls:         a.ToolCalls,
		AgentCalls:        a.AgentCalls,
		EgressConnections: a.Egress,
		Denials:           a.Denials,
		InputTokens:       a.InputTokens,
		OutputTokens:      a.OutputTokens,
		CostMicros:        a.CostMicros,
	}
}

func summaryTable(version string, items []recordsv1beta1.AgentSummary, cont string, now time.Time) *metav1.Table {
	t := &metav1.Table{
		TypeMeta: metav1.TypeMeta{Kind: "Table", APIVersion: "meta.k8s.io/" + version},
		ListMeta: metav1.ListMeta{Continue: cont},
		ColumnDefinitions: []metav1.TableColumnDefinition{
			{Name: "Name", Type: "string", Format: "name", Description: "The agent's name."},
			{Name: "Owner", Type: "string", Description: "The team or person responsible for the agent."},
			{Name: "Mode", Type: "string", Description: "Service, Task or Scheduled."},
			{Name: "State", Type: "string", Description: "Active, Suspended or Quarantined."},
			{Name: "Pods", Type: "integer", Description: "Running governed pods."},
			{Name: "Runs/24h", Type: "integer", Description: "Runs that ended in the last 24 hours."},
			{Name: "Denials/24h", Type: "integer", Description: "Requests denied in the last 24 hours."},
			{Name: "Cost/24h", Type: "string", Description: "Cost of model calls in the last 24 hours, in US dollars."},
			{Name: "Last Activity", Type: "string", Description: "Time since the agent's most recent recorded step."},
			{Name: "Age", Type: "string", Description: "Time since the agent was created."},
		},
		Rows: []metav1.TableRow{},
	}
	for i := range items {
		s := &items[i]
		var runs, denials, cost, last any
		if d := s.Last24Hours; d != nil {
			runs, denials, cost = d.RunsEnded, d.Denials, "$"+money.Micros(d.CostMicros).String()
		}
		if s.LastActivityTime != nil {
			last = duration.HumanDuration(max(now.Sub(*s.LastActivityTime), 0))
		}
		objMeta, _ := json.Marshal(metav1.PartialObjectMetadata{
			TypeMeta:   metav1.TypeMeta{Kind: "PartialObjectMetadata", APIVersion: "meta.k8s.io/" + version},
			ObjectMeta: s.ObjectMeta,
		})
		t.Rows = append(t.Rows, metav1.TableRow{
			Cells: []any{
				s.Name, s.Owner, s.Mode, s.State, s.Pods, runs, denials, cost, last,
				duration.HumanDuration(now.Sub(s.CreationTimestamp.Time)),
			},
			Object: runtime.RawExtension{Raw: objMeta},
		})
	}
	return t
}
