package controller

import (
	"context"
	"fmt"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/revision"
)

// AnnotationTerminate requests termination of a running AgentTask. Its value is
// recorded as the termination reason.
const AnnotationTerminate = "kap.dev/terminate"

// jobNameLabel is set by the Job controller on the pods of a Job.
const jobNameLabel = "batch.kubernetes.io/job-name"

// AgentTaskReconciler runs each AgentTask as a Job created from the pod template
// of its Task-mode Agent and reports the task's progress.
type AgentTaskReconciler struct {
	client.Client
}

// +kubebuilder:rbac:groups=kap.dev,resources=agenttasks,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=kap.dev,resources=agenttasks/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kap.dev,resources=agentrevisions,verbs=get;list;watch
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;update;patch;delete

// Reconcile drives an AgentTask through its lifecycle.
func (r *AgentTaskReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	task := &kapv1alpha1.AgentTask{}
	if err := r.Get(ctx, req.NamespacedName, task); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !task.DeletionTimestamp.IsZero() || task.IsFinished() {
		return ctrl.Result{}, nil
	}
	original := task.DeepCopy()
	err := r.reconcileTask(ctx, task)
	if patchErr := r.Status().Patch(ctx, task, client.MergeFrom(original)); patchErr != nil && !apierrors.IsNotFound(patchErr) {
		return ctrl.Result{}, fmt.Errorf("updating status: %w", patchErr)
	}
	return ctrl.Result{}, err
}

func (r *AgentTaskReconciler) reconcileTask(ctx context.Context, task *kapv1alpha1.AgentTask) error {
	job := &batchv1.Job{}
	jobErr := r.Get(ctx, types.NamespacedName{Namespace: task.Namespace, Name: task.Name}, job)
	if jobErr != nil && !apierrors.IsNotFound(jobErr) {
		return jobErr
	}
	jobExists := jobErr == nil

	if reason, ok := task.Annotations[AnnotationTerminate]; ok {
		if jobExists {
			if err := deleteIfOwned(ctx, r.Client, task, job); err != nil {
				return err
			}
		}
		if reason == "" {
			reason = "terminated by request"
		}
		r.finish(task, kapv1alpha1.AgentTaskTerminated, kapv1alpha1.ReasonRunTerminated, reason)
		return nil
	}

	if !jobExists {
		return r.startJob(ctx, task)
	}
	return r.observeJob(ctx, task, job)
}

func (r *AgentTaskReconciler) startJob(ctx context.Context, task *kapv1alpha1.AgentTask) error {
	agent := &kapv1alpha1.Agent{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: task.Namespace, Name: task.Spec.Agent}, agent); err != nil {
		if apierrors.IsNotFound(err) {
			r.pending(task, kapv1alpha1.ReasonAgentNotFound, fmt.Sprintf("agent %q not found", task.Spec.Agent))
			return nil
		}
		return err
	}
	switch {
	case agent.Spec.Mode != kapv1alpha1.AgentModeTask:
		r.pending(task, kapv1alpha1.ReasonAgentNotTask, fmt.Sprintf("agent %q is not in Task mode", agent.Name))
		return nil
	case agent.Spec.Workload.Template == nil:
		r.pending(task, kapv1alpha1.ReasonInvalidTemplate, fmt.Sprintf("agent %q has no pod template", agent.Name))
		return nil
	case agent.Spec.Suspend:
		r.pending(task, kapv1alpha1.ReasonAgentSuspended, fmt.Sprintf("agent %q is suspended", agent.Name))
		return nil
	}

	if hasRollout(agent) {
		name := taskRevision(agent, task.UID)
		if name == "" {
			r.pending(task, kapv1alpha1.ReasonNoRevision, fmt.Sprintf("agent %q has no stable revision yet", agent.Name))
			return nil
		}
		rev, err := revision.Get(ctx, r.Client, agent, name)
		if err != nil {
			return err
		}
		agent = revision.Apply(agent, rev)
		task.Status.Revision = name
	}

	job := desiredTaskJob(agent, task)
	if err := controllerutil.SetControllerReference(task, job, r.Scheme()); err != nil {
		return err
	}
	if err := apply(ctx, r.Client, job); err != nil {
		return err
	}
	task.Status.JobName = job.Name
	r.pending(task, kapv1alpha1.ReasonJobCreated, "")
	return nil
}

