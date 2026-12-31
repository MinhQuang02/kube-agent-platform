package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/duration"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/access"
	"github.com/MinhQuang02/kube-agent-platform/internal/revision"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;clusterroles;rolebindings;clusterrolebindings,verbs=get;list;watch

// AccessStore reads the observed use of models, tools, hosts and other agents
// by agents.
type AccessStore interface {
	AccessSince(ctx context.Context, namespace, agent string, since time.Time) ([]store.Access, error)
}

const resourceAccesses = "agentaccesses"

// DefaultAccessPeriod is the default observation period of access graphs.
const DefaultAccessPeriod = 14 * 24 * time.Hour

// accessSources are the objects that the access graphs of the agents of a
// namespace, or of all namespaces, are computed from.
type accessSources struct {
	providers   map[client.ObjectKey]*kapv1alpha1.ModelProvider
	toolServers map[client.ObjectKey]*kapv1alpha1.ToolServer
	// agents are the agents of all namespaces, which may be called from any.
	agents   map[client.ObjectKey]*kapv1alpha1.Agent
	pods     map[client.ObjectKey][]corev1.Pod
	rbac     *access.RBAC
	observed map[client.ObjectKey][]store.Access
	since    *time.Time
}

// accessSources reads the objects and the observed use that the access graphs
// of the agents of a namespace, or of one agent, need.
func (a *RecordsAPI) accessSources(ctx context.Context, ns, agent string) (*accessSources, error) {
	src := &accessSources{
		providers:   map[client.ObjectKey]*kapv1alpha1.ModelProvider{},
		toolServers: map[client.ObjectKey]*kapv1alpha1.ToolServer{},
		agents:      map[client.ObjectKey]*kapv1alpha1.Agent{},
		pods:        map[client.ObjectKey][]corev1.Pod{},
	}
	providers := &kapv1alpha1.ModelProviderList{}
	if err := a.Agents.List(ctx, providers, client.InNamespace(ns)); err != nil {
		return nil, err
	}
	for i := range providers.Items {
		src.providers[client.ObjectKeyFromObject(&providers.Items[i])] = &providers.Items[i]
	}
	servers := &kapv1alpha1.ToolServerList{}
	if err := a.Agents.List(ctx, servers, client.InNamespace(ns)); err != nil {
		return nil, err
	}
	for i := range servers.Items {
		src.toolServers[client.ObjectKeyFromObject(&servers.Items[i])] = &servers.Items[i]
	}
	agents := &kapv1alpha1.AgentList{}
	if err := a.Agents.List(ctx, agents); err != nil {
		return nil, err
	}
	for i := range agents.Items {
		ag := &agents.Items[i]
		src.agents[client.ObjectKeyFromObject(ag)] = a.withRevisions(ctx, ag)
	}
	pods := &corev1.PodList{}
	var podSel client.ListOption = client.HasLabels{kapv1alpha1.LabelAgent}
	if agent != "" {
		podSel = client.MatchingLabels{kapv1alpha1.LabelAgent: agent}
	}
	if err := a.Agents.List(ctx, pods, client.InNamespace(ns), podSel); err != nil {
		return nil, err
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		key := client.ObjectKey{Namespace: p.Namespace, Name: p.Labels[kapv1alpha1.LabelAgent]}
		src.pods[key] = append(src.pods[key], *p)
	}

	roles, clusterRoles := &rbacv1.RoleList{}, &rbacv1.ClusterRoleList{}
	roleBindings, clusterRoleBindings := &rbacv1.RoleBindingList{}, &rbacv1.ClusterRoleBindingList{}
	for _, list := range []client.ObjectList{roles, clusterRoles, roleBindings, clusterRoleBindings} {
		if err := a.Agents.List(ctx, list); err != nil {
			return nil, err
		}
	}
	src.rbac = access.NewRBAC(roles.Items, clusterRoles.Items, roleBindings.Items, clusterRoleBindings.Items)

	if a.AccessUse != nil {
		period := a.AccessPeriod
		if period <= 0 {
			period = DefaultAccessPeriod
		}
		start := a.now().Add(-period).UTC()
		since := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
		observed, err := a.AccessUse.AccessSince(ctx, ns, agent, since)
		if err != nil {
			return nil, err
		}
		src.since = &since
		src.observed = map[client.ObjectKey][]store.Access{}
		for _, o := range observed {
			key := client.ObjectKey{Namespace: o.Namespace, Name: o.Agent}
			src.observed[key] = append(src.observed[key], o)
		}
	}
	return src, nil
}

