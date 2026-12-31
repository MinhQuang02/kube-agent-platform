package controller

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/revision"
)

const defaultHistoryLimit = 10

// Reasons of the events of a rollout.
const (
	eventRolloutStarted    = "RolloutStarted"
	eventRolloutStep       = "RolloutStep"
	eventAwaitingPromotion = "AwaitingPromotion"
	eventRevisionPromoted  = "RevisionPromoted"
	eventRevisionRejected  = "RevisionRejected"
)

// rollout holds the revisions that an agent runs at present.
type rollout struct {
	stable *kapv1alpha1.AgentRevision
	// candidate is nil unless a rollout is in progress.
	candidate *kapv1alpha1.AgentRevision
	// revisions are all revisions of the agent, the oldest first.
	revisions []kapv1alpha1.AgentRevision
	// requeueAfter is when the rollout may continue without another event.
	requeueAfter time.Duration
	// events are reported once the state of the rollout is recorded.
	events []rolloutEvent
}

type rolloutEvent struct {
	kind, reason, note string
}

func (ro *rollout) event(kind, reason, note string, args ...any) {
	ro.events = append(ro.events, rolloutEvent{kind, reason, fmt.Sprintf(note, args...)})
}

func hasRollout(agent *kapv1alpha1.Agent) bool {
	return agent.Spec.Rollout != nil && agent.Spec.Workload.Template != nil &&
		(agent.Spec.Mode == kapv1alpha1.AgentModeService || agent.Spec.Mode == kapv1alpha1.AgentModeTask)
}

// CandidateDeploymentName returns the name of the Deployment that runs the
// candidate revision of a Service agent.
func CandidateDeploymentName(agent *kapv1alpha1.Agent) string {
	return boundedName("kap-candidate-", agent.Name)
}

// reconcileRollout creates a revision for the agent's spec if it is new, decides
// how far its rollout has come and updates the agent's status accordingly. It
// returns nil for agents without a rollout.
func (r *AgentReconciler) reconcileRollout(ctx context.Context, agent *kapv1alpha1.Agent) (*rollout, error) {
	revisions, err := revisionsOf(ctx, r.Client, agent)
	if err != nil {
		return nil, err
	}
	st := &agent.Status
	if !hasRollout(agent) {
		st.StableRevision, st.CandidateRevision, st.Rollout = "", "", nil
		meta.RemoveStatusCondition(&st.Conditions, kapv1alpha1.ConditionRolledOut)
		for i := range revisions {
			if err := client.IgnoreNotFound(r.Delete(ctx, &revisions[i])); err != nil {
				return nil, fmt.Errorf("deleting revision %s: %w", revisions[i].Name, err)
			}
		}
		return nil, nil
	}

	current, revisions, err := r.currentRevision(ctx, agent, revisions)
	if err != nil {
		return nil, err
	}
	now := metav1.NewTime(r.now())
	stable := findRevision(revisions, st.StableRevision)
	out := &rollout{revisions: revisions}
	st.LatestRevision = max(st.LatestRevision, revisions[len(revisions)-1].Spec.Revision)
	switch {
	case stable == nil:
		// There is no revision to compare the first one with.
		out.promote(agent, nil, current)
		stable = current
	case stable.Name == current.Name:
		st.CandidateRevision = ""
	default:
		verdict, message, err := r.judge(ctx, agent, out, stable, current, now)
		if err != nil {
			return nil, err
		}
		switch verdict {
		case verdictPromote:
			out.promote(agent, stable, current)
			stable = current
		case verdictRevoke:
			// Pods of the earlier revision lose the grants at once.
			out.promote(agent, nil, current)
			stable = current
		case verdictReject:
			// The revision records the decision first: the rollout would start
			// again if only the agent did.
			if err := r.reject(ctx, current, message, now); err != nil {
				return nil, err
			}
			if st.Rollout == nil || st.Rollout.Phase != kapv1alpha1.RolloutRejected || st.CandidateRevision != "" {
				out.event(corev1.EventTypeWarning, eventRevisionRejected, "Revision %s was rejected: %s", current.Name, message)
			}
			st.CandidateRevision = ""
			st.Rollout = &kapv1alpha1.RolloutStatus{Phase: kapv1alpha1.RolloutRejected, Message: message}
		case verdictProgress:
			out.candidate = current
			out.requeueAfter = untilStepEnds(agent, now)
		}
	}
	out.stable = stable

	if ro := st.Rollout; ro == nil || (stable.Name == current.Name && ro.Phase != kapv1alpha1.RolloutReplacing) {
		st.Rollout = &kapv1alpha1.RolloutStatus{Phase: kapv1alpha1.RolloutComplete}
	} else if ro.Phase == kapv1alpha1.RolloutReplacing {
		n, err := r.countRevisionPods(ctx, agent, ro.ReplacedRevision)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			st.Rollout = &kapv1alpha1.RolloutStatus{Phase: kapv1alpha1.RolloutComplete}
		} else {
			ro.Message = fmt.Sprintf("waiting for the pods of revision %s to end, %d left", ro.ReplacedRevision, n)
		}
	}
	setRolledOut(agent, stable, current)
	return out, nil
}

