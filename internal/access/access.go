// Package access computes the access graphs of agents: the models, tools,
// agents, hosts, credentials and secrets that an agent may reach, according to its
// declaration and the cluster's RBAC rules, compared with what it was observed
// to use.
package access

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/selection"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/match"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// Inputs are the objects that an agent's access graph is computed from.
type Inputs struct {
	Agent *kapv1alpha1.Agent
	// Providers and ToolServers are the agent's namespace's, by name.
	Providers   map[string]*kapv1alpha1.ModelProvider
	ToolServers map[string]*kapv1alpha1.ToolServer
	// Agents are the agents of all namespaces.
	Agents map[client.ObjectKey]*kapv1alpha1.Agent
	// Pods are the agent's governed pods.
	Pods []corev1.Pod
	RBAC *RBAC
	// Observed is the agent's use of models, tools, agents and hosts since
	// ObservedSince; ObservedSince is nil if recording is not configured.
	Observed      []store.Access
	ObservedSince *time.Time
}

// Compute returns the access graph of an agent.
func Compute(in *Inputs) recordsv1alpha1.AgentAccess {
	agent := in.Agent
	a := recordsv1alpha1.AgentAccess{
		TypeMeta: metav1.TypeMeta{Kind: "AgentAccess", APIVersion: recordsv1alpha1.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{
			Name:              agent.Name,
			Namespace:         agent.Namespace,
			UID:               agent.UID,
			Labels:            agent.Labels,
			Generation:        agent.Generation,
			CreationTimestamp: agent.CreationTimestamp,
		},
		ObservedSince: in.ObservedSince,
	}

	for _, m := range agent.Spec.Models {
		endpoint, credentials := "", (*kapv1alpha1.SecretKeyReference)(nil)
		if p := in.Providers[m.Provider]; p != nil {
			endpoint, credentials = providerEndpoint(p), p.Spec.CredentialsRef
		}
		for _, g := range grantPatterns(m.Provider, m.Allow) {
			a.Models = append(a.Models, recordsv1alpha1.Grant{Grant: g, Endpoint: endpoint})
		}
		if credentials != nil {
			a.Credentials = append(a.Credentials, recordsv1alpha1.Credential{
				Secret: credentials.Name, Key: credentials.Key, Via: "ModelProvider/" + m.Provider,
			})
		}
	}
	for _, t := range agent.Spec.Tools {
		endpoint, credentials := "", (*kapv1alpha1.SecretKeyReference)(nil)
		if s := in.ToolServers[t.Server]; s != nil {
			endpoint, credentials = s.Spec.URL, s.Spec.CredentialsRef
		}
		for _, g := range grantPatterns(t.Server, t.Allow) {
			a.Tools = append(a.Tools, recordsv1alpha1.Grant{Grant: g, Endpoint: endpoint})
		}
		if credentials != nil {
			a.Credentials = append(a.Credentials, recordsv1alpha1.Credential{
				Secret: credentials.Name, Key: credentials.Key, Via: "ToolServer/" + t.Server,
			})
		}
	}
	for i := range agent.Spec.Agents {
		g := &agent.Spec.Agents[i]
		key := client.ObjectKey{Namespace: g.NamespaceOr(agent.Namespace), Name: g.Agent}
		grant := recordsv1alpha1.Grant{Grant: key.String()}
		if peer := in.Agents[key]; peer != nil && peer.Spec.A2A.Admits(peer.Namespace, agent.Namespace, agent.Name) {
			grant.Endpoint = peer.Spec.A2A.URL
		}
		a.Agents = append(a.Agents, grant)
	}
	if agent.Spec.Egress != nil {
		for _, h := range agent.Spec.Egress.AllowedHosts {
			a.Hosts = append(a.Hosts, recordsv1alpha1.Grant{Grant: h})
		}
	}

	podAccess(&a, in)
	observedAccess(&a, in.Observed)
	a.Findings = findings(&a, agent)
	return a
}

// providerEndpoint returns the base URL of a model provider.
func providerEndpoint(p *kapv1alpha1.ModelProvider) string {
	switch {
	case p.Spec.BaseURL != "":
		return p.Spec.BaseURL
	case p.Spec.Type == kapv1alpha1.ProviderTypeAnthropic:
		return kapv1alpha1.DefaultAnthropicBaseURL
	default:
		return kapv1alpha1.DefaultOpenAIBaseURL
	}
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

// podAccess adds the service accounts, secrets and RBAC permissions of the
// agent's pods: of its pod template for managed agents, and of its running
// pods.
func podAccess(a *recordsv1alpha1.AgentAccess, in *Inputs) {
	agent := in.Agent
	accounts := map[string]bool{}
	var secrets []recordsv1alpha1.SecretAccess
	if t := agent.Spec.Workload.Template; t != nil {
		sa := agent.Status.ServiceAccountName
		if sa == "" {
			sa = t.Spec.ServiceAccountName
		}
		if sa != "" {
			accounts[sa] = true
		}
		secrets = append(secrets, podSecrets(&t.Spec, agent.Namespace, "the pod template")...)
	}
	for i := range in.Pods {
		p := &in.Pods[i]
		sa := p.Spec.ServiceAccountName
		if sa == "" {
			sa = "default"
		}
		accounts[sa] = true
		secrets = append(secrets, podSecrets(&p.Spec, agent.Namespace, "pod "+p.Name)...)
	}
	// The same secret mounted the same way in the template and in every pod
	// is listed once.
	seen := map[string]bool{}
	for _, s := range secrets {
		key := s.Name + "\x00" + strings.SplitN(s.Via, " of ", 2)[0]
		if !seen[key] {
			seen[key] = true
			a.Secrets = append(a.Secrets, s)
		}
	}

	for sa := range accounts {
		a.ServiceAccounts = append(a.ServiceAccounts, sa)
	}
	slices.Sort(a.ServiceAccounts)
	for _, sa := range a.ServiceAccounts {
		perms := in.RBAC.Permissions(agent.Namespace, sa)
		a.Permissions = append(a.Permissions, perms...)
		for i := range perms {
			a.Secrets = append(a.Secrets, secretAccess(&perms[i])...)
		}
	}
}

// observedAccess adds the observed use of models, tools, agents and hosts and
// assigns it to the grants that cover it.
func observedAccess(a *recordsv1alpha1.AgentAccess, observed []store.Access) {
	for i := range observed {
		o := &observed[i]
		var grants []recordsv1alpha1.Grant
		var covers func(grant, target string) bool
		switch o.Kind {
		case store.AccessModel:
			grants, covers = a.Models, coversName
		case store.AccessTool:
			grants, covers = a.Tools, coversName
		case store.AccessAgent:
			grants, covers = a.Agents, equal
		case store.AccessHost:
			grants, covers = a.Hosts, match.Host
		default:
			continue
		}
		entry := recordsv1alpha1.ObservedAccess{
			Kind: o.Kind, Target: o.Target, Allowed: o.Allowed, Denied: o.Denied,
			LastAllowed: o.LastAllowed, LastDenied: o.LastDenied,
		}
		for j := range grants {
			g := &grants[j]
			if !covers(g.Grant, o.Target) {
				continue
			}
			entry.Grant = g.Grant
			g.Allowed += o.Allowed
			if o.LastAllowed != nil && (g.LastAllowed == nil || o.LastAllowed.After(*g.LastAllowed)) {
				g.LastAllowed = o.LastAllowed
			}
			break
		}
		a.Observed = append(a.Observed, entry)
	}
}

func equal(grant, target string) bool { return grant == target }

// coversName reports whether an owner/pattern grant covers an owner/name
// target. Owners are Kubernetes object names, which contain no slash.
func coversName(grant, target string) bool {
	gOwner, pattern, _ := strings.Cut(grant, "/")
	tOwner, name, _ := strings.Cut(target, "/")
	return gOwner == tOwner && match.Glob(pattern, name)
}

func findings(a *recordsv1alpha1.AgentAccess, agent *kapv1alpha1.Agent) []recordsv1alpha1.Finding {
	var out []recordsv1alpha1.Finding
	for _, g := range []struct {
		kind, what string
		grants     []recordsv1alpha1.Grant
	}{
		{recordsv1alpha1.AccessKindModel, "models of ModelProvider", a.Models},
		{recordsv1alpha1.AccessKindTool, "tools of ToolServer", a.Tools},
	} {
		for _, grant := range g.grants {
			if owner, ok := strings.CutSuffix(grant.Grant, "/*"); ok {
				out = append(out, recordsv1alpha1.Finding{Type: recordsv1alpha1.FindingBroadGrant, Kind: g.kind, Target: grant.Grant,
					Message: fmt.Sprintf("all %s %s are granted", g.what, owner)})
			}
		}
	}
	for _, s := range a.Secrets {
		if s.Name != "*" {
			continue
		}
		scope := "namespace " + s.Namespace
		if s.Namespace == "*" {
			scope = "all namespaces"
		}
		out = append(out, recordsv1alpha1.Finding{Type: recordsv1alpha1.FindingBroadGrant, Kind: recordsv1alpha1.AccessKindSecret,
			Target: s.Namespace + "/*", Message: fmt.Sprintf("all secrets of %s can be read through %s", scope, s.Via)})
	}

	if since := a.ObservedSince; since != nil && !agent.CreationTimestamp.After(*since) {
		for _, g := range []struct {
			kind   string
			grants []recordsv1alpha1.Grant
		}{
			{recordsv1alpha1.AccessKindModel, a.Models},
			{recordsv1alpha1.AccessKindTool, a.Tools},
			{recordsv1alpha1.AccessKindAgent, a.Agents},
			{recordsv1alpha1.AccessKindHost, a.Hosts},
		} {
			for _, grant := range g.grants {
				if grant.Allowed == 0 {
					out = append(out, recordsv1alpha1.Finding{Type: recordsv1alpha1.FindingUnusedGrant, Kind: g.kind, Target: grant.Grant,
						Message: fmt.Sprintf("not used since %s", since.UTC().Format(time.DateOnly))})
				}
			}
		}
	}
	for _, o := range a.Observed {
		if o.Denied == 0 {
			continue
		}
		msg := fmt.Sprintf("%d %s denied without a grant", o.Denied, plural(o.Denied, "request", "requests"))
		if o.Grant != "" {
			msg = fmt.Sprintf("%d %s denied by policies although granted by %s", o.Denied, plural(o.Denied, "request", "requests"), o.Grant)
		}
		out = append(out, recordsv1alpha1.Finding{Type: recordsv1alpha1.FindingDeniedAccess, Kind: o.Kind, Target: o.Target, Message: msg})
	}
	slices.SortStableFunc(out, func(x, y recordsv1alpha1.Finding) int { return cmp.Compare(x.Type, y.Type) })
	return out
}

func plural(n int64, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// Selector fields of access graphs.
const (
	FieldReachesModel         = "reaches.model"
	FieldReachesTool          = "reaches.tool"
	FieldReachesAgent         = "reaches.agent"
	FieldReachesHost          = "reaches.host"
	FieldReachesModelProvider = "reaches.modelProvider"
	FieldReachesToolServer    = "reaches.toolServer"
	FieldReachesSecret        = "reaches.secret"
	FieldUsesModel            = "uses.model"
	FieldUsesTool             = "uses.tool"
	FieldUsesAgent            = "uses.agent"
	FieldUsesHost             = "uses.host"
)

// Selector selects access graphs by field.
type Selector struct {
	reqs []fields.Requirement
}

// ParseSelector parses a field selector of access graphs: metadata.name,
// metadata.namespace, and the reaches.* and uses.* fields, with the =, ==
// and != operators.
func ParseSelector(s string) (*Selector, error) {
	sel, err := fields.ParseSelector(s)
	if err != nil {
		return nil, err
	}
	for _, r := range sel.Requirements() {
		switch r.Field {
		case "metadata.name", "metadata.namespace", FieldReachesModel, FieldReachesTool, FieldReachesAgent, FieldReachesHost,
			FieldReachesModelProvider, FieldReachesToolServer, FieldReachesSecret, FieldUsesModel, FieldUsesTool,
			FieldUsesAgent, FieldUsesHost:
		default:
			return nil, fmt.Errorf("field %q is not supported", r.Field)
		}
	}
	return &Selector{reqs: sel.Requirements()}, nil
}

// Matches reports whether an access graph satisfies all requirements.
func (s *Selector) Matches(a *recordsv1alpha1.AgentAccess) bool {
	for _, r := range s.reqs {
		m := matches(a, r.Field, r.Value)
		if (r.Operator == selection.NotEquals) == m {
			return false
		}
	}
	return true
}

func matches(a *recordsv1alpha1.AgentAccess, field, value string) bool {
	anyGrant := func(grants []recordsv1alpha1.Grant, covers func(string, string) bool) bool {
		return slices.ContainsFunc(grants, func(g recordsv1alpha1.Grant) bool { return covers(g.Grant, value) })
	}
	ownedBy := func(grant, owner string) bool { return strings.HasPrefix(grant, owner+"/") }
	uses := func(kind string) bool {
		return slices.ContainsFunc(a.Observed, func(o recordsv1alpha1.ObservedAccess) bool {
			return o.Kind == kind && o.Allowed > 0 && o.Target == value
		})
	}
	switch field {
	case "metadata.name":
		return a.Name == value
	case "metadata.namespace":
		return a.Namespace == value
	case FieldReachesModel:
		return anyGrant(a.Models, coversName)
	case FieldReachesTool:
		return anyGrant(a.Tools, coversName)
	case FieldReachesAgent:
		return anyGrant(a.Agents, equal)
	case FieldReachesHost:
		return anyGrant(a.Hosts, match.Host)
	case FieldReachesModelProvider:
		return anyGrant(a.Models, ownedBy)
	case FieldReachesToolServer:
		return anyGrant(a.Tools, ownedBy)
	case FieldReachesSecret:
		ns, name, ok := strings.Cut(value, "/")
		if !ok {
			ns, name = a.Namespace, value
		}
		if ns == a.Namespace && slices.ContainsFunc(a.Credentials, func(c recordsv1alpha1.Credential) bool { return c.Secret == name }) {
			return true
		}
		return slices.ContainsFunc(a.Secrets, func(s recordsv1alpha1.SecretAccess) bool {
			return (s.Namespace == "*" || s.Namespace == ns) && (s.Name == "*" || s.Name == name)
		})
	case FieldUsesModel:
		return uses(store.AccessModel)
	case FieldUsesTool:
		return uses(store.AccessTool)
	case FieldUsesAgent:
		return uses(store.AccessAgent)
	case FieldUsesHost:
		return uses(store.AccessHost)
	}
	return false
}
