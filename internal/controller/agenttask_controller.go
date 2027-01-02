package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	sandboxv1beta1 "sigs.k8s.io/agent-sandbox/api/v1beta1"
	sandboxextv1beta1 "sigs.k8s.io/agent-sandbox/extensions/api/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/revision"
)

// AnnotationTerminate requests termination of a running AgentTask. Its value is
// recorded as the termination reason.
const AnnotationTerminate = "kap.dev/terminate"

// jobNameLabel is set by the Job controller on the pods of a Job.
const jobNameLabel = "batch.kubernetes.io/job-name"

// podRetryInterval is how soon a task whose pod is not cached yet is reconciled
// again.
const podRetryInterval = time.Second

// conflictRetryInterval is how soon a task that changed while it was reconciled is
// reconciled again.
const conflictRetryInterval = 100 * time.Millisecond

// AgentTaskReconciler runs each AgentTask in a sandbox of the warm pool of its
// Task-mode Agent or, if the agent has none, as a Job created from the agent's pod
// template, and reports the task's progress.
type AgentTaskReconciler struct {
	client.Client
	// APIReader reads the agents of tasks without a cache until the tasks have
	// started.
	APIReader client.Reader
	// Sandboxes tells whether warm pools are available.
	Sandboxes *Sandboxes
	// Now returns the current time; time.Now if nil.
	Now func() time.Time
}

// +kubebuilder:rbac:groups=kap.dev,resources=agenttasks,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=kap.dev,resources=agenttasks/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kap.dev,resources=agenttasks/finalizers,verbs=update
// +kubebuilder:rbac:groups=kap.dev,resources=agentrevisions,verbs=get;list;watch
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;update;patch;delete

// Reconcile drives an AgentTask through its lifecycle.
func (r *AgentTaskReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	task := &kapv1beta1.AgentTask{}
	if err := r.Get(ctx, req.NamespacedName, task); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !task.DeletionTimestamp.IsZero() || task.IsFinished() {
		return ctrl.Result{}, nil
	}
	original := task.DeepCopy()
	requeueAfter, err := r.reconcileTask(ctx, task)
	// The lock keeps an outdated copy of the task from replacing its final status.
	patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
	switch patchErr := r.Status().Patch(ctx, task, patch); {
	case apierrors.IsConflict(patchErr) && err == nil:
		return ctrl.Result{RequeueAfter: conflictRetryInterval}, nil
	case client.IgnoreNotFound(patchErr) != nil && err == nil:
		return ctrl.Result{}, fmt.Errorf("updating status: %w", patchErr)
	}
	return ctrl.Result{RequeueAfter: requeueAfter}, err
}

// reconcileTask returns when to reconcile the task again, or zero if a change of
// its objects does so.
func (r *AgentTaskReconciler) reconcileTask(ctx context.Context, task *kapv1beta1.AgentTask) (time.Duration, error) {
	key := client.ObjectKeyFromObject(task)
	job, claim := &batchv1.Job{}, &sandboxextv1beta1.SandboxClaim{}
	jobErr := r.Get(ctx, key, job)
	if client.IgnoreNotFound(jobErr) != nil {
		return 0, jobErr
	}
	claimExists := false
	if r.Sandboxes.Installed() {
		err := r.Get(ctx, key, claim)
		if client.IgnoreNotFound(err) != nil {
			return 0, err
		}
		claimExists = err == nil && metav1.IsControlledBy(claim, task)
	}

	if reason, ok := task.Annotations[AnnotationTerminate]; ok {
		if jobErr == nil {
			if err := deleteIfOwned(ctx, r.Client, task, job); err != nil {
				return 0, err
			}
		}
		if claimExists {
			if err := deleteIfOwned(ctx, r.Client, task, claim); err != nil {
				return 0, err
			}
		}
		if reason == "" {
			reason = "terminated by request"
		}
		r.finish(task, kapv1beta1.AgentTaskTerminated, kapv1beta1.ReasonRunTerminated, reason)
		return 0, nil
	}

	switch {
	case claimExists:
		return r.observeClaim(ctx, task, claim)
	case jobErr == nil:
		return 0, r.observeJob(ctx, task, job)
	case task.Status.RunID != "" && task.Status.SandboxClaimName != "":
		// The task has started, so it is not started a second time.
		r.finish(task, kapv1beta1.AgentTaskFailed, kapv1beta1.ReasonSandboxFailed, "the sandbox of the task was deleted")
		return 0, nil
	}
	return r.start(ctx, task)
}

