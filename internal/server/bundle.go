package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/revision"
)

// BundleBuilder assembles the configuration bundle of an agent from the
// cluster's resources.
type BundleBuilder struct {
	// Reader reads platform resources, typically from an informer cache.
	Reader client.Reader
	// Secrets reads Secrets directly from the API server. Values are cached
	// in memory for SecretTTL.
	Secrets   client.Reader
	SecretTTL time.Duration
	now       func() time.Time

	reads   singleflight.Group
	mu      sync.Mutex
	secrets map[types.NamespacedName]cachedSecret
}

type cachedSecret struct {
	data    map[string][]byte
	found   bool
	fetched time.Time
}

// Build returns the bundle of an agent's pod that runs the given revision, which
// is empty unless the agent has a rollout. It returns a NotFound error if the agent
// does not exist.
func (b *BundleBuilder) Build(ctx context.Context, namespace, name, podRevision string) (*config.Bundle, error) {
	agent := &kapv1alpha1.Agent{}
	if err := b.Reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, agent); err != nil {
		return nil, err
	}
	agent, err := revision.Effective(ctx, b.Reader, agent, podRevision)
	if err != nil {
		return nil, err
	}
	agent.Spec.Rollout = nil
	bundle := &config.Bundle{Agent: kapv1alpha1.Agent{ObjectMeta: trimMeta(&agent.ObjectMeta), Spec: agent.Spec}}
	for key, reason := range agent.Annotations {
		if id, ok := strings.CutPrefix(key, kapv1alpha1.AnnotationStopRunPrefix); ok && id != "" {
			if bundle.StoppedRuns == nil {
				bundle.StoppedRuns = map[string]string{}
			}
			if reason == "" {
				reason = "stopped by an operator"
			}
			bundle.StoppedRuns[id] = reason
		}
	}

	policies := &kapv1alpha1.AgentPolicyList{}
	if err := b.Reader.List(ctx, policies, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("listing agent policies: %w", err)
	}
	agentLabels := labels.Set(agent.Labels)
	// Informer caches list objects in no particular order; the bundle's
	// version must only change with its content.
	slices.SortFunc(policies.Items, func(a, b kapv1alpha1.AgentPolicy) int { return strings.Compare(a.Name, b.Name) })
	for i := range policies.Items {
		p := &policies.Items[i]
		selector, err := metav1.LabelSelectorAsSelector(&p.Spec.AgentSelector)
		// Invalid selectors are passed on so that the data plane fails closed.
		if err != nil || selector.Matches(agentLabels) {
			bundle.Policies = append(bundle.Policies, kapv1alpha1.AgentPolicy{ObjectMeta: trimMeta(&p.ObjectMeta), Spec: p.Spec})
		}
	}

	budgets := &kapv1alpha1.AgentBudgetList{}
	if err := b.Reader.List(ctx, budgets, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("listing agent budgets: %w", err)
	}
	for i := range budgets.Items {
		ab := &budgets.Items[i]
		// A budget with an invalid selector is enforced, and its leases are
		// refused, so that it fails closed.
		if selected, err := BudgetSelects(ab, agent); selected || err != nil {
			bundle.Budgets = append(bundle.Budgets, config.BudgetRef{
				Name:     ab.Name,
				Enforce:  ab.Spec.OnExhausted != kapv1alpha1.ExhaustionActionAlert,
				Fallback: ab.Spec.ModelFallback,
			})
		}
	}
	slices.SortFunc(bundle.Budgets, func(a, b config.BudgetRef) int { return strings.Compare(a.Name, b.Name) })

	var refs []*kapv1alpha1.SecretKeyReference
	for _, m := range agent.Spec.Models {
		mp := &kapv1alpha1.ModelProvider{}
		if err := b.Reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: m.Provider}, mp); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, fmt.Errorf("reading model provider %s: %w", m.Provider, err)
		}
		bundle.Providers = append(bundle.Providers, kapv1alpha1.ModelProvider{ObjectMeta: trimMeta(&mp.ObjectMeta), Spec: mp.Spec})
		refs = append(refs, mp.Spec.CredentialsRef)
	}
	for _, t := range agent.Spec.Tools {
		ts := &kapv1alpha1.ToolServer{}
		if err := b.Reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: t.Server}, ts); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, fmt.Errorf("reading tool server %s: %w", t.Server, err)
		}
		bundle.ToolServers = append(bundle.ToolServers, kapv1alpha1.ToolServer{ObjectMeta: trimMeta(&ts.ObjectMeta), Spec: ts.Spec})
		refs = append(refs, ts.Spec.CredentialsRef)
	}

	if u := agent.Spec.Users; u != nil {
		ip, err := b.identityProvider(ctx, namespace, u.IdentityProvider)
		if err != nil {
			return nil, err
		}
		if ip != nil {
			bundle.IdentityProvider = &kapv1alpha1.IdentityProvider{ObjectMeta: trimMeta(&ip.ObjectMeta), Spec: ip.Spec}
			refs = append(refs, ip.Spec.ClientSecretRef())
		}
	}

	for i := range agent.Spec.Agents {
		a := &agent.Spec.Agents[i]
		peer := &kapv1alpha1.Agent{}
		if err := b.Reader.Get(ctx, types.NamespacedName{Namespace: a.NamespaceOr(namespace), Name: a.Agent}, peer); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, fmt.Errorf("reading agent %s: %w", a.Agent, err)
		}
		if !peer.Spec.A2A.Admits(peer.Namespace, namespace, name) {
			continue
		}
		ref := config.PeerRef{Namespace: peer.Namespace, Name: peer.Name, URL: peer.Spec.A2A.URL}
		if u := peer.Spec.Users; u != nil && len(u.Audiences) > 0 {
			ip, err := b.identityProvider(ctx, peer.Namespace, u.IdentityProvider)
			if err != nil {
				return nil, err
			}
			if ip != nil {
				ref.Users = &config.PeerUsers{Issuer: ip.Spec.Issuer, Audience: u.Audiences[0], Header: u.HeaderOrDefault()}
			}
		}
		bundle.Peers = append(bundle.Peers, ref)
	}

	for _, ref := range refs {
		if ref == nil {
			continue
		}
		data, err := b.secret(ctx, types.NamespacedName{Namespace: namespace, Name: ref.Name})
		if err != nil {
			return nil, err
		}
		if v, ok := data[ref.Key]; ok {
			if bundle.Credentials == nil {
				bundle.Credentials = map[string]string{}
			}
			bundle.Credentials[config.CredentialKey(ref)] = string(v)
		}
	}

	encoded, err := json.Marshal(bundle)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(encoded)
	bundle.Version = hex.EncodeToString(sum[:8])
	return bundle, nil
}

