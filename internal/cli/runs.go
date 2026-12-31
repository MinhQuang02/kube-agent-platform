package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/duration"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
)

func newRunsCommand(g *globals) *cobra.Command {
	list := &listRunsOptions{globals: g}
	cmd := &cobra.Command{
		Use:     "runs",
		Aliases: []string{"run"},
		Short:   "List, inspect, score and stop recorded runs",
		Long: `List the recorded runs of agents, most recently started first.

Runs are read from the records.kap.dev API, which requires list on runs in
the namespace, or cluster-wide with --all-namespaces.`,
		Example: `  # Runs of the current namespace started in the last hour
  kubectl kap runs --since 1h

  # Runs of one agent in all namespaces
  kubectl kap runs -A --agent triage

  # What agents did for a user today
  kubectl kap runs -A --user alice@example.com --since 24h`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return list.run(cmd.Context()) },
	}
	list.addFlags(cmd)
	cmd.AddCommand(newShowRunCommand(g), newTreeCommand(g), newScoreRunCommand(g), newStopRunCommand(g))
	return cmd
}

type listRunsOptions struct {
	*globals
	allNamespaces bool
	agent         string
	user          string
	revision      string
	since         string
	limit         int
	output        string
	now           func() time.Time
}

func (o *listRunsOptions) addFlags(cmd *cobra.Command) {
	f := cmd.Flags()
	f.BoolVarP(&o.allNamespaces, "all-namespaces", "A", false, "List the runs of all namespaces.")
	f.StringVar(&o.agent, "agent", "", "List only the runs of this agent.")
	f.StringVar(&o.user, "user", "", "List only the runs that acted for the user with this subject or name.")
	f.StringVar(&o.revision, "revision", "", "List only the runs of this revision of an agent.")
	f.StringVar(&o.since, "since", "", "List only runs started within this duration, such as 1h, or since this RFC 3339 time.")
	f.IntVar(&o.limit, "limit", 50, "Maximum number of runs to list; 0 lists all.")
	f.StringVarP(&o.output, "output", "o", "", "Output format: json or yaml. Prints a table by default.")
}

func (o *listRunsOptions) run(ctx context.Context) error {
	if o.limit < 0 {
		return fmt.Errorf("--limit must not be negative")
	}
	s, err := o.connect()
	if err != nil {
		return err
	}
	path := "/namespaces/" + s.namespace + "/runs"
	if o.allNamespaces {
		path = "/runs"
	}
	query := url.Values{}
	if o.agent != "" {
		query.Set("labelSelector", recordsv1alpha1.AgentLabel+"="+o.agent)
	}
	var selectors []string
	if o.user != "" {
		selectors = append(selectors, "user="+fields.EscapeValue(o.user))
	}
	if o.revision != "" {
		selectors = append(selectors, "revision="+fields.EscapeValue(o.revision))
	}
	if len(selectors) > 0 {
		query.Set("fieldSelector", strings.Join(selectors, ","))
	}
	if o.since != "" {
		query.Set("since", o.since)
	}
	all := recordsv1alpha1.RunList{Items: []recordsv1alpha1.Run{}}
	all.APIVersion, all.Kind = recordsv1alpha1.GroupVersion.String(), "RunList"
	for {
		pageSize := 500
		if o.limit > 0 {
			pageSize = min(pageSize, o.limit-len(all.Items))
		}
		query.Set("limit", strconv.Itoa(pageSize))
		var page recordsv1alpha1.RunList
		if err := s.get(ctx, path, query, &page); err != nil {
			return err
		}
		all.Items = append(all.Items, page.Items...)
		if page.Continue == "" || (o.limit > 0 && len(all.Items) >= o.limit) {
			all.Continue = page.Continue
			break
		}
		query.Set("continue", page.Continue)
	}
	if o.output != "" {
		return printObject(o.out, o.output, all)
	}
	if len(all.Items) == 0 {
		if o.allNamespaces {
			fmt.Fprintln(o.out, "No runs found.")
		} else {
			fmt.Fprintf(o.out, "No runs found in %s namespace.\n", s.namespace)
		}
		return nil
	}
	now := time.Now()
	if o.now != nil {
		now = o.now()
	}
	printRunTable(o.out, all.Items, o.allNamespaces, now)
	return nil
}

