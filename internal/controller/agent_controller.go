package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	sandboxextv1beta1 "sigs.k8s.io/agent-sandbox/extensions/api/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
)

// AgentReconciler reconciles Agent objects. For managed agents it maintains the
// agent's ServiceAccount, the Deployment or CronJob that runs it and, if it has a
// rollout, its revisions and the Deployment of the candidate. For every
// agent it maintains the quarantine NetworkPolicy, the PrometheusRule of its
// SLOs, and reports the governed pods.
type AgentReconciler struct {
	client.Client
	// APIReader reads revisions without a cache before new ones are created.
	APIReader client.Reader
	// RuleLabels are added to the PrometheusRules of SLOs, so that the
	// Prometheus instance's rule selector selects them.
	RuleLabels map[string]string
	// Recorder reports the progress of rollouts as events, if set.
	Recorder events.EventRecorder
	// Sandboxes tells whether warm pools are available. Injector adds the data
	// plane to the pods of warm pools before the admission webhook does, so that a
	// new version of it replaces them; nil if the webhook is disabled.
	Sandboxes *Sandboxes
	Injector  PodInjector
	// Now returns the current time; time.Now if nil.
	Now func() time.Time
}

func (r *AgentReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// sloRetryInterval is how often agents with SLOs are reconciled while the
// PrometheusRule API is not available.
const sloRetryInterval = 10 * time.Minute

// +kubebuilder:rbac:groups=kap.dev,resources=agents,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=kap.dev,resources=agents/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kap.dev,resources=agents/finalizers,verbs=update
// +kubebuilder:rbac:groups=kap.dev,resources=agentrevisions,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups=kap.dev,resources=agentrevisions/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=kap.dev,resources=modelproviders;toolservers;identityproviders,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=batch,resources=cronjobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=serviceaccounts,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=monitoring.coreos.com,resources=prometheusrules,verbs=get;create;update;patch;delete

// Reconcile brings the resources of an Agent to the desired state.
func (r *AgentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	agent := &kapv1beta1.Agent{}
	if err := r.Get(ctx, req.NamespacedName, agent); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !agent.DeletionTimestamp.IsZero() {
		// Owned objects are removed by the garbage collector.
		return ctrl.Result{}, nil
	}

	original := agent.DeepCopy()
	ro, reconcileErr := r.reconcileRollout(ctx, agent)
	if reconcileErr != nil {
		agent.Status = *original.Status.DeepCopy()
	} else if !equality.Semantic.DeepEqual(original.Status, agent.Status) {
		// The status determines the grants of the pods that the workloads start,
		// so it is written first. A decision that was based on an outdated agent
		// is discarded; the current one is reconciled when its event arrives.
		if err := r.Status().Patch(ctx, agent, client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})); err != nil {
			if apierrors.IsConflict(err) {
				return ctrl.Result{}, nil
			}
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
		original = agent.DeepCopy()
	}
	if ro != nil {
		for _, e := range ro.events {
			r.event(agent, e)
		}
		reconcileErr = r.recordPhases(ctx, agent, ro.revisions)
	}
	if reconcileErr == nil {
		reconcileErr = r.reconcileResources(ctx, agent, ro)
	}
	if reconcileErr == nil {
		reconcileErr = r.reconcileWarmPool(ctx, agent)
	}
	slo, sloErr := r.reconcileSLOs(ctx, agent)
	missing, refErr := r.missingReferences(ctx, agent)
	pods, podErr := r.countPods(ctx, agent)
	waiting, waitErr := r.waitingForPods(ctx, agent)

	r.computeStatus(agent, reconcileErr, missing, waiting, pods)
	if slo != nil {
		setCondition(&agent.Status.Conditions, agent.Generation, kapv1beta1.ConditionSLORulesReady, slo.ready, slo.reason, slo.message)
	} else if sloErr == nil {
		meta.RemoveStatusCondition(&agent.Status.Conditions, kapv1beta1.ConditionSLORulesReady)
	}
	if err := r.Status().Patch(ctx, agent, client.MergeFrom(original)); err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, errors.Join(reconcileErr, sloErr, fmt.Errorf("updating status: %w", err))
	}
	var result ctrl.Result
	if slo != nil && slo.retry {
		result.RequeueAfter = sloRetryInterval
	}
	if ro != nil && ro.requeueAfter > 0 && (result.RequeueAfter == 0 || ro.requeueAfter < result.RequeueAfter) {
		result.RequeueAfter = ro.requeueAfter
	}
	if warmPool(agent) != nil && agent.Status.WarmPool == nil && (result.RequeueAfter == 0 || sandboxRetryInterval < result.RequeueAfter) {
		result.RequeueAfter = sandboxRetryInterval
	}
	return result, errors.Join(reconcileErr, sloErr, refErr, podErr, waitErr)
}

