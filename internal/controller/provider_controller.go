package controller

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// credentialsRecheckInterval is how often referenced Secrets are checked again.
// Secrets are read directly from the API server instead of being cached and
// watched, so that the controller never holds Secret data in memory.
const credentialsRecheckInterval = 5 * time.Minute

// +kubebuilder:rbac:groups="",resources=secrets,verbs=get

// checkCredentials reports whether the referenced Secret key exists. A nil
// reference is valid: the endpoint does not require credentials.
func checkCredentials(ctx context.Context, reader client.Reader, namespace string, ref *kapv1alpha1.SecretKeyReference) (bool, string, error) {
	if ref == nil {
		return true, "no credentials configured", nil
	}
	secret := &corev1.Secret{}
	if err := reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: ref.Name}, secret); err != nil {
		if apierrors.IsNotFound(err) {
			return false, fmt.Sprintf("secret %q not found", ref.Name), nil
		}
		return false, "", err
	}
	if _, ok := secret.Data[ref.Key]; !ok {
		return false, fmt.Sprintf("secret %q has no key %q", ref.Name, ref.Key), nil
	}
	return true, "credentials found", nil
}

// ModelProviderReconciler reports whether ModelProviders are usable.
type ModelProviderReconciler struct {
	client.Client
	// APIReader reads Secrets without caching them.
	APIReader client.Reader
}

// +kubebuilder:rbac:groups=kap.dev,resources=modelproviders,verbs=get;list;watch
// +kubebuilder:rbac:groups=kap.dev,resources=modelproviders/status,verbs=get;update;patch

// Reconcile updates the Ready condition of a ModelProvider.
func (r *ModelProviderReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	p := &kapv1alpha1.ModelProvider{}
	if err := r.Get(ctx, req.NamespacedName, p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	original := p.DeepCopy()
	ok, msg, err := checkCredentials(ctx, r.APIReader, p.Namespace, p.Spec.CredentialsRef)
	if err != nil {
		return ctrl.Result{}, err
	}
	reason := kapv1alpha1.ReasonCredentialsFound
	if !ok {
		reason = kapv1alpha1.ReasonCredentialsMissing
	}
	p.Status.ObservedGeneration = p.Generation
	setCondition(&p.Status.Conditions, p.Generation, kapv1alpha1.ConditionReady, ok, reason, msg)
	if err := r.Status().Patch(ctx, p, client.MergeFrom(original)); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	return ctrl.Result{RequeueAfter: credentialsRecheckInterval}, nil
}

// SetupWithManager registers the reconciler with the manager.
func (r *ModelProviderReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kapv1alpha1.ModelProvider{}).
		Named("modelprovider").
		Complete(r)
}

// ToolServerReconciler reports whether ToolServers are usable.
type ToolServerReconciler struct {
	client.Client
	// APIReader reads Secrets without caching them.
	APIReader client.Reader
}

// +kubebuilder:rbac:groups=kap.dev,resources=toolservers,verbs=get;list;watch
// +kubebuilder:rbac:groups=kap.dev,resources=toolservers/status,verbs=get;update;patch

// Reconcile updates the Ready condition of a ToolServer.
func (r *ToolServerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	s := &kapv1alpha1.ToolServer{}
	if err := r.Get(ctx, req.NamespacedName, s); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	original := s.DeepCopy()
	ok, msg, err := checkCredentials(ctx, r.APIReader, s.Namespace, s.Spec.CredentialsRef)
	if err != nil {
		return ctrl.Result{}, err
	}
	reason := kapv1alpha1.ReasonCredentialsFound
	if !ok {
		reason = kapv1alpha1.ReasonCredentialsMissing
	}
	s.Status.ObservedGeneration = s.Generation
	setCondition(&s.Status.Conditions, s.Generation, kapv1alpha1.ConditionReady, ok, reason, msg)
	if err := r.Status().Patch(ctx, s, client.MergeFrom(original)); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	return ctrl.Result{RequeueAfter: credentialsRecheckInterval}, nil
}

// SetupWithManager registers the reconciler with the manager.
func (r *ToolServerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kapv1alpha1.ToolServer{}).
		Named("toolserver").
		Complete(r)
}

// IdentityProviderReconciler reports whether IdentityProviders are usable.
type IdentityProviderReconciler struct {
	client.Client
	// APIReader reads Secrets without caching them.
	APIReader client.Reader
}

// +kubebuilder:rbac:groups=kap.dev,resources=identityproviders,verbs=get;list;watch
// +kubebuilder:rbac:groups=kap.dev,resources=identityproviders/status,verbs=get;update;patch

// Reconcile updates the Ready condition of an IdentityProvider.
func (r *IdentityProviderReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	p := &kapv1alpha1.IdentityProvider{}
	if err := r.Get(ctx, req.NamespacedName, p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	original := p.DeepCopy()
	ok, msg, err := checkCredentials(ctx, r.APIReader, p.Namespace, p.Spec.ClientSecretRef())
	if err != nil {
		return ctrl.Result{}, err
	}
	reason := kapv1alpha1.ReasonCredentialsFound
	if !ok {
		reason = kapv1alpha1.ReasonCredentialsMissing
	}
	p.Status.ObservedGeneration = p.Generation
	setCondition(&p.Status.Conditions, p.Generation, kapv1alpha1.ConditionReady, ok, reason, msg)
	if err := r.Status().Patch(ctx, p, client.MergeFrom(original)); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	return ctrl.Result{RequeueAfter: credentialsRecheckInterval}, nil
}

// SetupWithManager registers the reconciler with the manager.
func (r *IdentityProviderReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kapv1alpha1.IdentityProvider{}).
		Named("identityprovider").
		Complete(r)
}
