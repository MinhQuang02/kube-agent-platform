// Package revision derives the revisions of agents and determines which one
// governs a pod.
//
// A revision is a snapshot of the settings of an agent that determine what it
// does: its pod template, runtime, grants and limits. During a rollout, the pods
// of the stable revision and of the candidate are governed by the snapshot of the
// revision that they run, not by the agent's current spec.
package revision

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// Snapshot returns the versioned settings of an agent, without the name of the
// agent and the number of the revision.
func Snapshot(spec *kapv1alpha1.AgentSpec) kapv1alpha1.AgentRevisionSpec {
	s := spec.DeepCopy()
	return kapv1alpha1.AgentRevisionSpec{
		Template: s.Workload.Template,
		Runtime:  versionedRuntime(s.Runtime),
		Models:   s.Models,
		Tools:    s.Tools,
		Agents:   s.Agents,
		Egress:   s.Egress,
		Limits:   s.Limits,

		Concurrency: s.Concurrency,
	}
}

// versionedRuntime returns the runtime settings without those that do not change
// what the agent does: the size of its warm pool.
func versionedRuntime(rt *kapv1alpha1.RuntimeSpec) *kapv1alpha1.RuntimeSpec {
	if rt == nil {
		return nil
	}
	out := *rt
	out.WarmPool = nil
	if out == (kapv1alpha1.RuntimeSpec{}) {
		return nil
	}
	return &out
}

