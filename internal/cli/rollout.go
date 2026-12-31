package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/duration"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/revision"
)

// rolloutPollInterval is how often a waiting command reads the agent.
var rolloutPollInterval = 2 * time.Second

func newRolloutCommand(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rollout",
		Short: "Inspect and control the rollout of an agent's revisions",
		Long: `Inspect and control how a new revision of an agent takes over from the stable
one. Agents have revisions if their spec sets rollout.`,
	}
	cmd.AddCommand(newRolloutStatusCommand(g), newRolloutHistoryCommand(g), newRolloutUndoCommand(g),
		newRolloutDecision(g, "promote AGENT", "Make the new revision the stable one",
			`Make the revision of the agent's spec the stable one, without waiting for the
remaining steps and gates. This also applies to a rejected revision.`,
			func(st *rolloutState) (map[string]any, string, error) {
				if st.current.Name == st.agent.Status.StableRevision {
					return nil, "", fmt.Errorf("revision %s is already the stable one", st.current.Name)
				}
				return map[string]any{
					kapv1alpha1.AnnotationPromoteRevision: st.current.Name,
					kapv1alpha1.AnnotationRejectRevision:  nil,
				}, "promoted", nil
			}),
		newRolloutDecision(g, "reject AGENT", "Reject the new revision",
			`Reject the candidate of the rollout in progress. Its pods are removed, and the
agent keeps running the stable revision until its spec changes.`,
			func(st *rolloutState) (map[string]any, string, error) {
				if st.agent.Status.CandidateRevision == "" || st.current.Name != st.agent.Status.CandidateRevision {
					return nil, "", errors.New("the agent has no rollout in progress")
				}
				return map[string]any{
					kapv1alpha1.AnnotationRejectRevision:  st.current.Name,
					kapv1alpha1.AnnotationPromoteRevision: nil,
				}, "rejected", nil
			}),
		newRolloutDecision(g, "retry AGENT", "Roll out a rejected revision again",
			`Roll out the settings of the rejected revision again, as a new revision.`,
			func(st *rolloutState) (map[string]any, string, error) {
				if st.current.Status.Phase != kapv1alpha1.RevisionRejected {
					return nil, "", fmt.Errorf("revision %s was not rejected", st.current.Name)
				}
				return map[string]any{kapv1alpha1.AnnotationRetryRevision: st.current.Name}, "rolled out again", nil
			}),
	)
	return cmd
}

// rolloutState holds an agent and its revisions, the oldest first.
type rolloutState struct {
	agent     *kapv1alpha1.Agent
	revisions []kapv1alpha1.AgentRevision
	// current is the revision with the settings of the agent's spec.
	current *kapv1alpha1.AgentRevision
}

func (s *session) rollout(ctx context.Context, name string) (*rolloutState, error) {
	st := &rolloutState{agent: &kapv1alpha1.Agent{}}
	if err := s.kube.Get(ctx, types.NamespacedName{Namespace: s.namespace, Name: name}, st.agent); err != nil {
		return nil, err
	}
	if st.agent.Spec.Rollout == nil {
		return nil, fmt.Errorf("agent %s/%s has no revisions: its spec does not set rollout", s.namespace, name)
	}
	list := &kapv1alpha1.AgentRevisionList{}
	if err := s.kube.List(ctx, list, client.InNamespace(s.namespace)); err != nil {
		return nil, err
	}
	st.revisions = slices.DeleteFunc(list.Items, func(r kapv1alpha1.AgentRevision) bool { return r.Spec.Agent != name })
	slices.SortFunc(st.revisions, func(a, b kapv1alpha1.AgentRevision) int { return int(a.Spec.Revision - b.Spec.Revision) })
	snapshot := revision.Snapshot(&st.agent.Spec)
	want, err := revision.Hash(&snapshot)
	if err != nil {
		return nil, err
	}
	for i := len(st.revisions) - 1; i >= 0; i-- {
		hash, err := revision.Hash(&st.revisions[i].Spec)
		if err != nil {
			return nil, err
		}
		if hash == want {
			st.current = &st.revisions[i]
			break
		}
	}
	return st, nil
}

func (st *rolloutState) find(name string) *kapv1alpha1.AgentRevision {
	for i := range st.revisions {
		if st.revisions[i].Name == name {
			return &st.revisions[i]
		}
	}
	return nil
}

