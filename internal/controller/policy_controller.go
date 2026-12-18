package controller

import (
	"context"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// AgentPolicyReconciler validates AgentPolicies and reports the agents they select.
type AgentPolicyReconciler struct {
	client.Client
	Compiler *policy.Compiler
}

// +kubebuilder:rbac:groups=kap.dev,resources=agentpolicies,verbs=get;list;watch
// +kubebuilder:rbac:groups=kap.dev,resources=agentpolicies/status,verbs=get;update;patch

// Reconcile compiles the policy rules and updates the policy status.
func (r *AgentPolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	p := &kapv1alpha1.AgentPolicy{}
	if err := r.Get(ctx, req.NamespacedName, p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	original := p.DeepCopy()
	p.Status.ObservedGeneration = p.Generation

	if _, err := r.Compiler.Compile(p); err != nil {
		setCondition(&p.Status.Conditions, p.Generation, kapv1alpha1.ConditionReady, false, kapv1alpha1.ReasonPolicyInvalid, err.Error())
	} else {
		setCondition(&p.Status.Conditions, p.Generation, kapv1alpha1.ConditionReady, true, kapv1alpha1.ReasonPolicyAccepted, "")
	}
	matched, err := countSelectedAgents(ctx, r.Client, p.Namespace, &p.Spec.AgentSelector)
	if err != nil {
		return ctrl.Result{}, err
	}
	p.Status.MatchedAgents = matched
	if err := r.Status().Patch(ctx, p, client.MergeFrom(original)); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	return ctrl.Result{}, nil
}

// SetupWithManager registers the reconciler with the manager.
func (r *AgentPolicyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	agentToPolicies := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		return requestsForNamespace(ctx, r.Client, &kapv1alpha1.AgentPolicyList{}, obj)
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&kapv1alpha1.AgentPolicy{}).
		Watches(&kapv1alpha1.Agent{}, agentToPolicies, labelsOrLifecycleChanged()).
		Named("agentpolicy").
		Complete(r)
}

// AgentBudgetReconciler reports the agents selected by AgentBudgets and the
// current budget period. Usage is accumulated by the platform server.
type AgentBudgetReconciler struct {
	client.Client
	// Now returns the current time. Defaults to time.Now.
	Now func() time.Time
}

// +kubebuilder:rbac:groups=kap.dev,resources=agentbudgets,verbs=get;list;watch
// +kubebuilder:rbac:groups=kap.dev,resources=agentbudgets/status,verbs=get;update;patch

// Reconcile updates the budget status.
func (r *AgentBudgetReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	b := &kapv1alpha1.AgentBudget{}
	if err := r.Get(ctx, req.NamespacedName, b); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	original := b.DeepCopy()
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	start, next := PeriodBounds(b.Spec.Period, now())
	if b.Status.PeriodStart == nil || !b.Status.PeriodStart.Time.Equal(start) {
		b.Status.PeriodStart = &metav1.Time{Time: start}
		b.Status.Usage = kapv1alpha1.BudgetUsage{}
	}
	b.Status.ObservedGeneration = b.Generation
	matched, err := countSelectedAgents(ctx, r.Client, b.Namespace, &b.Spec.AgentSelector)
	if err != nil {
		return ctrl.Result{}, err
	}
	b.Status.MatchedAgents = matched
	setCondition(&b.Status.Conditions, b.Generation, kapv1alpha1.ConditionReady, true, kapv1alpha1.ReasonReconciled, "")
	if err := r.Status().Patch(ctx, b, client.MergeFrom(original)); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	return ctrl.Result{RequeueAfter: time.Until(next)}, nil
}

// SetupWithManager registers the reconciler with the manager.
func (r *AgentBudgetReconciler) SetupWithManager(mgr ctrl.Manager) error {
	agentToBudgets := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		return requestsForNamespace(ctx, r.Client, &kapv1alpha1.AgentBudgetList{}, obj)
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&kapv1alpha1.AgentBudget{}).
		Watches(&kapv1alpha1.Agent{}, agentToBudgets, labelsOrLifecycleChanged()).
		Named("agentbudget").
		Complete(r)
}

// PeriodBounds returns the start of the budget period containing t and the
// start of the next period. Periods are aligned to UTC; weeks start on Monday.
func PeriodBounds(period kapv1alpha1.BudgetPeriod, t time.Time) (start, next time.Time) {
	t = t.UTC()
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	switch period {
	case kapv1alpha1.BudgetPeriodWeekly:
		offset := (int(day.Weekday()) + 6) % 7 // days since Monday
		start = day.AddDate(0, 0, -offset)
		return start, start.AddDate(0, 0, 7)
	case kapv1alpha1.BudgetPeriodMonthly:
		start = time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
		return start, start.AddDate(0, 1, 0)
	default:
		return day, day.AddDate(0, 0, 1)
	}
}

func countSelectedAgents(ctx context.Context, c client.Client, namespace string, sel *metav1.LabelSelector) (int32, error) {
	selector, err := metav1.LabelSelectorAsSelector(sel)
	if err != nil {
		return 0, fmt.Errorf("invalid agent selector: %w", err)
	}
	agents := &kapv1alpha1.AgentList{}
	if err := c.List(ctx, agents, client.InNamespace(namespace)); err != nil {
		return 0, err
	}
	var n int32
	for i := range agents.Items {
		if selector.Matches(labels.Set(agents.Items[i].Labels)) {
			n++
		}
	}
	return n, nil
}