type verdict int

const (
	verdictProgress verdict = iota
	verdictPromote
	verdictRevoke
	verdictReject
)

// judge decides what happens to the revision of the agent's spec, which is not the
// stable one. If it progresses, judge advances the rollout in the agent's status.
func (r *AgentReconciler) judge(ctx context.Context, agent *kapv1alpha1.Agent, out *rollout, stable, current *kapv1alpha1.AgentRevision, now metav1.Time) (verdict, string, error) {
	steps := agent.Spec.Rollout.Steps
	revokes, err := revision.OnlyRevokes(&stable.Spec, &current.Spec, agent.Namespace)
	if err != nil {
		return 0, "", err
	}
	switch {
	case agent.Annotations[kapv1alpha1.AnnotationRejectRevision] == current.Name:
		return verdictReject, "rejected by an operator", nil
	case agent.Annotations[kapv1alpha1.AnnotationPromoteRevision] == current.Name:
		return verdictPromote, "", nil
	case current.Status.Phase == kapv1alpha1.RevisionRejected:
		return verdictReject, current.Status.Message, nil
	case revokes:
		return verdictRevoke, "", nil
	case len(steps) == 0, current.Status.PromotedAt != nil:
		// Returning to a revision that was stable before is a rollback.
		return verdictPromote, "", nil
	}

	st := &agent.Status
	if st.CandidateRevision != current.Name || st.Rollout == nil || st.Rollout.StepStartedAt == nil {
		st.CandidateRevision = current.Name
		st.Rollout = &kapv1alpha1.RolloutStatus{Phase: kapv1alpha1.RolloutProgressing, Step: 1, StartedAt: &now, StepStartedAt: &now}
		out.event(corev1.EventTypeNormal, eventRolloutStarted, "Revision %s takes over the work of revision %s in %d steps",
			current.Name, stable.Name, len(steps))
	}
	ro := st.Rollout
	if g := failedGate(ro, current.Status.Analysis); g != nil {
		return verdictReject, fmt.Sprintf("gate %s failed: %s", g.Name, g.Message), nil
	}
	if ro.Phase == kapv1alpha1.RolloutAwaitingPromotion {
		if agent.Spec.Rollout.Promotion == kapv1alpha1.RolloutPromotionManual {
			return verdictProgress, "", nil
		}
		return verdictPromote, "", nil
	}
	// Steps may be removed while a rollout is in progress.
	ro.Step = min(ro.Step, int32(len(steps)))
	ro.Weight = steps[ro.Step-1].Weight

	pods, err := r.candidatePods(ctx, agent, current)
	if err != nil {
		return 0, "", err
	}
	if pods.failure != "" {
		return verdictReject, pods.failure, nil
	}
	waiting := pods.waiting
	if waiting == "" {
		waiting = r.waitingForRuns(agent, current.Status.Analysis, now)
	}
	if agent.Spec.Suspend {
		waiting = "the agent is suspended"
	}
	if left := stepTimeLeft(agent, now); waiting == "" && left > 0 {
		waiting = "the step lasts at least " + steps[ro.Step-1].MinDuration.Duration.String()
	}
	ro.Message = waiting
	if waiting != "" {
		return verdictProgress, "", nil
	}

	if int(ro.Step) < len(steps) {
		ro.Step++
		ro.Weight = steps[ro.Step-1].Weight
		ro.StepStartedAt = &now
		out.event(corev1.EventTypeNormal, eventRolloutStep, "Revision %s enters step %d of %d with a weight of %d%%",
			current.Name, ro.Step, len(steps), ro.Weight)
		return verdictProgress, "", nil
	}
	if agent.Spec.Rollout.Promotion == kapv1alpha1.RolloutPromotionManual {
		ro.Phase = kapv1alpha1.RolloutAwaitingPromotion
		ro.Message = "the revision completed all steps and waits for an operator to promote it"
		out.event(corev1.EventTypeNormal, eventAwaitingPromotion, "Revision %s completed all steps and waits for promotion", current.Name)
		return verdictProgress, "", nil
	}
	return verdictPromote, "", nil
}

