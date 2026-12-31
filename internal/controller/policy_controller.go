package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/match"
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

// AgentBudgetReconciler reports the agents selected by AgentBudgets. The
// platform server reports the current period, usage and exhaustion.
type AgentBudgetReconciler struct {
	client.Client
}

// +kubebuilder:rbac:groups=kap.dev,resources=agentbudgets,verbs=get;list;watch
// +kubebuilder:rbac:groups=kap.dev,resources=modelproviders,verbs=get;list;watch
// +kubebuilder:rbac:groups=kap.dev,resources=agentbudgets/status,verbs=get;update;patch

// Reconcile updates the budget status.
func (r *AgentBudgetReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	b := &kapv1alpha1.AgentBudget{}
	if err := r.Get(ctx, req.NamespacedName, b); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	original := b.DeepCopy()
	b.Status.ObservedGeneration = b.Generation
	matched, err := countSelectedAgents(ctx, r.Client, b.Namespace, &b.Spec.AgentSelector)
	if err != nil {
		return ctrl.Result{}, err
	}
	b.Status.MatchedAgents = matched
	problem, err := r.checkFallback(ctx, b)
	switch {
	case err != nil:
		return ctrl.Result{}, err
	case problem != "":
		setCondition(&b.Status.Conditions, b.Generation, kapv1alpha1.ConditionReady, false, kapv1alpha1.ReasonReplacementUnavailable, problem)
	default:
		setCondition(&b.Status.Conditions, b.Generation, kapv1alpha1.ConditionReady, true, kapv1alpha1.ReasonReconciled, "")
	}
	if err := r.Status().Patch(ctx, b, client.MergeFrom(original)); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	return ctrl.Result{}, nil
}

// checkFallback describes why a replacement model of the budget cannot be used, before
// usage makes the budget replace models. It returns an empty string if all can.
func (r *AgentBudgetReconciler) checkFallback(ctx context.Context, b *kapv1alpha1.AgentBudget) (string, error) {
	if b.Spec.ModelFallback == nil {
		return "", nil
	}
	selector, err := metav1.LabelSelectorAsSelector(&b.Spec.AgentSelector)
	if err != nil {
		return "", fmt.Errorf("invalid agent selector: %w", err)
	}
	agents := &kapv1alpha1.AgentList{}
	if err := r.List(ctx, agents, client.InNamespace(b.Namespace), client.MatchingLabelsSelector{Selector: selector}); err != nil {
		return "", err
	}
	for i := range b.Spec.ModelFallback.Models {
		m := &b.Spec.ModelFallback.Models[i]
		provider := &kapv1alpha1.ModelProvider{}
		if err := r.Get(ctx, client.ObjectKey{Namespace: b.Namespace, Name: m.Provider}, provider); err != nil {
			if apierrors.IsNotFound(err) {
				return fmt.Sprintf("model provider %q not found", m.Provider), nil
			}
			return "", err
		}
		if b.Spec.Limit.Cost != nil && !slices.ContainsFunc(provider.Spec.Models, func(d kapv1alpha1.ModelDefinition) bool {
			return d.Name == m.With && d.Pricing != nil
		}) {
			return fmt.Sprintf("the replacement %q has no pricing in model provider %q, so its calls do not count towards the limit", m.With, m.Provider), nil
		}
		var denied []string
		for j := range agents.Items {
			if a := &agents.Items[j]; a.DeletionTimestamp.IsZero() && lacksReplacement(a, m) {
				denied = append(denied, a.Name)
			}
		}
		if n := len(denied); n > 0 {
			slices.Sort(denied)
			if n > 5 {
				denied = append(denied[:5], fmt.Sprintf("and %d more", n-5))
			}
			return fmt.Sprintf("the replacement %q of model provider %q is not granted to: %s", m.With, m.Provider, strings.Join(denied, ", ")), nil
		}
	}
	return "", nil
}

// lacksReplacement reports whether the agent may call a model that would be replaced,
// but not its replacement.
func lacksReplacement(a *kapv1alpha1.Agent, m *kapv1alpha1.ModelReplacement) bool {
	replaces := false
	for _, access := range a.Spec.Models {
		if access.Provider != m.Provider {
			continue
		}
		if len(access.Allow) == 0 || match.AnyGlob(access.Allow, m.With) {
			return false
		}
		replaces = replaces || len(m.Replace) == 0 || slices.ContainsFunc(access.Allow, func(pattern string) bool {
			// Whether two patterns have a name in common is not decided here.
			return strings.ContainsAny(pattern, "*?") || match.AnyGlob(m.Replace, pattern)
		})
	}
	return replaces
}

// SetupWithManager registers the reconciler with the manager.
func (r *AgentBudgetReconciler) SetupWithManager(mgr ctrl.Manager) error {
	budgetsOf := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		return requestsForNamespace(ctx, r.Client, &kapv1alpha1.AgentBudgetList{}, obj)
	})
	// The grants of agents and the pricing of providers determine whether the
	// replacement models of a budget can be used.
	changed := builder.WithPredicates(predicate.Or(predicate.GenerationChangedPredicate{}, predicate.LabelChangedPredicate{}))
	return ctrl.NewControllerManagedBy(mgr).
		For(&kapv1alpha1.AgentBudget{}).
		Watches(&kapv1alpha1.Agent{}, budgetsOf, changed).
		Watches(&kapv1alpha1.ModelProvider{}, budgetsOf, changed).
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
