package server

import (
	"maps"
	"slices"
	"sync"

	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
)

// topic names a part of the platform's resources that waiting requests depend on.
type topic struct {
	kind            topicKind
	namespace, name string
}

type topicKind int

const (
	// topicAgent is an agent with its revisions.
	topicAgent topicKind = iota
	// topicNamespace contains the policies, budgets, providers, tool servers and
	// identity providers of a namespace.
	topicNamespace
	// topicIdentity contains only the identity providers of a namespace, on which
	// the agents of other namespaces may depend.
	topicIdentity
	// topicTasks contains the tasks of a namespace.
	topicTasks
)

func agentTopic(namespace, name string) topic { return topic{topicAgent, namespace, name} }
func namespaceTopic(namespace string) topic   { return topic{topicNamespace, namespace, ""} }
func identityTopic(namespace string) topic    { return topic{topicIdentity, namespace, ""} }
func tasksTopic(namespace string) topic       { return topic{topicTasks, namespace, ""} }

// Notifier wakes up long-polling requests when a resource that they depend on
// changed. Requests name these resources, so that a change in a large fleet does not
// make the server evaluate the requests of all sidecars.
type Notifier struct {
	mu      sync.Mutex
	waiting map[topic]map[*waiter]struct{}
}

type waiter struct {
	ch     chan struct{}
	topics []topic
}

// Watch returns a channel that is closed at the next change of one of the topics.
// The caller must call stop when it no longer waits.
func (n *Notifier) Watch(topics ...topic) (changed <-chan struct{}, stop func()) {
	w := &waiter{ch: make(chan struct{}), topics: topics}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.waiting == nil {
		n.waiting = map[topic]map[*waiter]struct{}{}
	}
	for _, t := range topics {
		if n.waiting[t] == nil {
			n.waiting[t] = map[*waiter]struct{}{}
		}
		n.waiting[t][w] = struct{}{}
	}
	return w.ch, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.remove(w)
	}
}

// remove forgets a waiter. The caller holds the mutex.
func (n *Notifier) remove(w *waiter) {
	for _, t := range w.topics {
		delete(n.waiting[t], w)
		if len(n.waiting[t]) == 0 {
			delete(n.waiting, t)
		}
	}
	w.topics = nil
}

// Notify signals a change of topics.
func (n *Notifier) Notify(topics ...topic) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.notify(topics)
}

// NotifyAll signals that any topic may have changed.
func (n *Notifier) NotifyAll() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.notify(slices.Collect(maps.Keys(n.waiting)))
}

func (n *Notifier) notify(topics []topic) {
	for _, t := range topics {
		for w := range maps.Clone(n.waiting[t]) {
			close(w.ch)
			n.remove(w)
		}
	}
}

// bundleTopics returns the resources that the bundle of an agent depends on: besides
// the agent and its namespace, the agents that it may call and their identity
// providers.
func bundleTopics(namespace, name string, b *config.Bundle) []topic {
	topics := []topic{agentTopic(namespace, name), namespaceTopic(namespace)}
	if b == nil {
		return topics
	}
	for i := range b.Agent.Spec.Agents {
		a := &b.Agent.Spec.Agents[i]
		ns := a.NamespaceOr(namespace)
		topics = append(topics, agentTopic(ns, a.Agent), identityTopic(ns))
	}
	return topics
}

// handler returns an event handler that notifies the topics of the objects that are
// added, deleted, or changed in a way that matters to sidecars. The status of most
// resources changes much more often than what sidecars enforce.
func (n *Notifier) handler() toolscache.ResourceEventHandler {
	return toolscache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) {
			if o, ok := obj.(client.Object); ok {
				n.Notify(objectTopics(o)...)
			}
		},
		UpdateFunc: func(before, after any) {
			o, ok := before.(client.Object)
			u, ok2 := after.(client.Object)
			if ok && ok2 && affectsSidecars(o, u) {
				n.Notify(objectTopics(u)...)
			}
		},
		DeleteFunc: func(obj any) {
			if d, ok := obj.(toolscache.DeletedFinalStateUnknown); ok {
				obj = d.Obj
			}
			if o, ok := obj.(client.Object); ok {
				n.Notify(objectTopics(o)...)
			}
		},
	}
}

// affectsSidecars reports whether an update changes what the server tells sidecars.
func affectsSidecars(before, after client.Object) bool {
	if before.GetUID() != after.GetUID() || before.GetGeneration() != after.GetGeneration() || !maps.Equal(before.GetLabels(), after.GetLabels()) {
		return true
	}
	switch o := before.(type) {
	case *kapv1alpha1.Agent:
		// Annotations stop runs, and the status selects the revision.
		u := after.(*kapv1alpha1.Agent)
		return !maps.Equal(o.Annotations, u.Annotations) || assignedRevisions(o) != assignedRevisions(u)
	case *kapv1alpha1.AgentTask:
		u := after.(*kapv1alpha1.AgentTask)
		return o.Status.RunID != u.Status.RunID || o.IsFinished() != u.IsFinished()
	}
	return false
}

// objectTopics returns the topics that an object belongs to.
func objectTopics(o client.Object) []topic {
	switch o := o.(type) {
	case *kapv1alpha1.Agent:
		return []topic{agentTopic(o.Namespace, o.Name)}
	case *kapv1alpha1.AgentRevision:
		return []topic{agentTopic(o.Namespace, o.Spec.Agent)}
	case *kapv1alpha1.IdentityProvider:
		return []topic{namespaceTopic(o.Namespace), identityTopic(o.Namespace)}
	case *kapv1alpha1.AgentTask:
		return []topic{tasksTopic(o.Namespace)}
	}
	return []topic{namespaceTopic(o.GetNamespace())}
}

// assignedRevisions returns the revisions that may govern pods of an agent.
func assignedRevisions(a *kapv1alpha1.Agent) [3]string {
	r := [3]string{a.Status.StableRevision, a.Status.CandidateRevision}
	if a.Status.Rollout != nil {
		r[2] = a.Status.Rollout.ReplacedRevision
	}
	return r
}