// analysisMaxAge is the age up to which the analysis of a candidate's runs is
// accepted. The server renews it more often while a rollout is in progress.
const analysisMaxAge = 5 * time.Minute

// failedGate returns a gate that the candidate failed since its rollout started.
func failedGate(ro *kapv1alpha1.RolloutStatus, a *kapv1alpha1.RevisionAnalysis) *kapv1alpha1.GateStatus {
	if a == nil || a.ObservedAt.Before(ro.StartedAt) {
		return nil
	}
	for i := range a.Gates {
		if a.Gates[i].Result == kapv1alpha1.GateFailed {
			return &a.Gates[i]
		}
	}
	return nil
}

// waitingForRuns describes the runs that the current step still needs, if any.
func (r *AgentReconciler) waitingForRuns(agent *kapv1alpha1.Agent, a *kapv1alpha1.RevisionAnalysis, now metav1.Time) string {
	ro, spec := agent.Status.Rollout, agent.Spec.Rollout
	minRuns := int64(ptr.Deref(spec.Steps[ro.Step-1].MinRuns, 0))
	if minRuns == 0 && len(spec.Gates) == 0 {
		return ""
	}
	if a == nil || a.Step != ro.Step || a.ObservedAt.Before(ro.StepStartedAt) || now.Sub(a.ObservedAt.Time) > analysisMaxAge {
		return "waiting for the analysis of the candidate's runs"
	}
	if a.StepRuns < minRuns {
		return fmt.Sprintf("%d of %d runs of the step have ended", a.StepRuns, minRuns)
	}
	for _, g := range spec.Gates {
		i := slices.IndexFunc(a.Gates, func(s kapv1alpha1.GateStatus) bool { return s.Name == g.Name })
		if i < 0 {
			return "waiting for the analysis of gate " + g.Name
		}
		if s := &a.Gates[i]; s.Result != kapv1alpha1.GatePassed {
			return fmt.Sprintf("gate %s: %s", g.Name, s.Message)
		}
	}
	return ""
}

// stepTimeLeft returns how much of the minimum duration of the current step is
// left.
func stepTimeLeft(agent *kapv1alpha1.Agent, now metav1.Time) time.Duration {
	ro, steps := agent.Status.Rollout, agent.Spec.Rollout.Steps
	if ro == nil || ro.StepStartedAt == nil || ro.Step < 1 || int(ro.Step) > len(steps) || steps[ro.Step-1].MinDuration == nil {
		return 0
	}
	return max(ro.StepStartedAt.Add(steps[ro.Step-1].MinDuration.Duration).Sub(now.Time), 0)
}