func (r *AgentReconciler) reconcileResources(ctx context.Context, agent *kapv1beta1.Agent, ro *rollout) error {
	managed := agent.Spec.Workload.Template != nil
	_, ownSA := effectiveServiceAccount(agent)

	sa := desiredServiceAccount(agent)
	if managed && ownSA {
		if err := r.applyOwned(ctx, agent, sa); err != nil {
			return err
		}
	} else if err := deleteIfOwned(ctx, r.Client, agent, sa); err != nil {
		return err
	}

	wantDeployment := managed && agent.Spec.Mode == kapv1beta1.AgentModeService
	wantCronJob := managed && agent.Spec.Mode == kapv1beta1.AgentModeScheduled && agent.Spec.Schedule != nil
	switch {
	case wantDeployment && ro != nil:
		if err := r.applyRevisions(ctx, agent, ro); err != nil {
			return err
		}
	case wantDeployment:
		if err := r.applyOwned(ctx, agent, desiredDeployment(agent)); err != nil {
			return err
		}
	default:
		if err := deleteIfOwned(ctx, r.Client, agent, &appsv1.Deployment{ObjectMeta: objectMetaFor(agent, agent.Name)}); err != nil {
			return err
		}
	}
	if !wantDeployment || ro == nil {
		if err := deleteIfOwned(ctx, r.Client, agent, &appsv1.Deployment{ObjectMeta: objectMetaFor(agent, CandidateDeploymentName(agent))}); err != nil {
			return err
		}
	}
	if wantCronJob {
		if err := r.applyOwned(ctx, agent, desiredCronJob(agent)); err != nil {
			return err
		}
	} else if err := deleteIfOwned(ctx, r.Client, agent, &batchv1.CronJob{ObjectMeta: objectMetaFor(agent, agent.Name)}); err != nil {
		return err
	}

	np := desiredQuarantinePolicy(agent)
	if agent.Spec.Quarantine != nil {
		return r.applyOwned(ctx, agent, np)
	}
	return deleteIfOwned(ctx, r.Client, agent, np)
}

func (r *AgentReconciler) applyOwned(ctx context.Context, agent *kapv1beta1.Agent, obj client.Object) error {
	if err := controllerutil.SetControllerReference(agent, obj, r.Scheme()); err != nil {
		return err
	}
	return apply(ctx, r.Client, obj)
}

// missingReferences returns the ModelProviders, ToolServers, IdentityProvider and
// callable Agents referenced by the agent that do not exist.
func (r *AgentReconciler) missingReferences(ctx context.Context, agent *kapv1beta1.Agent) ([]string, error) {
	var missing []string
	for _, m := range agent.Spec.Models {
		key := types.NamespacedName{Namespace: agent.Namespace, Name: m.Provider}
		if err := r.Get(ctx, key, &kapv1beta1.ModelProvider{}); err != nil {
			if !apierrors.IsNotFound(err) {
				return nil, err
			}
			missing = append(missing, "ModelProvider/"+m.Provider)
		}
	}
	for _, t := range agent.Spec.Tools {
		key := types.NamespacedName{Namespace: agent.Namespace, Name: t.Server}
		if err := r.Get(ctx, key, &kapv1beta1.ToolServer{}); err != nil {
			if !apierrors.IsNotFound(err) {
				return nil, err
			}
			missing = append(missing, "ToolServer/"+t.Server)
		}
	}
	if u := agent.Spec.Users; u != nil {
		key := types.NamespacedName{Namespace: agent.Namespace, Name: u.IdentityProvider}
		if err := r.Get(ctx, key, &kapv1beta1.IdentityProvider{}); err != nil {
			if !apierrors.IsNotFound(err) {
				return nil, err
			}
			missing = append(missing, "IdentityProvider/"+u.IdentityProvider)
		}
	}
	for i := range agent.Spec.Agents {
		a := &agent.Spec.Agents[i]
		key := types.NamespacedName{Namespace: a.NamespaceOr(agent.Namespace), Name: a.Agent}
		callee := &kapv1beta1.Agent{}
		if err := r.Get(ctx, key, callee); err != nil && !apierrors.IsNotFound(err) {
			return nil, err
		}
		// Whether an agent of another namespace exists is not disclosed to
		// callers that it does not admit.
		if !callee.Spec.A2A.Admits(key.Namespace, agent.Namespace, agent.Name) {
			missing = append(missing, "Agent/"+key.String()+" that serves A2A and admits the agent")
		}
	}
	return missing, nil
}