func (r *AgentTaskReconciler) start(ctx context.Context, task *kapv1beta1.AgentTask) (time.Duration, error) {
	// The cache may hold an older version of the agent than the one that the task was
	// created for, whose settings and warm pool the task must not run with.
	agent := &kapv1beta1.Agent{}
	if err := r.APIReader.Get(ctx, types.NamespacedName{Namespace: task.Namespace, Name: task.Spec.Agent}, agent); err != nil {
		if apierrors.IsNotFound(err) {
			r.pending(task, kapv1beta1.ReasonAgentNotFound, fmt.Sprintf("agent %q not found", task.Spec.Agent))
			return 0, nil
		}
		return 0, err
	}
	switch {
	case agent.Spec.Mode != kapv1beta1.AgentModeTask:
		r.pending(task, kapv1beta1.ReasonAgentNotTask, fmt.Sprintf("agent %q is not in Task mode", agent.Name))
		return 0, nil
	case agent.Spec.Workload.Template == nil:
		r.pending(task, kapv1beta1.ReasonInvalidTemplate, fmt.Sprintf("agent %q has no pod template", agent.Name))
		return 0, nil
	case agent.Spec.Suspend:
		r.pending(task, kapv1beta1.ReasonAgentSuspended, fmt.Sprintf("agent %q is suspended", agent.Name))
		return 0, nil
	}

	declared := agent
	if hasRollout(agent) {
		name := taskRevision(agent, task.UID)
		if name == "" {
			r.pending(task, kapv1beta1.ReasonNoRevision, fmt.Sprintf("agent %q has no stable revision yet", agent.Name))
			return 0, nil
		}
		rev, err := revision.Get(ctx, r.Client, agent, name)
		if err != nil {
			return 0, err
		}
		agent = revision.Apply(agent, rev)
		task.Status.Revision = name
	}

	pool, ready := r.poolFor(declared, task.Status.Revision)
	if !ready {
		r.pending(task, kapv1beta1.ReasonWaitingForSandboxes, fmt.Sprintf("the warm pool of agent %q is being updated", agent.Name))
		return 0, nil
	}
	if pool != "" {
		claim := desiredSandboxClaim(agent, task, pool, r.now())
		if err := controllerutil.SetControllerReference(task, claim, r.Scheme()); err != nil {
			return 0, err
		}
		if err := r.Create(ctx, claim, client.FieldOwner(FieldOwner)); err != nil {
			if apierrors.IsAlreadyExists(err) {
				// The claim is not cached yet, or belongs to something else.
				r.pending(task, kapv1beta1.ReasonSandboxClaimed, fmt.Sprintf("a SandboxClaim named %q exists", claim.Name))
				return sandboxRetryInterval, nil
			}
			return 0, fmt.Errorf("creating the sandbox claim: %w", err)
		}
		task.Status.SandboxClaimName, task.Status.JobName = claim.Name, ""
		r.pending(task, kapv1beta1.ReasonSandboxClaimed, "")
		return 0, nil
	}

	job := desiredTaskJob(agent, task)
	if err := controllerutil.SetControllerReference(task, job, r.Scheme()); err != nil {
		return 0, err
	}
	if err := apply(ctx, r.Client, job); err != nil {
		return 0, err
	}
	task.Status.JobName, task.Status.SandboxClaimName = job.Name, ""
	r.pending(task, kapv1beta1.ReasonJobCreated, "")
	return 0, nil
}

// poolFor returns the warm pool whose sandboxes execute the tasks of a revision of
// the agent, or an empty string if they start pods of their own. It reports false
// while the pool does not match the agent's current settings.
func (r *AgentTaskReconciler) poolFor(agent *kapv1beta1.Agent, taskRevision string) (string, bool) {
	if warmPool(agent) == nil || !r.Sandboxes.Installed() || taskRevision != agent.Status.StableRevision && hasRollout(agent) {
		return "", true
	}
	pool := agent.Status.WarmPool
	if pool == nil || agent.Status.ObservedGeneration != agent.Generation || pool.Revision != taskRevision {
		return "", false
	}
	return pool.Name, true
}