func (r *AgentTaskReconciler) observeJob(ctx context.Context, task *kapv1alpha1.AgentTask, job *batchv1.Job) error {
	task.Status.JobName = job.Name
	if task.Status.RunID == "" {
		runID, err := r.runID(ctx, job)
		if err != nil {
			return err
		}
		task.Status.RunID = runID
	}
	if task.Status.Revision == "" {
		task.Status.Revision = job.Spec.Template.Labels[kapv1alpha1.LabelRevision]
	}
	if task.Status.StartTime == nil && job.Status.StartTime != nil {
		task.Status.StartTime = job.Status.StartTime.DeepCopy()
	}

	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			r.finish(task, kapv1alpha1.AgentTaskSucceeded, kapv1alpha1.ReasonJobSucceeded, "")
			return nil
		case batchv1.JobFailed:
			if c.Reason == batchv1.JobReasonDeadlineExceeded {
				r.finish(task, kapv1alpha1.AgentTaskTerminated, kapv1alpha1.ReasonRunTerminated, "maximum run duration exceeded")
			} else {
				r.finish(task, kapv1alpha1.AgentTaskFailed, kapv1alpha1.ReasonJobFailed, c.Message)
			}
			return nil
		}
	}
	if job.Status.Active > 0 && ptr.Deref(job.Status.Ready, 0) > 0 {
		task.Status.Phase = kapv1alpha1.AgentTaskRunning
		task.Status.Message = ""
		setCondition(&task.Status.Conditions, task.Generation, kapv1alpha1.ConditionReady, true, kapv1alpha1.ReasonJobCreated, "")
		return nil
	}
	r.pending(task, kapv1alpha1.ReasonJobCreated, "")
	return nil
}

// runID returns the UID of the task's pod, which identifies the run. It returns
// an empty string while the pod does not exist.
func (r *AgentTaskReconciler) runID(ctx context.Context, job *batchv1.Job) (string, error) {
	pods := &corev1.PodList{}
	if err := r.List(ctx, pods, client.InNamespace(job.Namespace), client.MatchingLabels{jobNameLabel: job.Name}); err != nil {
		return "", err
	}
	if len(pods.Items) == 0 {
		return "", nil
	}
	return string(pods.Items[0].UID), nil
}

func (r *AgentTaskReconciler) pending(task *kapv1alpha1.AgentTask, reason, message string) {
	task.Status.Phase = kapv1alpha1.AgentTaskPending
	task.Status.Message = message
	setCondition(&task.Status.Conditions, task.Generation, kapv1alpha1.ConditionReady, false, reason, message)
}

func (r *AgentTaskReconciler) finish(task *kapv1alpha1.AgentTask, phase kapv1alpha1.AgentTaskPhase, reason, message string) {
	task.Status.Phase = phase
	task.Status.Message = message
	now := metav1.Now()
	task.Status.CompletionTime = &now
	setCondition(&task.Status.Conditions, task.Generation, kapv1alpha1.ConditionReady, false, reason, message)
}

// SetupWithManager registers the reconciler with the manager.
func (r *AgentTaskReconciler) SetupWithManager(mgr ctrl.Manager) error {
	agentToTasks := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		return requestsForIndex(ctx, r.Client, &kapv1alpha1.AgentTaskList{}, indexTaskAgent, obj)
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&kapv1alpha1.AgentTask{}).
		Owns(&batchv1.Job{}).
		Watches(&kapv1alpha1.Agent{}, agentToTasks).
		Named("agenttask").
		Complete(r)
}