func printRunTable(out io.Writer, runs []recordsv1alpha1.Run, withNamespace bool, now time.Time) {
	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	header := "NAME\tAGENT\tSTATUS\tSTEPS\tDENIALS\tTOKENS\tCOST\tDURATION\tAGE"
	if withNamespace {
		header = "NAMESPACE\t" + header
	}
	withUser := slices.ContainsFunc(runs, func(r recordsv1alpha1.Run) bool { return r.User != nil })
	if withUser {
		header += "\tUSER"
	}
	fmt.Fprintln(w, header)
	for i := range runs {
		r := &runs[i]
		status, end := runStatus(r)
		row := fmt.Sprintf("%s\t%s\t%s\t%d\t%d\t%d\t%s\t%s\t%s", r.Name, r.Agent, status, r.Summary.Steps, r.Summary.Denials,
			r.Summary.InputTokens+r.Summary.OutputTokens, dollars(r.Summary.CostMicros),
			shortDuration(end.Sub(r.StartedAt)), duration.HumanDuration(now.Sub(r.StartedAt)))
		if withNamespace {
			row = r.Namespace + "\t" + row
		}
		if withUser {
			user := "-"
			if r.User != nil {
				user = truncateText(oneLine(r.User.DisplayName()), maxUserWidth)
			}
			row += "\t" + user
		}
		fmt.Fprintln(w, row)
	}
	_ = w.Flush()
}

// shortDuration formats the duration of a run, with fractions of a second for
// short runs.
func shortDuration(d time.Duration) string {
	switch {
	case d < 0:
		return "0s"
	case d < time.Second:
		return strconv.FormatInt(d.Milliseconds(), 10) + "ms"
	case d < time.Minute:
		return strconv.FormatFloat(d.Seconds(), 'f', 1, 64) + "s"
	}
	return duration.HumanDuration(d)
}

func plural(n int64, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.FormatInt(n, 10) + " " + noun + "s"
}

func runStatus(r *recordsv1alpha1.Run) (string, time.Time) {
	if r.EndedAt != nil {
		return "Ended", *r.EndedAt
	}
	return "Running", r.LastStepAt
}

func dollars(micros int64) string {
	return "$" + money.Micros(micros).String()
}

// resolveAgent returns the agent of a run, looking it up by run ID if agent
// is empty.
func (s *session) resolveAgent(ctx context.Context, runID, agent string) (string, error) {
	if agent != "" {
		return agent, nil
	}
	var run recordsv1alpha1.Run
	if err := s.get(ctx, "/namespaces/"+s.namespace+"/runs/"+runID, nil, &run); err != nil {
		return "", err
	}
	return run.Agent, nil
}