// withRevisions returns the agent with the grants of all revisions that govern
// its pods: during a rollout, the agent may reach what any of them may.
func (a *RecordsAPI) withRevisions(ctx context.Context, agent *kapv1alpha1.Agent) *kapv1alpha1.Agent {
	out, err := revision.Union(ctx, a.Agents, agent)
	if err != nil {
		a.log().Error("reading the revisions of an agent failed", "namespace", agent.Namespace, "agent", agent.Name, "error", err)
		return agent
	}
	return out
}

// compute returns the access graph of an agent.
func (src *accessSources) compute(agent *kapv1alpha1.Agent) recordsv1alpha1.AgentAccess {
	in := &access.Inputs{
		Agent:         agent,
		Providers:     map[string]*kapv1alpha1.ModelProvider{},
		ToolServers:   map[string]*kapv1alpha1.ToolServer{},
		Agents:        src.agents,
		Pods:          src.pods[client.ObjectKeyFromObject(agent)],
		RBAC:          src.rbac,
		Observed:      src.observed[client.ObjectKeyFromObject(agent)],
		ObservedSince: src.since,
	}
	for _, m := range agent.Spec.Models {
		in.Providers[m.Provider] = src.providers[client.ObjectKey{Namespace: agent.Namespace, Name: m.Provider}]
	}
	for _, t := range agent.Spec.Tools {
		in.ToolServers[t.Server] = src.toolServers[client.ObjectKey{Namespace: agent.Namespace, Name: t.Server}]
	}
	return access.Compute(in)
}

