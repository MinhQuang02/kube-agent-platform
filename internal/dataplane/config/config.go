// Package config builds the configuration snapshot that the data plane of an
// agent enforces from the agent's Kubernetes resources.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"k8s.io/apimachinery/pkg/labels"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/llm"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/run"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// FeatureApprovals names, in the features query parameter of configuration
// requests, the ability to hold tool calls for approval. A sidecar that does
// not send it would let the calls of RequireApproval rules through.
const FeatureApprovals = "approvals"

// FeatureA2A names the ability to govern calls to other agents. A sidecar that
// does not send it would take rules that match agents for rules that match
// every request.
const FeatureA2A = "a2a"

// Bundle carries the resources that determine an agent's configuration. It is
// the unit distributed to sidecars and can also be loaded from a file.
type Bundle struct {
	// Version identifies the bundle content; it changes whenever the content does.
	Version string `json:"version"`

	Agent       kapv1alpha1.Agent           `json:"agent"`
	Policies    []kapv1alpha1.AgentPolicy   `json:"policies,omitempty"`
	Providers   []kapv1alpha1.ModelProvider `json:"providers,omitempty"`
	ToolServers []kapv1alpha1.ToolServer    `json:"toolServers,omitempty"`

	// Peers lists the agents that the agent may call: those that its spec
	// grants and that admit it.
	Peers []PeerRef `json:"peers,omitempty"`

	// Credentials maps "<secret name>/<key>" to the referenced secret value.
	Credentials map[string]string `json:"credentials,omitempty"`

	// StoppedRuns maps the IDs of runs that operators stopped to the reason.
	StoppedRuns map[string]string `json:"stoppedRuns,omitempty"`

	// Budgets lists the AgentBudgets that select the agent.
	Budgets []BudgetRef `json:"budgets,omitempty"`
}

// BudgetRef identifies an AgentBudget in the agent's namespace.
type BudgetRef struct {
	Name string `json:"name"`
	// Enforce blocks model calls once the budget is exhausted.
	Enforce bool `json:"enforce,omitempty"`
}

// PeerRef identifies an agent that the agent may call.
type PeerRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// URL is the base URL of the agent's A2A server.
	URL string `json:"url"`
}

// CredentialKey returns the key of a secret reference in Bundle.Credentials.
func CredentialKey(ref *kapv1alpha1.SecretKeyReference) string {
	return ref.Name + "/" + ref.Key
}

// Provider is a model provider prepared for proxying.
type Provider struct {
	Name       string
	Type       kapv1alpha1.ProviderType
	BaseURL    *url.URL
	Credential string
	pricing    map[string]llm.Pricing
}

// Pricing returns the pricing of a model, or zero pricing if it is not listed.
func (p *Provider) Pricing(model string) llm.Pricing {
	return p.pricing[model]
}

// ToolServer is a tool server prepared for proxying.
type ToolServer struct {
	Name       string
	URL        *url.URL
	Credential string
	// IdentityHeader is the header that carries the agent's identity token,
	// or empty if the server does not receive one.
	IdentityHeader string
}

// Peer is another agent prepared for proxying.
type Peer struct {
	Ref policy.AgentRef
	// URL is the base URL of the agent's A2A server, or nil if the agent does
	// not exist, serves no A2A at a valid URL or does not admit calls of this
	// agent.
	URL *url.URL
}

// Snapshot is the immutable configuration enforced by the data plane.
type Snapshot struct {
	Version      string
	Agent        policy.Agent
	Capabilities *policy.Capabilities
	Policies     []*policy.CompiledPolicy
	Limits       run.Limits
	Providers    map[string]*Provider
	ToolServers  map[string]*ToolServer
	// Peers maps the names of the agents granted by the agent's spec to the
	// agents.
	Peers map[string]*Peer
	// A2A describes how other agents may call the agent. It is nil if they may
	// not.
	A2A            *kapv1alpha1.A2ASpec
	PayloadCapture kapv1alpha1.PayloadCaptureMode
	Suspended      bool
	Quarantined    bool
	StoppedRuns    map[string]string
	Budgets        []BudgetRef
}