// Hash identifies the settings of a revision. Revisions with the same settings
// have the same hash, regardless of their agent and number.
func Hash(spec *kapv1alpha1.AgentRevisionSpec) (string, error) {
	s := *spec
	s.Agent, s.Revision = "", 0
	s.Runtime = versionedRuntime(s.Runtime)
	data, err := json.Marshal(&s)
	if err != nil {
		return "", fmt.Errorf("encoding the settings of a revision: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// Apply returns a copy of the agent with the settings of a revision.
func Apply(agent *kapv1alpha1.Agent, rev *kapv1alpha1.AgentRevision) *kapv1alpha1.Agent {
	out, s := agent.DeepCopy(), rev.Spec.DeepCopy()
	out.Spec.Workload.Template = s.Template
	out.Spec.Runtime = s.Runtime
	if rt := agent.Spec.Runtime; rt != nil && rt.WarmPool != nil {
		if out.Spec.Runtime == nil {
			out.Spec.Runtime = &kapv1alpha1.RuntimeSpec{}
		}
		out.Spec.Runtime.WarmPool = ptr.To(*rt.WarmPool)
	}
	out.Spec.Models = s.Models
	out.Spec.Tools = s.Tools
	out.Spec.Agents = s.Agents
	out.Spec.Egress = s.Egress
	out.Spec.Limits = s.Limits
	out.Spec.Concurrency = s.Concurrency
	return out
}

// Governing returns the name of the revision that governs a pod of the agent,
// given the revision in the pod's label, or an empty string if the agent's spec
// governs it.
//
// Only the candidate, and the replaced revision while its pods still run, govern
// their own pods. Every other pod is governed by the stable revision, so that a
// pod cannot regain the grants of an earlier revision by naming it.
func Governing(agent *kapv1alpha1.Agent, podRevision string) string {
	st := &agent.Status
	if agent.Spec.Rollout == nil || st.StableRevision == "" {
		return ""
	}
	if podRevision != "" && (podRevision == st.CandidateRevision || (st.Rollout != nil && podRevision == st.Rollout.ReplacedRevision)) {
		return podRevision
	}
	return st.StableRevision
}

// Effective returns the agent as it governs a pod with the given revision label:
// with the settings of the revision that Governing returns.
func Effective(ctx context.Context, r client.Reader, agent *kapv1alpha1.Agent, podRevision string) (*kapv1alpha1.Agent, error) {
	name := Governing(agent, podRevision)
	if name == "" {
		return agent, nil
	}
	rev, err := Get(ctx, r, agent, name)
	if err != nil {
		return nil, err
	}
	return Apply(agent, rev), nil
}

// Get returns a revision of an agent.
func Get(ctx context.Context, r client.Reader, agent *kapv1alpha1.Agent, name string) (*kapv1alpha1.AgentRevision, error) {
	rev := &kapv1alpha1.AgentRevision{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: agent.Namespace, Name: name}, rev); err != nil {
		// The error is not that of a missing agent, which callers distinguish.
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("revision %s of agent %s does not exist", name, agent.Name)
		}
		return nil, fmt.Errorf("reading revision %s: %w", name, err)
	}
	if rev.Spec.Agent != agent.Name {
		return nil, fmt.Errorf("revision %s belongs to agent %s, not %s", name, rev.Spec.Agent, agent.Name)
	}
	return rev, nil
}

// Union returns the agent with the grants of every revision that governs pods of
// it, for answering what the agent may reach during a rollout.
func Union(ctx context.Context, r client.Reader, agent *kapv1alpha1.Agent) (*kapv1alpha1.Agent, error) {
	out, err := Effective(ctx, r, agent, "")
	if err != nil {
		return nil, err
	}
	others := []string{agent.Status.CandidateRevision}
	if ro := agent.Status.Rollout; ro != nil {
		others = append(others, ro.ReplacedRevision)
	}
	for _, name := range others {
		if name == "" || Governing(agent, name) != name || name == agent.Status.StableRevision {
			continue
		}
		rev, err := Get(ctx, r, agent, name)
		if err != nil {
			return nil, err
		}
		addGrants(&out.Spec, rev.Spec.DeepCopy(), agent.Namespace)
	}
	return out, nil
}

func addGrants(spec *kapv1alpha1.AgentSpec, s *kapv1alpha1.AgentRevisionSpec, namespace string) {
	for _, m := range s.Models {
		if i := slices.IndexFunc(spec.Models, func(o kapv1alpha1.ModelAccess) bool { return o.Provider == m.Provider }); i >= 0 {
			spec.Models[i].Allow = unionPatterns(spec.Models[i].Allow, m.Allow)
		} else {
			spec.Models = append(spec.Models, m)
		}
	}
	for _, t := range s.Tools {
		if i := slices.IndexFunc(spec.Tools, func(o kapv1alpha1.ToolAccess) bool { return o.Server == t.Server }); i >= 0 {
			spec.Tools[i].Allow = unionPatterns(spec.Tools[i].Allow, t.Allow)
		} else {
			spec.Tools = append(spec.Tools, t)
		}
	}
	for _, a := range s.Agents {
		if !grantsAgent(spec.Agents, &a, namespace) {
			spec.Agents = append(spec.Agents, a)
		}
	}
	if s.Egress != nil {
		if spec.Egress == nil {
			spec.Egress = &kapv1alpha1.EgressSpec{}
		}
		for _, h := range s.Egress.AllowedHosts {
			if !slices.Contains(spec.Egress.AllowedHosts, h) {
				spec.Egress.AllowedHosts = append(spec.Egress.AllowedHosts, h)
			}
		}
	}
}

// unionPatterns joins two lists of allowed names, of which an empty one allows
// all.
func unionPatterns(a, b []string) []string {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	out := slices.Clone(a)
	for _, p := range b {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func grantsAgent(agents []kapv1alpha1.AgentAccess, a *kapv1alpha1.AgentAccess, namespace string) bool {
	return slices.ContainsFunc(agents, func(o kapv1alpha1.AgentAccess) bool {
		return o.Agent == a.Agent && o.NamespaceOr(namespace) == a.NamespaceOr(namespace)
	})
}

// OnlyRevokes reports whether the only difference of a revision from an earlier one
// is that it lacks some of its grants. The comparison is literal: a grant that
// replaces a pattern with a narrower one counts as a new grant.
func OnlyRevokes(from, to *kapv1alpha1.AgentRevisionSpec, namespace string) (bool, error) {
	f, t := *from, *to
	f.Models, f.Tools, f.Agents, f.Egress = nil, nil, nil, nil
	t.Models, t.Tools, t.Agents, t.Egress = nil, nil, nil, nil
	fromHash, err := Hash(&f)
	if err != nil {
		return false, err
	}
	toHash, err := Hash(&t)
	if err != nil || fromHash != toHash {
		return false, err
	}
	for _, m := range to.Models {
		if !slices.ContainsFunc(from.Models, func(o kapv1alpha1.ModelAccess) bool {
			return o.Provider == m.Provider && covers(o.Allow, m.Allow)
		}) {
			return false, nil
		}
	}
	for _, a := range to.Tools {
		if !slices.ContainsFunc(from.Tools, func(o kapv1alpha1.ToolAccess) bool {
			return o.Server == a.Server && covers(o.Allow, a.Allow)
		}) {
			return false, nil
		}
	}
	for i := range to.Agents {
		if !grantsAgent(from.Agents, &to.Agents[i], namespace) {
			return false, nil
		}
	}
	if to.Egress != nil {
		for _, h := range to.Egress.AllowedHosts {
			if from.Egress == nil || !slices.Contains(from.Egress.AllowedHosts, h) {
				return false, nil
			}
		}
	}
	return true, nil
}

// covers reports whether every name that the list b allows is allowed by a.
func covers(a, b []string) bool {
	if len(a) == 0 {
		return true
	}
	return len(b) > 0 && !slices.ContainsFunc(b, func(p string) bool { return !slices.Contains(a, p) })
}
