package cli

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/util/duration"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
)

func newStepsCommand(g *globals) *cobra.Command {
	o := &listStepsOptions{globals: g}
	cmd := &cobra.Command{
		Use:     "steps",
		Aliases: []string{"step"},
		Short:   "List recorded steps",
		Long: `List the recorded steps of agents, most recent first: model calls, tool
calls, calls to other agents, egress connections, ends of runs, and the runtime
events observed in agent containers.

Steps are read from the records.kap.dev API, which requires list on steps in
the namespace, or cluster-wide with --all-namespaces. With --agent, get on
agents/steps for the agent suffices.`,
		Example: `  # Denied requests of the last hour
  kubectl kap steps --denied --since 1h

  # Programs executed in a pod of a service agent
  kubectl kap steps --agent triage --pod triage-7d9c5 --kind ProcessExec`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return o.run(cmd.Context()) },
	}
	f := cmd.Flags()
	f.BoolVarP(&o.allNamespaces, "all-namespaces", "A", false, "List the steps of all namespaces.")
	f.StringVar(&o.agent, "agent", "", "List only the steps of this agent.")
	f.StringVar(&o.runID, "run", "", "List only the steps of this run.")
	f.StringVar(&o.pod, "pod", "", "List only the steps of this pod.")
	f.StringVar(&o.kind, "kind", "", "List only steps of this kind, such as ToolCall or ProcessExec.")
	f.BoolVar(&o.denied, "denied", false, "List only denied requests.")
	f.StringVar(&o.since, "since", "", "List only steps within this duration, such as 1h, or since this RFC 3339 time.")
	f.IntVar(&o.limit, "limit", 50, "Maximum number of steps to list; 0 lists all.")
	f.StringVarP(&o.output, "output", "o", "", "Output format: json or yaml. Prints a table by default.")
	return cmd
}

type listStepsOptions struct {
	*globals
	allNamespaces bool
	agent         string
	runID         string
	pod           string
	kind          string
	denied        bool
	since         string
	limit         int
	output        string
	now           func() time.Time
}

func (o *listStepsOptions) run(ctx context.Context) error {
	if o.limit < 0 {
		return fmt.Errorf("--limit must not be negative")
	}
	s, err := o.connect()
	if err != nil {
		return err
	}
	query := url.Values{}
	path := "/namespaces/" + s.namespace + "/steps"
	switch {
	case o.allNamespaces:
		path = "/steps"
		if o.agent != "" {
			query.Set("labelSelector", recordsv1alpha1.AgentLabel+"="+o.agent)
		}
	case o.agent != "":
		path = "/namespaces/" + s.namespace + "/agents/" + url.PathEscape(o.agent) + "/steps"
	}
	var fields []string
	for _, f := range []struct{ name, value string }{
		{"step.runID", o.runID}, {"step.pod", o.pod}, {"step.kind", o.kind},
	} {
		if f.value != "" {
			fields = append(fields, f.name+"="+f.value)
		}
	}
	if o.denied {
		fields = append(fields, "step.decision.allowed=false")
	}
	if len(fields) > 0 {
		query.Set("fieldSelector", strings.Join(fields, ","))
	}
	if o.since != "" {
		query.Set("since", o.since)
	}
	all := recordsv1alpha1.StepList{Items: []recordsv1alpha1.Step{}}
	all.APIVersion, all.Kind = recordsv1alpha1.GroupVersion.String(), "StepList"
	for {
		pageSize := 500
		if o.limit > 0 {
			pageSize = min(pageSize, o.limit-len(all.Items))
		}
		query.Set("limit", strconv.Itoa(pageSize))
		var page recordsv1alpha1.StepList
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
			fmt.Fprintln(o.out, "No steps found.")
		} else {
			fmt.Fprintf(o.out, "No steps found in %s namespace.\n", s.namespace)
		}
		return nil
	}
	now := time.Now()
	if o.now != nil {
		now = o.now()
	}
	printStepTable(o.out, all.Items, o.allNamespaces, now)
	return nil
}

func printStepTable(out io.Writer, steps []recordsv1alpha1.Step, withNamespace bool, now time.Time) {
	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	header := "AGE\tAGENT\tKIND\tTARGET\tDECISION\tRUN"
	if withNamespace {
		header = "NAMESPACE\t" + header
	}
	fmt.Fprintln(w, header)
	for i := range steps {
		st := &steps[i].Step
		run := st.RunID
		if run == "" {
			run = "-"
		}
		row := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s", duration.HumanDuration(max(now.Sub(st.Time), 0)), st.Agent, st.Kind,
			stepTarget(st), stepDecision(st), run)
		if withNamespace {
			row = st.Namespace + "\t" + row
		}
		fmt.Fprintln(w, row)
	}
	_ = w.Flush()
}