// untilStepEnds returns when to look at the rollout again, or zero if only an
// event can continue it.
func untilStepEnds(agent *kapv1alpha1.Agent, now metav1.Time) time.Duration {
	if agent.Status.Rollout.Phase != kapv1alpha1.RolloutProgressing {
		return 0
	}
	if left := stepTimeLeft(agent, now); left > 0 {
		// Times in the status have a resolution of one second.
		return left + time.Second
	}
	return 0
}

// promote makes a revision the stable one. Pods of the replaced revision, if one
// is given, keep its grants until they end.
func (ro *rollout) promote(agent *kapv1alpha1.Agent, replaced, promoted *kapv1alpha1.AgentRevision) {
	st := &agent.Status
	if st.StableRevision != "" {
		ro.event(corev1.EventTypeNormal, eventRevisionPromoted, "Revision %s replaces revision %s", promoted.Name, st.StableRevision)
	}
	st.StableRevision, st.CandidateRevision = promoted.Name, ""
	st.Rollout = &kapv1alpha1.RolloutStatus{Phase: kapv1alpha1.RolloutComplete}
	if replaced != nil {
		st.Rollout = &kapv1alpha1.RolloutStatus{Phase: kapv1alpha1.RolloutReplacing, ReplacedRevision: replaced.Name}
	}
}

// reject records that a revision must not be rolled out again.
func (r *AgentReconciler) reject(ctx context.Context, rev *kapv1alpha1.AgentRevision, message string, now metav1.Time) error {
	if rev.Status.Phase == kapv1alpha1.RevisionRejected {
		return nil
	}
	original := rev.DeepCopy()
	rev.Status.Phase, rev.Status.Message, rev.Status.RejectedAt = kapv1alpha1.RevisionRejected, message, &now
	if err := r.Status().Patch(ctx, rev, client.MergeFrom(original)); err != nil {
		return fmt.Errorf("rejecting revision %s: %w", rev.Name, err)
	}
	return nil
}

func (r *AgentReconciler) event(agent *kapv1alpha1.Agent, e rolloutEvent) {
	if r.Recorder != nil {
		r.Recorder.Eventf(agent, nil, e.kind, e.reason, "Rollout", "%s", e.note)
	}
}