func newRolloutDecision(g *globals, use, short, long string, decide func(*rolloutState) (annotations map[string]any, done string, err error)) *cobra.Command {
	return &cobra.Command{
		Use:   use,
		Short: short,
		Long:  long + "\n\nThis requires patch on the agent.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			st, err := s.rollout(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if st.current == nil {
				return errors.New("the controller has not created the revision of the agent's spec yet")
			}
			annotations, done, err := decide(st)
			if err != nil {
				return err
			}
			data, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": annotations}})
			if err != nil {
				return err
			}
			if err := s.patchAgent(cmd.Context(), args[0], data); err != nil {
				return err
			}
			fmt.Fprintf(g.out, "revision %s of agent %s/%s %s\n", st.current.Name, s.namespace, args[0], done)
			return nil
		},
	}
}

func newRolloutUndoCommand(g *globals) *cobra.Command {
	var to string
	cmd := &cobra.Command{
		Use:   "undo AGENT",
		Short: "Return an agent to an earlier revision",
		Long: `Replace the pod template, runtime, grants and limits in the agent's spec with
those of an earlier revision: by default the stable one if another is being
rolled out or was rejected, and otherwise the one that was stable before.

A revision that was stable before takes effect at once. If the agent is deployed
from a repository, revert the change there as well.

This requires patch on the agent.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			st, err := s.rollout(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			target, err := st.undoTarget(to)
			if err != nil {
				return err
			}
			if st.current != nil && st.current.Name == target.Name {
				return fmt.Errorf("the agent's spec already has the settings of revision %s", target.Name)
			}
			updated := revision.Apply(st.agent, target)
			if err := s.kube.Patch(cmd.Context(), updated, client.MergeFromWithOptions(st.agent, client.MergeFromWithOptimisticLock{})); err != nil {
				return err
			}
			fmt.Fprintf(g.out, "agent %s/%s returned to revision %s\n", s.namespace, args[0], target.Name)
			switch {
			case target.Status.Phase == kapv1alpha1.RevisionRejected:
				fmt.Fprintln(g.out, "The revision was rejected before. Use rollout retry or rollout promote to run it.")
			case target.Status.PromotedAt == nil:
				fmt.Fprintln(g.out, "The revision was never stable, so it goes through the steps of the rollout.")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "The revision to return to.")
	return cmd
}

// undoTarget returns the revision to return to.
func (st *rolloutState) undoTarget(name string) (*kapv1alpha1.AgentRevision, error) {
	stable := st.agent.Status.StableRevision
	if name == "" && (st.current == nil || st.current.Name != stable) {
		name = stable
	}
	if name != "" {
		if rev := st.find(name); rev != nil {
			return rev, nil
		}
		return nil, fmt.Errorf("agent %s has no revision %s", st.agent.Name, name)
	}
	for i := len(st.revisions) - 1; i >= 0; i-- {
		rev := &st.revisions[i]
		if rev.Name != stable && rev.Status.PromotedAt != nil && rev.Spec.Revision < st.current.Spec.Revision {
			return rev, nil
		}
	}
	return nil, errors.New("no earlier revision was stable; choose one with --to")
}

func newRolloutHistoryCommand(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "history AGENT",
		Short: "List the revisions of an agent",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			st, err := s.rollout(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(g.out, 0, 0, 3, ' ', 0)
			fmt.Fprintln(w, "REVISION\tPHASE\tCREATED\tPROMOTED\tIMAGES\tMESSAGE")
			for i := len(st.revisions) - 1; i >= 0; i-- {
				r := &st.revisions[i]
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", r.Name, dash(string(r.Status.Phase)), age(r.CreationTimestamp.Time),
					ageOrDash(r.Status.PromotedAt), dash(oneLine(images(r))), dash(oneLine(r.Status.Message)))
			}
			return w.Flush()
		},
	}
}

func images(r *kapv1alpha1.AgentRevision) string {
	if r.Spec.Template == nil {
		return ""
	}
	var out []string
	for i := range r.Spec.Template.Spec.Containers {
		out = append(out, r.Spec.Template.Spec.Containers[i].Image)
	}
	return strings.Join(out, ",")
}

func age(t time.Time) string { return duration.HumanDuration(max(time.Since(t), 0)) }

func ageOrDash(t *metav1.Time) string {
	if t == nil {
		return "-"
	}
	return age(t.Time)
}

func newRolloutStatusCommand(g *globals) *cobra.Command {
	var wait bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "status AGENT",
		Short: "Show the rollout of an agent",
		Long: `Show which revision an agent runs, how far the rollout of a new one has come, and
the outcome of its gates.

With --wait, the command returns when the rollout of the agent's current spec
ends: successfully when the revision is stable or waits for promotion, and with
exit code 1 when it was rejected.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, timeout)
				defer cancel()
			}
			last := ""
			for {
				st, err := s.rollout(ctx, args[0])
				if err != nil {
					if wait && errors.Is(ctx.Err(), context.DeadlineExceeded) {
						return fmt.Errorf("the rollout did not end within %s", timeout)
					}
					return err
				}
				if !wait {
					return printRollout(g.out, st)
				}
				line, ended := progress(st)
				if ended {
					if err := printRollout(g.out, st); err != nil {
						return err
					}
					if st.agent.Status.Rollout.Phase == kapv1alpha1.RolloutRejected {
						return errSilent
					}
					return nil
				}
				if line != last {
					fmt.Fprintln(g.out, line)
					last = line
				}
				select {
				case <-ctx.Done():
					if errors.Is(ctx.Err(), context.DeadlineExceeded) {
						return fmt.Errorf("the rollout did not end within %s", timeout)
					}
					return ctx.Err()
				case <-time.After(rolloutPollInterval):
				}
			}
		},
	}
	cmd.Flags().BoolVar(&wait, "wait", false, "Wait until the rollout ends.")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "How long to wait; 0 waits without a limit.")
	return cmd
}