func (a *RecordsAPI) listAccesses(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	q := r.URL.Query()
	if watch := q.Get("watch"); watch == "true" || watch == "1" {
		writeStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed, "watching access graphs is not supported")
		return
	}
	if !a.authorize(w, r, authorizationv1.ResourceAttributes{Namespace: ns, Verb: "list", Resource: resourceAccesses}) {
		return
	}
	labelSel, err := labels.Parse(q.Get("labelSelector"))
	if err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "invalid label selector: "+err.Error())
		return
	}
	fieldSel, err := access.ParseSelector(q.Get("fieldSelector"))
	if err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "invalid field selector: "+err.Error())
		return
	}
	limit, after, ok := parsePage(w, q)
	if !ok {
		return
	}
	agents, err := a.sortedAgents(r.Context(), ns, labelSel)
	if err != nil {
		a.log().Error("listing agents failed", "namespace", ns, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "agents could not be read")
		return
	}
	src, err := a.accessSources(r.Context(), ns, "")
	if err != nil {
		a.log().Error("reading access sources failed", "namespace", ns, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "access graphs could not be computed")
		return
	}
	list := recordsv1alpha1.AgentAccessList{
		TypeMeta: metav1.TypeMeta{Kind: "AgentAccessList", APIVersion: recordsv1alpha1.GroupVersion.String()},
		Items:    []recordsv1alpha1.AgentAccess{},
	}
	for i := range agents {
		ag := &agents[i]
		if !after.beyond(ag.Namespace, ag.Name) {
			continue
		}
		graph := src.compute(a.withRevisions(r.Context(), ag))
		if !fieldSel.Matches(&graph) {
			continue
		}
		if len(list.Items) == limit {
			last := list.Items[len(list.Items)-1]
			list.Continue = agentCursor{Namespace: last.Namespace, Name: last.Name}.String()
			break
		}
		list.Items = append(list.Items, graph)
	}
	if version, ok := tableVersion(r); ok {
		writeTable(w, accessTable(version, list.Items, list.Continue, a.now()))
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (a *RecordsAPI) getAccess(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	attrs := authorizationv1.ResourceAttributes{Namespace: ns, Verb: "get", Resource: resourceAccesses, Name: name}
	if !a.authorize(w, r, attrs) {
		return
	}
	agent := &kapv1alpha1.Agent{}
	if err := a.Agents.Get(r.Context(), client.ObjectKey{Namespace: ns, Name: name}, agent); err != nil {
		if apierrors.IsNotFound(err) {
			writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound,
				fmt.Sprintf("%s.%s %q not found", resourceAccesses, recordsv1alpha1.GroupVersion.Group, name))
			return
		}
		a.log().Error("reading agent failed", "namespace", ns, "agent", name, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "the agent could not be read")
		return
	}
	src, err := a.accessSources(r.Context(), ns, name)
	if err != nil {
		a.log().Error("reading access sources failed", "namespace", ns, "agent", name, "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "the access graph could not be computed")
		return
	}
	graph := src.compute(a.withRevisions(r.Context(), agent))
	if version, ok := tableVersion(r); ok {
		writeTable(w, accessTable(version, []recordsv1alpha1.AgentAccess{graph}, "", a.now()))
		return
	}
	writeJSON(w, http.StatusOK, graph)
}

func accessTable(version string, items []recordsv1alpha1.AgentAccess, cont string, now time.Time) *metav1.Table {
	t := &metav1.Table{
		TypeMeta: metav1.TypeMeta{Kind: "Table", APIVersion: "meta.k8s.io/" + version},
		ListMeta: metav1.ListMeta{Continue: cont},
		ColumnDefinitions: []metav1.TableColumnDefinition{
			{Name: "Name", Type: "string", Format: "name", Description: "The agent's name."},
			{Name: "Models", Type: "integer", Description: "Model grants."},
			{Name: "Tools", Type: "integer", Description: "Tool grants."},
			{Name: "Hosts", Type: "integer", Description: "Host grants."},
			{Name: "Credentials", Type: "integer", Description: "Secrets the platform uses on the agent's behalf."},
			{Name: "Secrets", Type: "integer", Description: "Ways the agent's pods can read secrets."},
			{Name: "Broad", Type: "integer", Description: "Grants of all models, tools or secrets of a scope."},
			{Name: "Unused", Type: "integer", Description: "Grants not used during the observation period."},
			{Name: "Denied", Type: "integer", Description: "Targets requested and denied during the observation period."},
			{Name: "Age", Type: "string", Description: "Time since the agent was created."},
			{Name: "Agents", Type: "integer", Priority: 1, Description: "Grants to call other agents."},
		},
		Rows: []metav1.TableRow{},
	}
	for i := range items {
		g := &items[i]
		counts := map[string]int64{}
		for _, f := range g.Findings {
			counts[f.Type]++
		}
		var unused, denied any
		if g.ObservedSince != nil {
			unused, denied = counts[recordsv1alpha1.FindingUnusedGrant], counts[recordsv1alpha1.FindingDeniedAccess]
		}
		objMeta, _ := json.Marshal(metav1.PartialObjectMetadata{
			TypeMeta:   metav1.TypeMeta{Kind: "PartialObjectMetadata", APIVersion: "meta.k8s.io/" + version},
			ObjectMeta: g.ObjectMeta,
		})
		t.Rows = append(t.Rows, metav1.TableRow{
			Cells: []any{
				g.Name, len(g.Models), len(g.Tools), len(g.Hosts), len(g.Credentials), len(g.Secrets),
				counts[recordsv1alpha1.FindingBroadGrant], unused, denied,
				duration.HumanDuration(now.Sub(g.CreationTimestamp.Time)), len(g.Agents),
			},
			Object: runtime.RawExtension{Raw: objMeta},
		})
	}
	return t
}