func setRolledOut(agent *kapv1alpha1.Agent, stable, current *kapv1alpha1.AgentRevision) {
	st := &agent.Status
	st.Rollout.Revision = current.Name
	message := st.Rollout.Message
	if stable.Name != current.Name {
		message = fmt.Sprintf("the agent runs revision %s; revision %s: %s", stable.Name, current.Name, orDefault(message, "in progress"))
	}
	setCondition(&st.Conditions, agent.Generation, kapv1alpha1.ConditionRolledOut, st.Rollout.Phase == kapv1alpha1.RolloutComplete,
		string(st.Rollout.Phase), message)
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// revisionsOf returns the revisions of an agent, the oldest first.
func revisionsOf(ctx context.Context, reader client.Reader, agent *kapv1alpha1.Agent) ([]kapv1alpha1.AgentRevision, error) {
	list := &kapv1alpha1.AgentRevisionList{}
	if err := reader.List(ctx, list, client.InNamespace(agent.Namespace), client.MatchingLabels(agentSelectorLabels(agent))); err != nil {
		return nil, fmt.Errorf("listing revisions: %w", err)
	}
	out := slices.DeleteFunc(list.Items, func(rev kapv1alpha1.AgentRevision) bool {
		return !metav1.IsControlledBy(&rev, agent) || !rev.DeletionTimestamp.IsZero()
	})
	slices.SortFunc(out, func(a, b kapv1alpha1.AgentRevision) int { return int(a.Spec.Revision - b.Spec.Revision) })
	return out, nil
}

func findRevision(revisions []kapv1alpha1.AgentRevision, name string) *kapv1alpha1.AgentRevision {
	for i := range revisions {
		if revisions[i].Name == name {
			return &revisions[i]
		}
	}
	return nil
}

// currentRevision returns the revision with the settings of the agent's spec,
// which it creates if none exists, and all revisions.
func (r *AgentReconciler) currentRevision(ctx context.Context, agent *kapv1alpha1.Agent, revisions []kapv1alpha1.AgentRevision) (*kapv1alpha1.AgentRevision, []kapv1alpha1.AgentRevision, error) {
	want := revision.Snapshot(&agent.Spec)
	hash, err := revision.Hash(&want)
	if err != nil {
		return nil, nil, err
	}
	if rev, err := matchRevision(agent, revisions, hash); rev != nil || err != nil {
		return rev, revisions, err
	}
	// The cache may not have the revision yet that was just created.
	if r.APIReader != nil {
		if revisions, err = revisionsOf(ctx, r.APIReader, agent); err != nil {
			return nil, nil, err
		}
		if rev, err := matchRevision(agent, revisions, hash); rev != nil || err != nil {
			return rev, revisions, err
		}
	}
	number := agent.Status.LatestRevision
	if n := len(revisions); n > 0 {
		number = max(number, revisions[n-1].Spec.Revision)
	}
	number++
	want.Agent, want.Revision = agent.Name, number
	rev := &kapv1alpha1.AgentRevision{
		ObjectMeta: metav1.ObjectMeta{
			Name:      boundedName("", agent.Name+"-"+strconv.FormatInt(number, 10)),
			Namespace: agent.Namespace,
			Labels:    objectLabels(agent),
		},
		Spec: want,
	}
	if err := controllerutil.SetControllerReference(agent, rev, r.Scheme()); err != nil {
		return nil, nil, err
	}
	if err := r.Create(ctx, rev, client.FieldOwner(FieldOwner)); err != nil {
		return nil, nil, fmt.Errorf("creating revision %s: %w", rev.Name, err)
	}
	revisions = append(revisions, *rev)
	return &revisions[len(revisions)-1], revisions, nil
}

// matchRevision returns the latest revision with the given settings, unless it was
// rejected and an operator wants to roll its settings out again.
func matchRevision(agent *kapv1alpha1.Agent, revisions []kapv1alpha1.AgentRevision, hash string) (*kapv1alpha1.AgentRevision, error) {
	for i := len(revisions) - 1; i >= 0; i-- {
		rev := &revisions[i]
		have, err := revision.Hash(&rev.Spec)
		if err != nil {
			return nil, err
		}
		if have != hash {
			continue
		}
		if rev.Status.Phase == kapv1alpha1.RevisionRejected && agent.Annotations[kapv1alpha1.AnnotationRetryRevision] == rev.Name {
			return nil, nil
		}
		return rev, nil
	}
	return nil, nil
}

// recordPhases updates the phases of the revisions and deletes those beyond the
// history limit. It must be called once the agent's status is recorded, because a
// revision that was stable is promoted without steps later.
func (r *AgentReconciler) recordPhases(ctx context.Context, agent *kapv1alpha1.Agent, revisions []kapv1alpha1.AgentRevision) error {
	now := metav1.NewTime(r.now())
	st := &agent.Status
	inUse := []string{st.StableRevision, st.CandidateRevision, st.Rollout.ReplacedRevision, revisions[len(revisions)-1].Name}
	keep := int(ptr.Deref(agent.Spec.Rollout.HistoryLimit, defaultHistoryLimit))
	for i := len(revisions) - 1; i >= 0; i-- {
		rev := &revisions[i]
		original := rev.DeepCopy()
		switch {
		case rev.Name == st.StableRevision:
			rev.Status.Phase = kapv1alpha1.RevisionStable
			rev.Status.Message, rev.Status.RejectedAt = "", nil
			if rev.Status.PromotedAt == nil {
				rev.Status.PromotedAt = &now
			}
		case rev.Name == st.CandidateRevision:
			rev.Status.Phase = kapv1alpha1.RevisionCandidate
		case rev.Status.Phase != kapv1alpha1.RevisionRejected:
			rev.Status.Phase = kapv1alpha1.RevisionSuperseded
		}
		if !slices.Contains(inUse, rev.Name) && rev.Status.Phase != kapv1alpha1.RevisionCandidate {
			if keep--; keep < 0 {
				if err := client.IgnoreNotFound(r.Delete(ctx, rev)); err != nil {
					return fmt.Errorf("deleting revision %s: %w", rev.Name, err)
				}
				continue
			}
		}
		if equality.Semantic.DeepEqual(rev.Status, original.Status) {
			continue
		}
		if err := r.Status().Patch(ctx, rev, client.MergeFrom(original)); err != nil {
			return fmt.Errorf("updating the status of revision %s: %w", rev.Name, err)
		}
	}
	return nil
}

func (r *AgentReconciler) countRevisionPods(ctx context.Context, agent *kapv1alpha1.Agent, name string) (int, error) {
	labels := agentSelectorLabels(agent)
	labels[kapv1alpha1.LabelRevision] = name
	pods := &corev1.PodList{}
	if err := r.List(ctx, pods, client.InNamespace(agent.Namespace), client.MatchingLabels(labels)); err != nil {
		return 0, err
	}
	n := 0
	for i := range pods.Items {
		if p := pods.Items[i].Status.Phase; p != corev1.PodSucceeded && p != corev1.PodFailed {
			n++
		}
	}
	return n, nil
}

// candidateState describes the pods of a candidate.
type candidateState struct {
	// waiting describes the pods that are missing, if any.
	waiting string
	// failure describes why the pods cannot run, if they failed.
	failure string
}

// candidatePods reports whether the candidate has the pods of the current step.
// Task agents have pods only while they run tasks.
func (r *AgentReconciler) candidatePods(ctx context.Context, agent *kapv1alpha1.Agent, rev *kapv1alpha1.AgentRevision) (candidateState, error) {
	if agent.Spec.Mode != kapv1alpha1.AgentModeService {
		return candidateState{}, nil
	}
	want := candidateReplicas(agent)
	d, err := r.deployment(ctx, agent.Namespace, CandidateDeploymentName(agent))
	if err != nil {
		return candidateState{}, err
	}
	if d == nil || !runsRevision(d, rev.Name) {
		return candidateState{waiting: fmt.Sprintf("0 of %d pods are available", want)}, nil
	}
	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Reason == "ProgressDeadlineExceeded" && d.Status.ObservedGeneration == d.Generation {
			return candidateState{failure: fmt.Sprintf("only %d of %d pods became available in time", d.Status.AvailableReplicas, want)}, nil
		}
	}
	if want == 0 {
		return candidateState{waiting: "the agent has no replicas"}, nil
	}
	if ptr.Deref(d.Spec.Replicas, 1) != want || !updated(d) {
		return candidateState{waiting: fmt.Sprintf("%d of %d pods are available", d.Status.AvailableReplicas, want)}, nil
	}
	return candidateState{}, nil
}

