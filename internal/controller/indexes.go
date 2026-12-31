package controller

import (
	"context"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// Field indexes registered with the manager's cache.
const (
	// indexAgentProviders indexes Agents by the ModelProviders they reference.
	indexAgentProviders = ".spec.models.provider"
	// indexAgentToolServers indexes Agents by the ToolServers they reference.
	indexAgentToolServers = ".spec.tools.server"
	// indexAgentIdentityProvider indexes Agents by the IdentityProvider of their
	// users.
	indexAgentIdentityProvider = ".spec.users.identityProvider"
	// indexAgentCallees indexes Agents by "<namespace>/<name>" of the agents they
	// may call.
	indexAgentCallees = ".spec.agents"
	// indexTaskAgent indexes AgentTasks by the Agent that executes them.
	indexTaskAgent = ".spec.agent"
)

// SetupIndexes registers the field indexes used by the reconcilers.
func SetupIndexes(ctx context.Context, mgr manager.Manager) error {
	idx := mgr.GetFieldIndexer()
	if err := idx.IndexField(ctx, &kapv1alpha1.Agent{}, indexAgentProviders, func(o client.Object) []string {
		a := o.(*kapv1alpha1.Agent)
		out := make([]string, 0, len(a.Spec.Models))
		for _, m := range a.Spec.Models {
			out = append(out, m.Provider)
		}
		return out
	}); err != nil {
		return err
	}
	if err := idx.IndexField(ctx, &kapv1alpha1.Agent{}, indexAgentToolServers, func(o client.Object) []string {
		a := o.(*kapv1alpha1.Agent)
		out := make([]string, 0, len(a.Spec.Tools))
		for _, t := range a.Spec.Tools {
			out = append(out, t.Server)
		}
		return out
	}); err != nil {
		return err
	}
	if err := idx.IndexField(ctx, &kapv1alpha1.Agent{}, indexAgentIdentityProvider, func(o client.Object) []string {
		if u := o.(*kapv1alpha1.Agent).Spec.Users; u != nil {
			return []string{u.IdentityProvider}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := idx.IndexField(ctx, &kapv1alpha1.Agent{}, indexAgentCallees, func(o client.Object) []string {
		a := o.(*kapv1alpha1.Agent)
		out := make([]string, 0, len(a.Spec.Agents))
		for i := range a.Spec.Agents {
			out = append(out, a.Spec.Agents[i].NamespaceOr(a.Namespace)+"/"+a.Spec.Agents[i].Agent)
		}
		return out
	}); err != nil {
		return err
	}
	return idx.IndexField(ctx, &kapv1alpha1.AgentTask{}, indexTaskAgent, func(o client.Object) []string {
		return []string{o.(*kapv1alpha1.AgentTask).Spec.Agent}
	})
}

// requestsForIndex lists objects of the given list type whose index field
// equals obj's name and returns reconcile requests for them.
func requestsForIndex(ctx context.Context, c client.Client, list client.ObjectList, index string, obj client.Object) []reconcile.Request {
	if err := c.List(ctx, list, client.InNamespace(obj.GetNamespace()), client.MatchingFields{index: obj.GetName()}); err != nil {
		return nil
	}
	return requestsForList(list)
}

// requestsForNamespace returns reconcile requests for every object of the given
// list type in obj's namespace.
func requestsForNamespace(ctx context.Context, c client.Client, list client.ObjectList, obj client.Object) []reconcile.Request {
	if err := c.List(ctx, list, client.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}
	return requestsForList(list)
}

func requestsForList(list client.ObjectList) []reconcile.Request {
	var reqs []reconcile.Request
	_ = meta.EachListItem(list, func(o runtime.Object) error {
		if obj, ok := o.(client.Object); ok {
			reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(obj)})
		}
		return nil
	})
	return reqs
}