// observeClaim reports the progress of a task that a sandbox executes.
func (r *AgentTaskReconciler) observeClaim(ctx context.Context, task *kapv1beta1.AgentTask, claim *sandboxextv1beta1.SandboxClaim) (time.Duration, error) {
	task.Status.SandboxClaimName = claim.Name
	finished := meta.FindStatusCondition(claim.Status.Conditions, string(sandboxv1beta1.SandboxConditionFinished))
	ended := finished != nil && finished.Status == metav1.ConditionTrue
	ready := meta.FindStatusCondition(claim.Status.Conditions, string(sandboxv1beta1.SandboxConditionReady))
	if !ended && ready != nil && ready.Reason == sandboxextv1beta1.ClaimExpiredReason {
		message := "maximum run duration exceeded"
		if task.Status.RunID == "" {
			message = "no sandbox became available within the maximum run duration"
		}
		r.finish(task, kapv1beta1.AgentTaskTerminated, kapv1beta1.ReasonRunTerminated, message)
		return 0, nil
	}

	sandbox := claim.Status.SandboxStatus.Name
	if sandbox == "" {
		return 0, r.awaitSandbox(ctx, task, claim)
	}
	pod := &corev1.Pod{}
	err := r.Get(ctx, types.NamespacedName{Namespace: task.Namespace, Name: sandbox}, pod)
	if client.IgnoreNotFound(err) != nil {
		return 0, err
	}
	// The pod has the name of its sandbox. A pod of another agent, or one that
	// something else created, does not receive the task.
	found := err == nil && pod.Labels[kapv1beta1.LabelAgent] == task.Spec.Agent && isSandboxPod(pod, sandbox)
	switch {
	case task.Status.RunID == "" && !found:
		r.pending(task, kapv1beta1.ReasonSandboxClaimed, "waiting for the pod of the sandbox")
		return podRetryInterval, nil
	case task.Status.RunID == "":
		task.Status.RunID, task.Status.PodName = string(pod.UID), pod.Name
		if task.Status.Revision == "" {
			task.Status.Revision = pod.Labels[kapv1beta1.LabelRevision]
		}
	case !ended && (!found || string(pod.UID) != task.Status.RunID):
		// A sandbox replaces its pod if it is deleted. That would be a second run
		// of the task.
		if err := deleteIfOwned(ctx, r.Client, task, claim); err != nil {
			return 0, err
		}
		r.finish(task, kapv1beta1.AgentTaskFailed, kapv1beta1.ReasonSandboxFailed, "the pod of the task was deleted")
		return 0, nil
	}

	if task.Status.StartTime == nil && (ended || ready != nil && ready.Status == metav1.ConditionTrue) {
		// A sandbox that waited for a task was ready before the task existed.
		start := claim.CreationTimestamp
		if !ended && start.Before(&ready.LastTransitionTime) {
			start = ready.LastTransitionTime
		}
		task.Status.StartTime = &start
	}
	switch {
	case ended && finished.Reason == sandboxv1beta1.SandboxReasonPodSucceeded:
		r.finish(task, kapv1beta1.AgentTaskSucceeded, kapv1beta1.ReasonSandboxSucceeded, "")
	case ended:
		message := finished.Message
		if found {
			message = failureMessage(pod, message)
		}
		r.finish(task, kapv1beta1.AgentTaskFailed, kapv1beta1.ReasonSandboxFailed, message)
	case task.Status.StartTime != nil:
		task.Status.Phase = kapv1beta1.AgentTaskRunning
		task.Status.Message = ""
		setCondition(&task.Status.Conditions, task.Generation, kapv1beta1.ConditionReady, true, kapv1beta1.ReasonSandboxClaimed, "")
	default:
		r.pending(task, kapv1beta1.ReasonSandboxClaimed, "")
	}
	return 0, nil
}

// awaitSandbox handles a claim that has no sandbox yet. If the agent's warm pool
// was replaced in the meantime, the claim is deleted, and the task starts again
// when it is gone.
func (r *AgentTaskReconciler) awaitSandbox(ctx context.Context, task *kapv1beta1.AgentTask, claim *sandboxextv1beta1.SandboxClaim) error {
	agent := &kapv1beta1.Agent{}
	err := r.APIReader.Get(ctx, types.NamespacedName{Namespace: task.Namespace, Name: task.Spec.Agent}, agent)
	if client.IgnoreNotFound(err) != nil {
		return err
	}
	if pool := agent.Status.WarmPool; pool == nil || pool.Name != claim.Spec.WarmPoolRef.Name {
		if err := deleteIfOwned(ctx, r.Client, task, claim); err != nil {
			return err
		}
		task.Status.SandboxClaimName, task.Status.Revision = "", ""
	}
	r.pending(task, kapv1beta1.ReasonSandboxClaimed, "waiting for a sandbox")
	return nil
}

