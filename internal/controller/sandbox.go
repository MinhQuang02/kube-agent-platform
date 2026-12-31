package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	sandboxv1beta1 "sigs.k8s.io/agent-sandbox/api/v1beta1"
	sandboxextv1beta1 "sigs.k8s.io/agent-sandbox/extensions/api/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/source"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/revision"
)

// sandboxRetryInterval is how often the cluster is checked for agent-sandbox
// while it is not installed.
const sandboxRetryInterval = 30 * time.Second

// maxPoolNameLength leaves room for the suffix of the sandboxes' names.
const maxPoolNameLength = 57

// Sandboxes finds out whether agent-sandbox, which provides warm pools, is
// installed. Its objects are watched from then on, so that it can be installed
// while the controller runs.
type Sandboxes struct {
	mgr       ctrl.Manager
	installed atomic.Bool
	watches   []func() error
}

// NewSandboxes registers the check for agent-sandbox with a manager.
func NewSandboxes(mgr ctrl.Manager) (*Sandboxes, error) {
	s := &Sandboxes{mgr: mgr}
	return s, mgr.Add(s)
}

// Installed reports whether agent-sandbox is installed.
func (s *Sandboxes) Installed() bool { return s != nil && s.installed.Load() }

// watch makes c reconcile the owners of objects of agent-sandbox once it is
// installed.
func (s *Sandboxes) watch(c controller.Controller, obj, owner client.Object) {
	if s == nil {
		return
	}
	s.watches = append(s.watches, func() error {
		return c.Watch(source.Kind(s.mgr.GetCache(), obj,
			handler.EnqueueRequestForOwner(s.mgr.GetScheme(), s.mgr.GetRESTMapper(), owner, handler.OnlyControllerOwner())))
	})
}

