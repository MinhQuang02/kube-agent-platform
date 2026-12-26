package policy

import (
	"fmt"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/match"
)

// Capabilities is the set of models, tools, agents and egress hosts granted to
// an agent.
// The zero value grants nothing.
type Capabilities struct {
	// models maps a provider name to its allowed model patterns. A nil slice
	// allows every model of the provider.
	models map[string][]string
	// tools maps a server name to its allowed tool patterns. A nil slice allows
	// every tool of the server.
	tools map[string][]string
	// agents holds the agents that may be called.
	agents map[AgentRef]bool
	hosts  []string
}

// NewCapabilities builds the capability set declared by the spec of an Agent
// in a namespace.
func NewCapabilities(namespace string, spec *kapv1alpha1.AgentSpec) *Capabilities {
	c := &Capabilities{
		models: make(map[string][]string, len(spec.Models)),
		tools:  make(map[string][]string, len(spec.Tools)),
		agents: make(map[AgentRef]bool, len(spec.Agents)),
	}
	for _, m := range spec.Models {
		c.models[m.Provider] = nilIfEmpty(m.Allow)
	}
	for _, t := range spec.Tools {
		c.tools[t.Server] = nilIfEmpty(t.Allow)
	}
	for _, a := range spec.Agents {
		c.agents[AgentRef{Namespace: a.NamespaceOr(namespace), Name: a.Agent}] = true
	}
	if spec.Egress != nil {
		c.hosts = append([]string(nil), spec.Egress.AllowedHosts...)
	}
	return c
}

// Check reports whether the request is granted. When it is not, the returned
// string explains why.
func (c *Capabilities) Check(req Request) (bool, string) {
	switch req.Operation {
	case kapv1alpha1.OperationModelCall:
		return checkNamed(c.models, req.Provider, req.Model, "model provider", "model")
	case kapv1alpha1.OperationToolCall:
		return checkNamed(c.tools, req.Server, req.Tool, "tool server", "tool")
	case kapv1alpha1.OperationAgentCall:
		if c.agents[req.Peer] {
			return true, ""
		}
		return false, fmt.Sprintf("agent %q is not granted to the agent", req.Peer)
	case kapv1alpha1.OperationEgress:
		if match.AnyHost(c.hosts, req.Host) {
			return true, ""
		}
		return false, fmt.Sprintf("egress to host %q is not granted to the agent", req.Host)
	default:
		return false, fmt.Sprintf("unknown operation %q", req.Operation)
	}
}

// GrantsProvider reports whether any model of a provider is granted.
func (c *Capabilities) GrantsProvider(provider string) bool {
	_, ok := c.models[provider]
	return ok
}

// GrantsServer reports whether any tool of a server is granted.
func (c *Capabilities) GrantsServer(server string) bool {
	_, ok := c.tools[server]
	return ok
}

// GrantsAgent reports whether calls to an agent are granted.
func (c *Capabilities) GrantsAgent(ref AgentRef) bool { return c.agents[ref] }

// GrantsModel reports whether a model of a provider is granted.
func (c *Capabilities) GrantsModel(provider, model string) bool {
	ok, _ := checkNamed(c.models, provider, model, "", "")
	return ok
}

// GrantsTool reports whether a tool of a server is granted.
func (c *Capabilities) GrantsTool(server, tool string) bool {
	ok, _ := checkNamed(c.tools, server, tool, "", "")
	return ok
}

func checkNamed(grants map[string][]string, parent, name, parentKind, kind string) (bool, string) {
	patterns, ok := grants[parent]
	if !ok {
		return false, fmt.Sprintf("%s %q is not granted to the agent", parentKind, parent)
	}
	if patterns == nil || match.AnyGlob(patterns, name) {
		return true, ""
	}
	return false, fmt.Sprintf("%s %q of %s %q is not granted to the agent", kind, name, parentKind, parent)
}

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return append([]string(nil), s...)
}