func isSandboxPod(pod *corev1.Pod, sandbox string) bool {
	owner := metav1.GetControllerOf(pod)
	return owner != nil && owner.Kind == "Sandbox" && owner.Name == sandbox &&
		strings.HasPrefix(owner.APIVersion, sandboxv1beta1.GroupVersion.Group+"/")
}

// failureMessage describes why a pod failed, or returns the fallback if its status
// does not tell.
func failureMessage(pod *corev1.Pod, fallback string) string {
	if pod.Status.Message != "" {
		return pod.Status.Message
	}
	for i := range pod.Status.ContainerStatuses {
		c := &pod.Status.ContainerStatuses[i]
		if t := c.State.Terminated; t != nil && t.ExitCode != 0 {
			return fmt.Sprintf("container %s exited with code %d (%s)", c.Name, t.ExitCode, t.Reason)
		}
	}
	return fallback
}

func (r *AgentTaskReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *AgentTaskReconciler) observeJob(ctx context.Context, task *kapv1beta1.AgentTask, job *batchv1.Job) error {
	task.Status.JobName = job.Name
	if task.Status.RunID == "" {
		if err := r.recordPod(ctx, task, job); err != nil {
			return err
		}
	}
	if task.Status.Revision == "" {
		task.Status.Revision = job.Spec.Template.Labels[kapv1beta1.LabelRevision]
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
			r.finish(task, kapv1beta1.AgentTaskSucceeded, kapv1beta1.ReasonJobSucceeded, "")
			return nil
		case batchv1.JobFailed:
			if c.Reason == batchv1.JobReasonDeadlineExceeded {
				r.finish(task, kapv1beta1.AgentTaskTerminated, kapv1beta1.ReasonRunTerminated, "maximum run duration exceeded")
			} else {
				r.finish(task, kapv1beta1.AgentTaskFailed, kapv1beta1.ReasonJobFailed, c.Message)
			}
			return nil
		}
	}
	if job.Status.Active > 0 && ptr.Deref(job.Status.Ready, 0) > 0 {
		task.Status.Phase = kapv1beta1.AgentTaskRunning
		task.Status.Message = ""
		setCondition(&task.Status.Conditions, task.Generation, kapv1beta1.ConditionReady, true, kapv1beta1.ReasonJobCreated, "")
		return nil
	}
	r.pending(task, kapv1beta1.ReasonJobCreated, "")
	return nil
}

// recordPod records the pod of the task's Job, whose UID identifies the run, once
// it exists.
func (r *AgentTaskReconciler) recordPod(ctx context.Context, task *kapv1beta1.AgentTask, job *batchv1.Job) error {
	pods := &corev1.PodList{}
	if err := r.List(ctx, pods, client.InNamespace(job.Namespace), client.MatchingLabels{jobNameLabel: job.Name}); err != nil {
		return err
	}
	if len(pods.Items) > 0 {
		task.Status.RunID, task.Status.PodName = string(pods.Items[0].UID), pods.Items[0].Name
	}
	return nil
}

func (r *AgentTaskReconciler) pending(task *kapv1beta1.AgentTask, reason, message string) {
	task.Status.Phase = kapv1beta1.AgentTaskPending
	task.Status.Message = message
	setCondition(&task.Status.Conditions, task.Generation, kapv1beta1.ConditionReady, false, reason, message)
}

func (r *AgentTaskReconciler) finish(task *kapv1beta1.AgentTask, phase kapv1beta1.AgentTaskPhase, reason, message string) {
	task.Status.Phase = phase
	task.Status.Message = message
	now := metav1.Now()
	task.Status.CompletionTime = &now
	setCondition(&task.Status.Conditions, task.Generation, kapv1beta1.ConditionReady, false, reason, message)
}

// SetupWithManager registers the reconciler with the manager.
func (r *AgentTaskReconciler) SetupWithManager(mgr ctrl.Manager) error {
	agentToTasks := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		return requestsForIndex(ctx, r.Client, &kapv1beta1.AgentTaskList{}, indexTaskAgent, obj)
	})
	c, err := ctrl.NewControllerManagedBy(mgr).
		For(&kapv1beta1.AgentTask{}).
		Owns(&batchv1.Job{}).
		Watches(&kapv1beta1.Agent{}, agentToTasks).
		Named("agenttask").
		Build(r)
	if err != nil {
		return err
	}
	r.Sandboxes.watch(c, &sandboxextv1beta1.SandboxClaim{}, &kapv1beta1.AgentTask{})
	return nil
}