// identityProvider returns an IdentityProvider, or nil if it does not exist.
func (b *BundleBuilder) identityProvider(ctx context.Context, namespace, name string) (*kapv1alpha1.IdentityProvider, error) {
	ip := &kapv1alpha1.IdentityProvider{}
	switch err := b.Reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, ip); {
	case apierrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("reading identity provider %s: %w", name, err)
	}
	return ip, nil
}

// secret returns the data of a Secret, or nil if it does not exist.
func (b *BundleBuilder) secret(ctx context.Context, key types.NamespacedName) (map[string][]byte, error) {
	now := time.Now
	if b.now != nil {
		now = b.now
	}
	ttl := b.SecretTTL
	if ttl <= 0 {
		ttl = time.Minute
	}
	b.mu.Lock()
	if c, ok := b.secrets[key]; ok && now().Sub(c.fetched) < ttl {
		b.mu.Unlock()
		return c.data, nil
	}
	b.mu.Unlock()

	return shared(ctx, &b.reads, key.String(), func(ctx context.Context) (map[string][]byte, error) {
		s := &corev1.Secret{}
		err := b.Secrets.Get(ctx, key, s)
		if err != nil && !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("reading secret %s: %w", key.Name, err)
		}
		entry := cachedSecret{found: err == nil, fetched: now()}
		if entry.found {
			entry.data = s.Data
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.secrets == nil {
			b.secrets = map[types.NamespacedName]cachedSecret{}
		}
		b.secrets[key] = entry
		return entry.data, nil
	})
}

// trimMeta keeps only the metadata the data plane uses.
func trimMeta(m *metav1.ObjectMeta) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: m.Name, Namespace: m.Namespace, Labels: m.Labels, Generation: m.Generation}
}

// BudgetSelects reports whether an AgentBudget applies to an agent.
func BudgetSelects(b *kapv1alpha1.AgentBudget, agent *kapv1alpha1.Agent) (bool, error) {
	if b.Namespace != agent.Namespace {
		return false, nil
	}
	selector, err := metav1.LabelSelectorAsSelector(&b.Spec.AgentSelector)
	if err != nil {
		return false, fmt.Errorf("budget %s has an invalid agent selector: %w", b.Name, err)
	}
	return selector.Matches(labels.Set(agent.Labels)), nil
}