func (r *AgentReconciler) countPods(ctx context.Context, agent *kapv1beta1.Agent) (int32, error) {
	pods := &corev1.PodList{}
	if err := r.List(ctx, pods, client.InNamespace(agent.Namespace), client.MatchingLabels(agentSelectorLabels(agent))); err != nil {
		return 0, err
	}
	var n int32
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.DeletionTimestamp.IsZero() && p.Status.Phase == corev1.PodRunning {
			n++
		}
	}
	return n, nil
}

// waitingForPods describes the pods that the Deployment of a managed service agent
// lacks to be available, and returns an empty string if it is available or the
// agent has none.
func (r *AgentReconciler) waitingForPods(ctx context.Context, agent *kapv1beta1.Agent) (string, error) {
	if agent.Spec.Workload.Template == nil || agent.Spec.Mode != kapv1beta1.AgentModeService {
		return "", nil
	}
	d := &appsv1.Deployment{}
	if err := r.Get(ctx, client.ObjectKeyFromObject(agent), d); err != nil {
		if apierrors.IsNotFound(err) {
			return "the Deployment is not created yet", nil
		}
		return "", err
	}
	want := ptr.Deref(d.Spec.Replicas, 1)
	if want == 0 {
		return "", nil
	}
	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentAvailable && c.Status == corev1.ConditionTrue {
			return "", nil
		}
	}
	return fmt.Sprintf("%d of %d pods of the Deployment are available", d.Status.AvailableReplicas, want), nil
}

func (r *AgentReconciler) computeStatus(agent *kapv1beta1.Agent, reconcileErr error, missing []string, waiting string, pods int32) {
	st := &agent.Status
	gen := agent.Generation
	st.ObservedGeneration = gen
	st.Pods = pods
	st.ServiceAccountName = ""
	st.Workload = nil
	st.Selector = ""
	if agent.Spec.Workload.Template != nil {
		if agent.Spec.Mode == kapv1beta1.AgentModeService {
			st.Selector = labels.SelectorFromSet(agentSelectorLabels(agent)).String()
		}
		st.ServiceAccountName, _ = effectiveServiceAccount(agent)
		switch agent.Spec.Mode {
		case kapv1beta1.AgentModeService:
			st.Workload = &kapv1beta1.WorkloadReference{Kind: "Deployment", Name: agent.Name}
		case kapv1beta1.AgentModeScheduled:
			st.Workload = &kapv1beta1.WorkloadReference{Kind: "CronJob", Name: agent.Name}
		}
	}

	switch {
	case reconcileErr != nil:
		setCondition(&st.Conditions, gen, kapv1beta1.ConditionReady, false, kapv1beta1.ReasonReconcileFailed, reconcileErr.Error())
	case len(missing) > 0:
		setCondition(&st.Conditions, gen, kapv1beta1.ConditionReady, false, kapv1beta1.ReasonInvalidReferences,
			"referenced objects not found: "+strings.Join(missing, ", "))
	case waiting != "":
		setCondition(&st.Conditions, gen, kapv1beta1.ConditionReady, false, kapv1beta1.ReasonWaitingForPods, waiting)
	default:
		setCondition(&st.Conditions, gen, kapv1beta1.ConditionReady, true, kapv1beta1.ReasonReconciled, "")
	}

	if agent.Spec.Suspend {
		setCondition(&st.Conditions, gen, kapv1beta1.ConditionSuspended, true, kapv1beta1.ReasonSuspended, "agent is suspended")
	} else {
		setCondition(&st.Conditions, gen, kapv1beta1.ConditionSuspended, false, kapv1beta1.ReasonActive, "")
	}
	if q := agent.Spec.Quarantine; q != nil {
		setCondition(&st.Conditions, gen, kapv1beta1.ConditionQuarantined, true, kapv1beta1.ReasonQuarantined, q.Reason)
	} else {
		setCondition(&st.Conditions, gen, kapv1beta1.ConditionQuarantined, false, kapv1beta1.ReasonActive, "")
	}
}