// progress describes a rollout in one line, and reports whether it has ended.
func progress(st *rolloutState) (string, bool) {
	a := st.agent
	c := meta.FindStatusCondition(a.Status.Conditions, kapv1alpha1.ConditionRolledOut)
	if c == nil || c.ObservedGeneration != a.Generation || a.Status.Rollout == nil {
		return "waiting for the controller to observe the agent", false
	}
	switch a.Status.Rollout.Phase {
	case kapv1alpha1.RolloutComplete, kapv1alpha1.RolloutRejected, kapv1alpha1.RolloutAwaitingPromotion:
		return "", true
	}
	return oneLine(rolloutLine(a)), false
}

func rolloutLine(a *kapv1alpha1.Agent) string {
	ro := a.Status.Rollout
	line := string(ro.Phase)
	if ro.Step > 0 {
		line = fmt.Sprintf("step %d of %d at %d%%", ro.Step, len(a.Spec.Rollout.Steps), ro.Weight)
	}
	if ro.Message != "" {
		line += ": " + ro.Message
	}
	return line
}

func printRollout(out io.Writer, st *rolloutState) error {
	a := st.agent
	ro := a.Status.Rollout
	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintf(w, "Agent:\t%s/%s\n", a.Namespace, a.Name)
	if ro == nil {
		fmt.Fprintf(w, "Phase:\t-\n")
		return w.Flush()
	}
	fmt.Fprintf(w, "Phase:\t%s\n", ro.Phase)
	fmt.Fprintf(w, "Stable:\t%s\n", dash(a.Status.StableRevision))
	switch {
	case a.Status.CandidateRevision != "":
		fmt.Fprintf(w, "Candidate:\t%s\n", a.Status.CandidateRevision)
	case ro.Phase == kapv1alpha1.RolloutRejected && st.current != nil:
		fmt.Fprintf(w, "Rejected:\t%s\n", st.current.Name)
	case ro.ReplacedRevision != "":
		fmt.Fprintf(w, "Replaces:\t%s\n", ro.ReplacedRevision)
	}
	if ro.Step > 0 {
		fmt.Fprintf(w, "Step:\t%d of %d at %d%%, since %s\n", ro.Step, len(a.Spec.Rollout.Steps), ro.Weight, ageOrDash(ro.StepStartedAt))
	}
	var analysis *kapv1alpha1.RevisionAnalysis
	if st.current != nil && st.current.Name != a.Status.StableRevision {
		analysis = st.current.Status.Analysis
	}
	if analysis != nil {
		fmt.Fprintf(w, "Runs:\t%d ended, %d of them during step %d\n", analysis.Runs, analysis.StepRuns, analysis.Step)
	}
	if ro.Message != "" {
		fmt.Fprintf(w, "Message:\t%s\n", oneLine(ro.Message))
	}
	if err := w.Flush(); err != nil || analysis == nil || len(analysis.Gates) == 0 {
		return err
	}
	fmt.Fprintln(out)
	w = tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "GATE\tRESULT\tVALUE\tSTABLE\tLIMIT\tMESSAGE")
	for _, gate := range analysis.Gates {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", gate.Name, gate.Result, dash(gate.Value), dash(gate.StableValue), dash(gate.Limit), dash(oneLine(gate.Message)))
	}
	return w.Flush()
}