// deployment returns a Deployment, or nil if it does not exist.
func (r *AgentReconciler) deployment(ctx context.Context, namespace, name string) (*appsv1.Deployment, error) {
	d := &appsv1.Deployment{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, d); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return d, nil
}

func runsRevision(d *appsv1.Deployment, name string) bool {
	return d.Spec.Template.Labels[kapv1alpha1.LabelRevision] == name
}

// updated reports whether all pods of a Deployment have its current template and
// are available.
func updated(d *appsv1.Deployment) bool {
	want := ptr.Deref(d.Spec.Replicas, 1)
	return d.Status.ObservedGeneration == d.Generation && d.Status.UpdatedReplicas == want &&
		d.Status.AvailableReplicas == want && d.Status.Replicas == want
}

func totalReplicas(agent *kapv1alpha1.Agent) int32 {
	if agent.Spec.Suspend {
		return 0
	}
	return ptr.Deref(agent.Spec.Replicas, 1)
}

// candidateReplicas returns the number of pods of the candidate of a Service agent
// in the current step.
func candidateReplicas(agent *kapv1alpha1.Agent) int32 {
	total := int64(totalReplicas(agent))
	return int32((total*int64(agent.Status.Rollout.Weight) + 99) / 100)
}

// stableReplicas returns the number of pods of the stable revision while the
// given number of pods of the candidate is available. The stable revision keeps a pod as
// long as the candidate does not perform all work.
func stableReplicas(agent *kapv1alpha1.Agent, candidates int32) int32 {
	total := totalReplicas(agent)
	if total == 0 {
		return 0
	}
	if agent.Status.Rollout.Weight >= 100 {
		return total - candidates
	}
	return max(total-candidates, 1)
}