func objectMetaFor(agent *kapv1beta1.Agent, name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Namespace: agent.Namespace, Name: name}
}

// SetupWithManager registers the reconciler with the manager.
func (r *AgentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	podToAgent := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []reconcile.Request {
		name := obj.GetLabels()[kapv1beta1.LabelAgent]
		if name == "" {
			return nil
		}
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: obj.GetNamespace(), Name: name}}}
	})
	providerToAgents := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		return requestsForIndex(ctx, r.Client, &kapv1beta1.AgentList{}, indexAgentProviders, obj)
	})
	serverToAgents := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		return requestsForIndex(ctx, r.Client, &kapv1beta1.AgentList{}, indexAgentToolServers, obj)
	})
	identityToAgents := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		return requestsForIndex(ctx, r.Client, &kapv1beta1.AgentList{}, indexAgentIdentityProvider, obj)
	})
	calleeToAgents := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		list := &kapv1beta1.AgentList{}
		if err := r.List(ctx, list, client.MatchingFields{indexAgentCallees: client.ObjectKeyFromObject(obj).String()}); err != nil {
			return nil
		}
		return requestsForList(list)
	})
	createOrDelete := predicate.Funcs{
		CreateFunc:  func(_ event.CreateEvent) bool { return true },
		DeleteFunc:  func(_ event.DeleteEvent) bool { return true },
		UpdateFunc:  func(_ event.UpdateEvent) bool { return false },
		GenericFunc: func(_ event.GenericEvent) bool { return false },
	}

	c, err := ctrl.NewControllerManagedBy(mgr).
		For(&kapv1beta1.Agent{}).
		Owns(&kapv1beta1.AgentRevision{}).
		Owns(&corev1.ServiceAccount{}).
		Owns(&appsv1.Deployment{}).
		Owns(&batchv1.CronJob{}).
		Owns(&networkingv1.NetworkPolicy{}).
		Watches(&corev1.Pod{}, podToAgent, builder.WithPredicates(podPhaseChanged())).
		Watches(&kapv1beta1.ModelProvider{}, providerToAgents, builder.WithPredicates(createOrDelete)).
		Watches(&kapv1beta1.ToolServer{}, serverToAgents, builder.WithPredicates(createOrDelete)).
		Watches(&kapv1beta1.IdentityProvider{}, identityToAgents, builder.WithPredicates(createOrDelete)).
		Watches(&kapv1beta1.Agent{}, calleeToAgents, builder.WithPredicates(a2aChanged())).
		Named("agent").
		Build(r)
	if err != nil {
		return err
	}
	r.Sandboxes.watch(c, &sandboxextv1beta1.SandboxWarmPool{}, &kapv1beta1.Agent{})
	return nil
}

// a2aChanged filters agent events to those that can change which agents may
// call the agent.
func a2aChanged() predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldAgent, ok1 := e.ObjectOld.(*kapv1beta1.Agent)
			newAgent, ok2 := e.ObjectNew.(*kapv1beta1.Agent)
			return !ok1 || !ok2 || !equality.Semantic.DeepEqual(oldAgent.Spec.A2A, newAgent.Spec.A2A)
		},
	}
}

// podPhaseChanged filters pod events to those that can change the number of
// running pods of an agent.
func podPhaseChanged() predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldPod, ok1 := e.ObjectOld.(*corev1.Pod)
			newPod, ok2 := e.ObjectNew.(*corev1.Pod)
			if !ok1 || !ok2 {
				return true
			}
			return oldPod.Status.Phase != newPod.Status.Phase ||
				oldPod.DeletionTimestamp.IsZero() != newPod.DeletionTimestamp.IsZero()
		},
	}
}