// Start implements manager.Runnable.
func (s *Sandboxes) Start(ctx context.Context) error {
	gk := sandboxextv1beta1.GroupVersion.WithKind("SandboxClaim").GroupKind()
	for {
		_, err := s.mgr.GetRESTMapper().RESTMapping(gk, sandboxextv1beta1.GroupVersion.Version)
		switch {
		case err == nil:
			for _, watch := range s.watches {
				if err := watch(); err != nil {
					return fmt.Errorf("watching objects of agent-sandbox: %w", err)
				}
			}
			s.installed.Store(true)
			log.FromContext(ctx).Info("agent-sandbox is installed; warm pools are available")
			return nil
		case !meta.IsNoMatchError(err):
			log.FromContext(ctx).Error(err, "checking for agent-sandbox failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(sandboxRetryInterval):
		}
	}
}

// PodInjector adds the data plane to a pod template, like the admission webhook
// does to pods.
type PodInjector interface {
	InjectTemplate(ctx context.Context, agent *kapv1alpha1.Agent, tpl *corev1.PodTemplateSpec) error
}

// +kubebuilder:rbac:groups=extensions.agents.x-k8s.io,resources=sandboxtemplates;sandboxwarmpools;sandboxclaims,verbs=get;list;watch;create;update;patch;delete

func warmPool(agent *kapv1alpha1.Agent) *kapv1alpha1.WarmPoolSpec {
	if agent.Spec.Mode != kapv1alpha1.AgentModeTask || agent.Spec.Workload.Template == nil || agent.Spec.Runtime == nil {
		return nil
	}
	return agent.Spec.Runtime.WarmPool
}

// reconcileWarmPool maintains the SandboxTemplate and the SandboxWarmPool of an
// agent and reports them in its status.
func (r *AgentReconciler) reconcileWarmPool(ctx context.Context, agent *kapv1alpha1.Agent) error {
	st := &agent.Status
	spec := warmPool(agent)
	previous := st.WarmPool
	st.WarmPool = nil
	if spec == nil {
		meta.RemoveStatusCondition(&st.Conditions, kapv1alpha1.ConditionWarmPoolReady)
	}
	if !r.Sandboxes.Installed() {
		if spec != nil {
			setCondition(&st.Conditions, agent.Generation, kapv1alpha1.ConditionWarmPoolReady, false, kapv1alpha1.ReasonAgentSandboxMissing,
				"agent-sandbox is not installed in the cluster; each task starts a pod of its own")
		}
		return nil
	}
	if spec == nil {
		return r.deleteWarmPools(ctx, agent, "")
	}
	if hasRollout(agent) && st.StableRevision == "" {
		setCondition(&st.Conditions, agent.Generation, kapv1alpha1.ConditionWarmPoolReady, false, kapv1alpha1.ReasonWaitingForSandboxes,
			"the agent has no stable revision yet")
		return nil
	}

	tpl, err := r.sandboxTemplate(ctx, agent)
	if err != nil {
		st.WarmPool = previous
		return fmt.Errorf("building the sandbox template: %w", err)
	}
	if err := r.applyOwned(ctx, agent, tpl); err != nil {
		st.WarmPool = previous
		return err
	}
	size := spec.Size
	if agent.Spec.Suspend {
		size = 0
	}
	pool := desiredWarmPool(agent, tpl.Name, size)
	if err := r.applyOwned(ctx, agent, pool); err != nil {
		st.WarmPool = previous
		return err
	}
	current := &sandboxextv1beta1.SandboxWarmPool{}
	err = r.Get(ctx, client.ObjectKeyFromObject(pool), current)
	if client.IgnoreNotFound(err) != nil {
		st.WarmPool = previous
		return err
	}
	ready := min(current.Status.ReadyReplicas, size)
	st.WarmPool = &kapv1alpha1.WarmPoolStatus{Name: pool.Name, Size: size, Ready: ready}
	if hasRollout(agent) {
		st.WarmPool.Revision = st.StableRevision
	}
	if ready == size {
		setCondition(&st.Conditions, agent.Generation, kapv1alpha1.ConditionWarmPoolReady, true, kapv1alpha1.ReasonSandboxesReady, "")
	} else {
		setCondition(&st.Conditions, agent.Generation, kapv1alpha1.ConditionWarmPoolReady, false, kapv1alpha1.ReasonWaitingForSandboxes,
			fmt.Sprintf("%d of %d sandboxes are ready", ready, size))
	}
	return r.deleteWarmPools(ctx, agent, pool.Name)
}

// deleteWarmPools deletes the warm pools of an agent except the one named keep.
// Sandboxes that execute a task belong to their claim and are not affected.
func (r *AgentReconciler) deleteWarmPools(ctx context.Context, agent *kapv1alpha1.Agent, keep string) error {
	opts := []client.ListOption{client.InNamespace(agent.Namespace), client.MatchingLabels(agentSelectorLabels(agent))}
	pools := &sandboxextv1beta1.SandboxWarmPoolList{}
	if err := r.List(ctx, pools, opts...); err != nil {
		return fmt.Errorf("listing warm pools: %w", err)
	}
	templates := &sandboxextv1beta1.SandboxTemplateList{}
	if err := r.List(ctx, templates, opts...); err != nil {
		return fmt.Errorf("listing sandbox templates: %w", err)
	}
	var old []client.Object
	for i := range pools.Items {
		old = append(old, &pools.Items[i])
	}
	for i := range templates.Items {
		old = append(old, &templates.Items[i])
	}
	for _, obj := range old {
		if obj.GetName() == keep {
			continue
		}
		if err := deleteIfOwned(ctx, r.Client, agent, obj); err != nil {
			return err
		}
	}
	return nil
}

// sandboxTemplate returns the template of the pods in the agent's warm pool. It
// is named after its content: any change of what the pods would be, including the
// injected containers, results in a new pool, and a task that is created
// afterwards never runs in a sandbox of the old one.
func (r *AgentReconciler) sandboxTemplate(ctx context.Context, agent *kapv1alpha1.Agent) (*sandboxextv1beta1.SandboxTemplate, error) {
	effective, err := revision.Effective(ctx, r.Client, agent, "")
	if err != nil {
		return nil, err
	}
	labels := map[string]string{}
	if hasRollout(agent) {
		labels[kapv1alpha1.LabelRevision] = agent.Status.StableRevision
	}
	pod := runPodTemplate(effective, labels)
	// A failed run is not retried in place, as for Jobs.
	pod.Spec.RestartPolicy = corev1.RestartPolicyNever
	if r.Injector != nil {
		if err := r.Injector.InjectTemplate(ctx, effective, &pod); err != nil {
			return nil, err
		}
	}
	spec := sandboxextv1beta1.SandboxTemplateSpec{
		SandboxBlueprint: sandboxv1beta1.SandboxBlueprint{
			PodTemplate: sandboxv1beta1.PodTemplate{
				ObjectMeta: sandboxv1beta1.PodMetadata{Labels: maps.Clone(pod.Labels), Annotations: maps.Clone(pod.Annotations)},
				Spec:       pod.Spec,
			},
			Service:         ptr.To(false),
			FailedPodPolicy: sandboxv1beta1.FailedPodPolicyRetain,
		},
		// The sidecar governs the traffic of the pods.
		NetworkPolicyManagement: sandboxextv1beta1.NetworkPolicyManagementUnmanaged,
		EnvVarsInjectionPolicy:  sandboxextv1beta1.EnvVarsInjectionPolicyDisallowed,
	}
	encoded, err := json.Marshal(&spec)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(encoded)
	return &sandboxextv1beta1.SandboxTemplate{
		TypeMeta: metav1.TypeMeta{APIVersion: sandboxextv1beta1.GroupVersion.String(), Kind: "SandboxTemplate"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      boundedNameTo(maxPoolNameLength, agent.Name+"-"+hex.EncodeToString(sum[:])[:8]),
			Namespace: agent.Namespace,
			Labels:    objectLabels(agent),
		},
		Spec: spec,
	}, nil
}

func desiredWarmPool(agent *kapv1alpha1.Agent, template string, size int32) *sandboxextv1beta1.SandboxWarmPool {
	return &sandboxextv1beta1.SandboxWarmPool{
		TypeMeta: metav1.TypeMeta{APIVersion: sandboxextv1beta1.GroupVersion.String(), Kind: "SandboxWarmPool"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      template,
			Namespace: agent.Namespace,
			Labels:    objectLabels(agent),
		},
		Spec: sandboxextv1beta1.SandboxWarmPoolSpec{
			Replicas:    ptr.To(size),
			TemplateRef: sandboxextv1beta1.SandboxTemplateRef{Name: template},
		},
	}
}

// desiredSandboxClaim returns the claim that executes a task in a sandbox of a
// warm pool. The claim is retained when its sandbox is deleted, so that the reason
// can be reported.
func desiredSandboxClaim(agent *kapv1alpha1.Agent, task *kapv1alpha1.AgentTask, pool string, now time.Time) *sandboxextv1beta1.SandboxClaim {
	labels := objectLabels(agent)
	labels[kapv1alpha1.LabelAgentTask] = task.Name
	claim := &sandboxextv1beta1.SandboxClaim{
		TypeMeta: metav1.TypeMeta{APIVersion: sandboxextv1beta1.GroupVersion.String(), Kind: "SandboxClaim"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      task.Name,
			Namespace: task.Namespace,
			Labels:    labels,
		},
		Spec: sandboxextv1beta1.SandboxClaimSpec{WarmPoolRef: sandboxextv1beta1.SandboxWarmPoolRef{Name: pool}},
	}
	seconds, ttl := maxDurationSeconds(agent), task.Spec.TTLSecondsAfterFinished
	if seconds != nil || ttl != nil {
		claim.Spec.Lifecycle = &sandboxextv1beta1.Lifecycle{
			TTLSecondsAfterFinished: ttl,
			ShutdownPolicy:          sandboxextv1beta1.ShutdownPolicyRetain,
		}
		if seconds != nil {
			claim.Spec.Lifecycle.ShutdownTime = ptr.To(metav1.NewTime(now.Add(time.Duration(*seconds) * time.Second)))
		}
	}
	return claim
}