// Build compiles a bundle into a snapshot.
//
// A policy in Enforce mode whose rules do not compile is replaced by a rule
// that denies every request of the agents it selects, so that a broken policy
// fails closed. Invalid policies in DryRun mode are ignored.
func Build(compiler *policy.Compiler, b *Bundle) (*Snapshot, error) {
	agent := &b.Agent
	limits, err := run.LimitsFrom(agent.Spec.Limits)
	if err != nil {
		return nil, fmt.Errorf("agent limits: %w", err)
	}
	s := &Snapshot{
		Version: b.Version,
		Agent: policy.Agent{
			Name:      agent.Name,
			Namespace: agent.Namespace,
			Mode:      agent.Spec.Mode,
			Labels:    agent.Labels,
		},
		Capabilities:   policy.NewCapabilities(agent.Namespace, &agent.Spec),
		Limits:         limits,
		Providers:      map[string]*Provider{},
		ToolServers:    map[string]*ToolServer{},
		Peers:          map[string]*Peer{},
		A2A:            agent.Spec.A2A,
		PayloadCapture: kapv1alpha1.PayloadCaptureMetadata,
		Suspended:      agent.Spec.Suspend,
		Quarantined:    agent.Spec.Quarantine != nil,
		StoppedRuns:    b.StoppedRuns,
		Budgets:        b.Budgets,
	}
	if o := agent.Spec.Observability; o != nil && o.PayloadCapture != "" {
		s.PayloadCapture = o.PayloadCapture
	}

	for i := range b.Policies {
		p := &b.Policies[i]
		cp, err := compiler.Compile(p)
		if err != nil {
			if p.Spec.Mode == kapv1alpha1.PolicyModeDryRun {
				continue
			}
			cp = failClosedPolicy(p, err)
		}
		if cp.Selects(agent.Labels) {
			s.Policies = append(s.Policies, cp)
		}
	}

	var errs []error
	for i := range b.Providers {
		p, err := buildProvider(&b.Providers[i], b.Credentials)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		s.Providers[p.Name] = p
	}
	for i := range b.ToolServers {
		ts, err := buildToolServer(&b.ToolServers[i], b.Credentials)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		s.ToolServers[ts.Name] = ts
	}
	for i := range agent.Spec.Agents {
		a := &agent.Spec.Agents[i]
		s.Peers[a.Agent] = &Peer{Ref: policy.AgentRef{Namespace: a.NamespaceOr(agent.Namespace), Name: a.Agent}}
	}
	for _, ref := range b.Peers {
		peer := s.Peers[ref.Name]
		if peer == nil || peer.Ref.Namespace != ref.Namespace {
			continue
		}
		// The owner of the called agent declares the URL, and must not be able to
		// make the configuration of the calling agent invalid.
		if u, err := parseBaseURL(ref.URL); err == nil {
			peer.URL = u
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return s, nil
}

func failClosedPolicy(p *kapv1alpha1.AgentPolicy, compileErr error) *policy.CompiledPolicy {
	key := p.Namespace + "/" + p.Name
	selector := labels.Everything()
	if s, err := metaSelector(p); err == nil {
		selector = s
	}
	return &policy.CompiledPolicy{
		Key:      key,
		Selector: selector,
		Rules: []policy.CompiledRule{{
			Name:    "invalid-policy",
			Action:  kapv1alpha1.RuleActionDeny,
			Message: fmt.Sprintf("policy %s is invalid and denies all requests until it is fixed: %v", key, compileErr),
		}},
	}
}

func buildProvider(mp *kapv1alpha1.ModelProvider, creds map[string]string) (*Provider, error) {
	base, err := parseBaseURL(mp.Spec.EffectiveBaseURL())
	if err != nil {
		return nil, fmt.Errorf("model provider %s: %w", mp.Name, err)
	}
	p := &Provider{Name: mp.Name, Type: mp.Spec.Type, BaseURL: base, pricing: map[string]llm.Pricing{}}
	if ref := mp.Spec.CredentialsRef; ref != nil {
		p.Credential = creds[CredentialKey(ref)]
	}
	for _, m := range mp.Spec.Models {
		pricing, err := llm.PricingFrom(m.Pricing)
		if err != nil {
			return nil, fmt.Errorf("model provider %s, model %s: %w", mp.Name, m.Name, err)
		}
		p.pricing[m.Name] = pricing
	}
	return p, nil
}

func buildToolServer(ts *kapv1alpha1.ToolServer, creds map[string]string) (*ToolServer, error) {
	u, err := parseBaseURL(ts.Spec.URL)
	if err != nil {
		return nil, fmt.Errorf("tool server %s: %w", ts.Name, err)
	}
	s := &ToolServer{Name: ts.Name, URL: u, IdentityHeader: ts.Spec.IdentityTokenHeader()}
	if ref := ts.Spec.CredentialsRef; ref != nil {
		s.Credential = creds[CredentialKey(ref)]
	}
	return s, nil
}

func parseBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid URL %q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("invalid URL %q: an http or https URL with a host is required", raw)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	return u, nil
}