// applyRevisions maintains the Deployments of a Service agent with a rollout: the
// agent's Deployment, which runs the stable revision, and that of the candidate.
func (r *AgentReconciler) applyRevisions(ctx context.Context, agent *kapv1alpha1.Agent, ro *rollout) error {
	stable := revisionDeployment(agent, ro.stable, kapv1alpha1.TrackStable)
	stable.Spec.Replicas = ptr.To(totalReplicas(agent))
	name := CandidateDeploymentName(agent)

	if ro.candidate != nil {
		// The stable revision gives up as many pods as the candidate has
		// available, so that the agent keeps its capacity.
		d, err := r.deployment(ctx, agent.Namespace, name)
		if err != nil {
			return err
		}
		want, available := candidateReplicas(agent), int32(0)
		if d != nil {
			available = min(d.Status.AvailableReplicas, want)
		}
		stable.Spec.Replicas = ptr.To(stableReplicas(agent, available))
		candidate := revisionDeployment(agent, ro.candidate, kapv1alpha1.TrackCandidate)
		candidate.Name = name
		candidate.Spec.Replicas = ptr.To(want)
		if err := r.applyOwned(ctx, agent, candidate); err != nil {
			return err
		}
		return r.applyOwned(ctx, agent, stable)
	}

	if err := r.applyOwned(ctx, agent, stable); err != nil {
		return err
	}
	// The pods of a promoted candidate serve until the agent's Deployment runs
	// the revision as well.
	candidate, err := r.deployment(ctx, agent.Namespace, name)
	if err != nil || candidate == nil {
		return err
	}
	if runsRevision(candidate, ro.stable.Name) && !agent.Spec.Suspend {
		d, err := r.deployment(ctx, agent.Namespace, agent.Name)
		if err != nil {
			return err
		}
		if d == nil || !runsRevision(d, ro.stable.Name) || !updated(d) {
			return nil
		}
	}
	return deleteIfOwned(ctx, r.Client, agent, candidate)
}

func revisionDeployment(agent *kapv1alpha1.Agent, rev *kapv1alpha1.AgentRevision, track string) *appsv1.Deployment {
	d := desiredDeployment(revision.Apply(agent, rev))
	d.Spec.Template.Labels[kapv1alpha1.LabelRevision] = rev.Name
	d.Spec.Template.Labels[kapv1alpha1.LabelTrack] = track
	if track == kapv1alpha1.TrackCandidate {
		// The selector of the agent's Deployment is immutable and matches these
		// pods, too; the Deployments tell their ReplicaSets apart by owner.
		d.Spec.Selector.MatchLabels[kapv1alpha1.LabelTrack] = track
	}
	return d
}

// taskRevision returns the name of the revision that executes a task: that of the
// candidate for the share of tasks given by its weight.
func taskRevision(agent *kapv1alpha1.Agent, uid types.UID) string {
	st := &agent.Status
	if st.CandidateRevision != "" && st.Rollout != nil && taskBucket(uid) < st.Rollout.Weight {
		return st.CandidateRevision
	}
	return st.StableRevision
}

// taskBucket assigns a task one of 100 buckets of equal size.
func taskBucket(uid types.UID) int32 {
	sum := sha256.Sum256([]byte(uid))
	return int32(binary.BigEndian.Uint64(sum[:8]) % 100)
}