func newShowRunCommand(g *globals) *cobra.Command {
	var agent, output string
	var now func() time.Time
	cmd := &cobra.Command{
		Use:   "show RUN_ID",
		Short: "Show a run and the timeline of its steps",
		Long: `Show a recorded run with its steps in the order they happened: model calls,
tool calls, calls to other agents, egress connections and the decisions taken
for them.

Reading the steps requires get on agents/runs for the run's agent.`,
		Example: `  kubectl kap runs show run-7f3a9c2e1b4d6a80
  kubectl kap runs show run-7f3a9c2e1b4d6a80 --agent triage -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			s, err := g.connect()
			if err != nil {
				return err
			}
			if agent, err = s.resolveAgent(ctx, args[0], agent); err != nil {
				return err
			}
			var run recordsv1alpha1.Run
			if err := s.get(ctx, "/namespaces/"+s.namespace+"/agents/"+agent+"/runs/"+args[0], nil, &run); err != nil {
				return err
			}
			if output != "" {
				return printObject(g.out, output, run)
			}
			t := time.Now()
			if now != nil {
				t = now()
			}
			printRun(g.out, &run, t)
			return nil
		},
	}
	cmd.Flags().StringVar(&agent, "agent", "", "The agent of the run; looked up by run ID if not set.")
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output format: json or yaml.")
	return cmd
}

func printRun(out io.Writer, r *recordsv1alpha1.Run, now time.Time) {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	s := r.Summary
	status, end := runStatus(r)
	mode := ""
	if r.Mode != "" {
		mode = " (" + r.Mode + ")"
	}
	fmt.Fprintf(w, "Run:\t%s\n", r.Name)
	fmt.Fprintf(w, "Agent:\t%s/%s%s\n", r.Namespace, r.Agent, mode)
	if r.Revision != "" {
		fmt.Fprintf(w, "Revision:\t%s\n", oneLine(r.Revision))
	}
	if o := r.Origin; o != nil {
		fmt.Fprintf(w, "Called by:\t%s/%s, run %s\n", o.Parent.Namespace, o.Parent.Agent, o.Parent.Run)
		if o.Root != o.Parent {
			fmt.Fprintf(w, "Root:\t%s/%s, run %s, %d calls up\n", o.Root.Namespace, o.Root.Agent, o.Root.Run, o.Depth)
		}
	}
	if r.User != nil {
		fmt.Fprintf(w, "User:\t%s\n", describeUser(r.User))
	}
	fmt.Fprintf(w, "Status:\t%s\n", status)
	fmt.Fprintf(w, "Started:\t%s (%s ago)\n", r.StartedAt.UTC().Format(time.RFC3339), duration.HumanDuration(now.Sub(r.StartedAt)))
	fmt.Fprintf(w, "Duration:\t%s\n", formatOffset(end.Sub(r.StartedAt)))
	kinds := []string{plural(s.ModelCalls, "model call"), plural(s.ToolCalls, "tool call")}
	if s.AgentCalls > 0 {
		kinds = append(kinds, plural(s.AgentCalls, "agent call"))
	}
	kinds = append(kinds, plural(s.EgressConnections, "egress connection"))
	fmt.Fprintf(w, "Steps:\t%d (%s)\n", s.Steps, strings.Join(kinds, ", "))
	if s.RuntimeEvents > 0 {
		fmt.Fprintf(w, "Runtime events:\t%d\n", s.RuntimeEvents)
	}
	fmt.Fprintf(w, "Denials:\t%d\n", s.Denials)
	if s.Errors > 0 || s.ToolErrors > 0 {
		fmt.Fprintf(w, "Errors:\t%s, %s\n", plural(s.Errors, "failed call"), plural(s.ToolErrors, "tool result")+" with an error")
	}
	fmt.Fprintf(w, "Tokens:\t%d input, %d output\n", s.InputTokens, s.OutputTokens)
	fmt.Fprintf(w, "Cost:\t%s\n", dollars(s.CostMicros))
	_ = w.Flush()
	if len(r.Scores) > 0 {
		fmt.Fprintln(out)
		w = tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		printScores(w, r.Scores)
		_ = w.Flush()
	}
	if len(r.Steps) == 0 {
		return
	}
	fmt.Fprintln(out)
	w = tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "TIME\tKIND\tTARGET\tDECISION\tDETAILS")
	for i := range r.Steps {
		st := &r.Steps[i]
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", "+"+formatOffset(st.Time.Sub(r.StartedAt)), st.Kind, stepTarget(st), stepDecision(st), stepDetails(st))
	}
	_ = w.Flush()
	if total := s.Steps + s.RuntimeEvents; int64(len(r.Steps)) < total {
		fmt.Fprintf(out, "\nShowing %d of %d steps.\n", len(r.Steps), total)
	}
}

// describeUser names a user and the provider that authenticated it.
func describeUser(u *event.User) string {
	d := u.Subject
	if u.Name != "" {
		d = u.Name + " (" + u.Subject + ")"
	}
	return oneLine(d + ", " + u.Issuer)
}

func formatOffset(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return strconv.FormatFloat(d.Seconds(), 'f', 3, 64) + "s"
	}
	return d.Round(time.Second).String()
}

func stepTarget(st *event.Step) string {
	if t := st.Target(); t != "" {
		return truncateText(oneLine(t), maxTargetWidth)
	}
	return "-"
}

// maxUserWidth keeps long names of users from widening the table.
const maxUserWidth = 48

// maxTargetWidth keeps long command lines from widening the timeline.
const maxTargetWidth = 80

func truncateText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func stepDecision(st *event.Step) string {
	if o := st.Outcome(); o != "" {
		return o
	}
	return "-"
}

func stepDetails(st *event.Step) string {
	if st.Kind.IsRuntime() {
		return runtimeDetails(st)
	}
	var parts []string
	if !st.Decision.Allowed && st.Decision.Reason != "" {
		parts = append(parts, st.Decision.Reason)
	}
	if f := st.Fallback; f != nil {
		parts = append(parts, fmt.Sprintf("%s requested, replaced by budget %s", f.RequestedModel, f.Budget))
	}
	if u := st.Usage; u != nil {
		parts = append(parts, fmt.Sprintf("%d/%d tokens", u.InputTokens, u.OutputTokens), dollars(u.CostMicros))
	}
	if st.StatusCode != 0 {
		parts = append(parts, "HTTP "+strconv.Itoa(st.StatusCode))
	}
	if st.DurationMS > 0 {
		parts = append(parts, formatOffset(time.Duration(st.DurationMS)*time.Millisecond))
	}
	if a := st.Approval; a != nil {
		parts = append(parts, approvalDetails(a))
	}
	if st.TaskState != "" {
		parts = append(parts, "task "+st.TaskState)
	}
	if st.PeerRun != "" {
		parts = append(parts, "run "+st.PeerRun)
	}
	if st.ToolResultErr {
		parts = append(parts, "tool returned an error")
	}
	if st.Error != "" {
		parts = append(parts, st.Error)
	}
	return oneLine(strings.Join(parts, ", "))
}

// approvalDetails describes the approval of a held tool call.
func approvalDetails(a *event.Approval) string {
	d := "approval " + a.ID + " " + strings.ToLower(a.State)
	if a.Reviewer != "" {
		d += " by " + a.Reviewer
	}
	return d + " after " + formatOffset(time.Duration(a.WaitMS)*time.Millisecond)
}

func runtimeDetails(st *event.Step) string {
	var parts []string
	if st.Kind == event.KindFileAccess && st.Operation != "" {
		parts = append(parts, strings.ToLower(st.Operation))
	}
	if p := st.Process; p != nil {
		if st.Kind != event.KindProcessExec {
			parts = append(parts, "by "+p.Binary)
		}
		if p.Container != "" {
			parts = append(parts, "container "+p.Container)
		}
		if p.PID != 0 {
			parts = append(parts, "pid "+strconv.FormatUint(uint64(p.PID), 10))
		}
		parts = append(parts, "uid "+strconv.FormatUint(uint64(p.UID), 10))
		if st.Kind == event.KindProcessExec && p.Parent != "" {
			parts = append(parts, "parent "+p.Parent)
		}
	}
	return oneLine(strings.Join(parts, ", "))
}

func newStopRunCommand(g *globals) *cobra.Command {
	var agent, reason string
	cmd := &cobra.Command{
		Use:   "stop RUN_ID",
		Short: "Stop a run",
		Long: `Stop a run by annotating its agent with stop.kap.dev/<run ID>. The sidecars of
the agent deny every further model call, tool call and egress connection of
the run within seconds; other runs of the agent continue.

Stopping requires patch on the agent.`,
		Example: `  kubectl kap runs stop run-7f3a9c2e1b4d6a80 --reason "refund loop under investigation"`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			runID := args[0]
			if msgs := validation.IsQualifiedName(kapv1alpha1.AnnotationStopRunPrefix + runID); len(msgs) > 0 {
				return fmt.Errorf("run ID %q cannot be stopped by annotation: %s", runID, strings.Join(msgs, "; "))
			}
			ctx := cmd.Context()
			s, err := g.connect()
			if err != nil {
				return err
			}
			if agent, err = s.resolveAgent(ctx, runID, agent); err != nil {
				return err
			}
			patch, _ := json.Marshal(map[string]any{"metadata": map[string]any{
				"annotations": map[string]string{kapv1alpha1.AnnotationStopRunPrefix + runID: reason},
			}})
			if err := s.patchAgent(ctx, agent, patch); err != nil {
				return err
			}
			fmt.Fprintf(g.out, "run %s of agent %s/%s stopped\n", runID, s.namespace, agent)
			return nil
		},
	}
	cmd.Flags().StringVar(&agent, "agent", "", "The agent of the run; looked up by run ID if not set.")
	cmd.Flags().StringVar(&reason, "reason", "stopped with kubectl kap", "The reason reported to the agent.")
	return cmd
}

// patchAgent applies a JSON merge patch to an agent.
func (s *session) patchAgent(ctx context.Context, name string, patch []byte) error {
	agent := &kapv1alpha1.Agent{}
	agent.Name, agent.Namespace = name, s.namespace
	return s.kube.Patch(ctx, agent, client.RawPatch(types.MergePatchType, patch))
}
