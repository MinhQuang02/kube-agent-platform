// Package server implements the platform's server, which distributes the
// configuration of each agent, including its credentials, to the sidecars of
// the agent's pods.
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
)

// ConfigPath is the path of the configuration endpoint.
const ConfigPath = "/v1/sidecar/config"

// Notifier wakes up long-polling requests when configuration may have changed.
type Notifier struct {
	mu sync.Mutex
	ch chan struct{}
}

// Changed returns a channel that is closed at the next change.
func (n *Notifier) Changed() <-chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ch == nil {
		n.ch = make(chan struct{})
	}
	return n.ch
}

// Notify signals a change.
func (n *Notifier) Notify() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ch != nil {
		close(n.ch)
	}
	n.ch = make(chan struct{})
}

// Builder builds the bundle of an agent's pod that runs a revision.
type Builder interface {
	Build(ctx context.Context, namespace, agent, revision string) (*config.Bundle, error)
}

// ConfigHandler serves configuration bundles to sidecars.
//
// A sidecar sends GET ConfigPath with its projected service account token and
// the version of the bundle it enforces. The handler responds with the current
// bundle as soon as its version differs, waiting up to the requested duration
// for a change, and with 304 Not Modified if none occurs.
type ConfigHandler struct {
	Auth     Authenticator
	Builder  Builder
	Notifier *Notifier
	// Pods verifies that callers are pods governed by an agent.
	Pods *PodVerifier
	// MaxWait caps the long-polling duration requested by sidecars.
	MaxWait time.Duration
	Logger  *slog.Logger
}

func (h *ConfigHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ctx := r.Context()
	caller, agent, ok := identify(w, r, h.Auth, h.Pods, h.log())
	if !ok {
		return
	}

	known := r.URL.Query().Get("version")
	var wait time.Duration
	if v := r.URL.Query().Get("wait"); v != "" {
		var err error
		if wait, err = time.ParseDuration(v); err != nil || wait < 0 {
			http.Error(w, "invalid wait duration", http.StatusBadRequest)
			return
		}
	}
	wait = min(wait, h.MaxWait)
	features := strings.Split(r.URL.Query().Get("features"), ",")
	timer := time.NewTimer(wait)
	defer timer.Stop()

	for {
		changed := h.Notifier.Changed()
		bundle, err := h.Builder.Build(ctx, caller.Namespace, agent, caller.Revision)
		if err == nil && !slices.Contains(features, config.FeatureApprovals) {
			denyApprovals(bundle)
		}
		if err == nil && !slices.Contains(features, config.FeatureA2A) {
			dropAgentRules(bundle)
		}
		if err == nil && !slices.Contains(features, config.FeatureUsers) {
			dropUserTools(bundle)
		}
		switch {
		case apierrors.IsNotFound(err):
			http.Error(w, fmt.Sprintf("agent %s/%s does not exist", caller.Namespace, agent), http.StatusNotFound)
			return
		case err != nil:
			h.log().Error("building configuration failed", "namespace", caller.Namespace, "agent", agent, "error", err)
			http.Error(w, "the configuration could not be built", http.StatusInternalServerError)
			return
		case bundle.Version != known:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(bundle)
			return
		}
		select {
		case <-changed:
		case <-timer.C:
			w.WriteHeader(http.StatusNotModified)
			return
		case <-ctx.Done():
			return
		}
	}
}

// denyApprovals replaces the action of RequireApproval rules with Deny, for
// sidecars started by a version of the platform that does not know the action
// and would allow the calls. The bundle gets a version of its own: during an
// upgrade, such a sidecar may have received the unchanged rules, with the
// original version, from a server that does not replace them.
func denyApprovals(b *config.Bundle) {
	replaced := false
	for i := range b.Policies {
		p := &b.Policies[i]
		if !slices.ContainsFunc(p.Spec.Rules, func(r kapv1alpha1.PolicyRule) bool { return r.Action == kapv1alpha1.RuleActionRequireApproval }) {
			continue
		}
		// The rules may be shared with the informer cache.
		p.Spec.Rules = slices.Clone(p.Spec.Rules)
		for j := range p.Spec.Rules {
			r := &p.Spec.Rules[j]
			if r.Action != kapv1alpha1.RuleActionRequireApproval {
				continue
			}
			replaced = true
			r.Action, r.Approval = kapv1alpha1.RuleActionDeny, nil
			r.Message = strings.TrimSpace(r.Message + " The call requires approval, which the sidecar of this pod does not support; recreate the pod to update it.")
		}
	}
	if replaced {
		b.Version += "-denied"
	}
}

// dropAgentRules removes the rules that match called agents, for sidecars
// started by a version of the platform that does not know the criterion and
// would apply them to every request. Such sidecars do not relay calls to other
// agents. Like in denyApprovals, the bundle gets a version of its own.
func dropAgentRules(b *config.Bundle) {
	matchesAgents := func(r kapv1alpha1.PolicyRule) bool { return len(r.Match.Agents) > 0 }
	dropped := false
	for i := range b.Policies {
		p := &b.Policies[i]
		if slices.ContainsFunc(p.Spec.Rules, matchesAgents) {
			// The rules may be shared with the informer cache.
			p.Spec.Rules = slices.DeleteFunc(slices.Clone(p.Spec.Rules), matchesAgents)
			dropped = true
		}
	}
	if dropped {
		b.Version += "-no-a2a"
	}
}

// dropUserTools removes the tool servers that agents call on behalf of their
// users, for sidecars started by a version of the platform that would call them
// without the user's token. Such sidecars deny the calls. Like in denyApprovals,
// the bundle gets a version of its own.
func dropUserTools(b *config.Bundle) {
	n := len(b.ToolServers)
	b.ToolServers = slices.DeleteFunc(b.ToolServers, func(ts kapv1alpha1.ToolServer) bool { return ts.Spec.UserToken != nil })
	if len(b.ToolServers) < n {
		b.Version += "-no-users"
	}
}

func (h *ConfigHandler) log() *slog.Logger {
	if h.Logger == nil {
		return slog.Default()
	}
	return h.Logger
}
