package cli

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
)

// maxHours is the longest period that is shown in hours by default.
const maxHours = 48 * time.Hour

func newActivityCommand(g *globals) *cobra.Command {
	o := &activityOptions{globals: g}
	cmd := &cobra.Command{
		Use:   "activity",
		Short: "Show runs, denied requests, tokens and cost over time",
		Long: `Show the activity of the agents of a namespace in each hour or day: the runs
that ended, requests, denied requests, tokens and the cost of model calls.
Intervals without activity are left out.

Activity is read from the records.kap.dev API, which requires list on
activityintervals in the namespace, or cluster-wide with --all-namespaces.`,
		Example: `  # The last 24 hours of a namespace
  kubectl kap activity -n team-a

  # What an agent cost on each of the last 30 days
  kubectl kap activity --agent triage --since 720h --time-zone Europe/Berlin`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return o.run(cmd.Context()) },
	}
	f := cmd.Flags()
	f.BoolVarP(&o.allNamespaces, "all-namespaces", "A", false, "Show the activity of each namespace.")
	f.StringVar(&o.agent, "agent", "", "Show only the activity of this agent.")
	f.DurationVar(&o.since, "since", 24*time.Hour, "Show the activity within this duration.")
	f.StringVar(&o.interval, "interval", "", "Length of the intervals: hour or day. By default, periods of more than two days are divided into days.")
	f.StringVar(&o.timeZone, "time-zone", "UTC", "Time zone in which days start, such as Europe/Berlin.")
	f.StringVarP(&o.output, "output", "o", "", "Output format: json or yaml. Prints a table by default.")
	return cmd
}

type activityOptions struct {
	*globals
	allNamespaces bool
	agent         string
	since         time.Duration
	interval      string
	timeZone      string
	output        string
}

func (o *activityOptions) run(ctx context.Context) error {
	interval := recordsv1beta1.IntervalHour
	switch strings.ToLower(o.interval) {
	case "hour":
	case "day":
		interval = recordsv1beta1.IntervalDay
	case "":
		if o.since > maxHours {
			interval = recordsv1beta1.IntervalDay
		}
	default:
		return fmt.Errorf("unknown interval %q: use hour or day", o.interval)
	}
	s, err := o.connect()
	if err != nil {
		return err
	}
	query := url.Values{"since": {o.since.String()}, "interval": {interval}, "timeZone": {o.timeZone}}
	if o.agent != "" {
		query.Set("labelSelector", recordsv1beta1.AgentLabel+"="+o.agent)
	}
	path := "/namespaces/" + s.namespace + "/activityintervals"
	if o.allNamespaces {
		path = "/activityintervals"
	}
	var list recordsv1beta1.ActivityIntervalList
	if err := s.get(ctx, path, query, &list); err != nil {
		return err
	}
	if o.output != "" {
		return printObject(o.out, o.output, list)
	}
	if len(list.Items) == 0 {
		if o.allNamespaces {
			fmt.Fprintln(o.out, "No activity recorded.")
		} else {
			fmt.Fprintf(o.out, "No activity recorded in %s namespace.\n", s.namespace)
		}
		return nil
	}
	printActivityTable(o.out, list.Items, o.allNamespaces, interval == recordsv1beta1.IntervalDay)
	return nil
}

func printActivityTable(out io.Writer, items []recordsv1beta1.ActivityInterval, withNamespace, daily bool) {
	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	column := ""
	if withNamespace {
		column = "NAMESPACE\t"
	}
	fmt.Fprintln(w, column+"START\tRUNS\tSTEPS\tDENIALS\tTOKENS\tCOST")
	layout := "2006-01-02 15:04 MST"
	if daily {
		layout = time.DateOnly
	}
	row := func(namespace, start string, a *recordsv1beta1.Activity) {
		if withNamespace {
			start = namespace + "\t" + start
		}
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t$%s\n", start, a.RunsEnded, a.Steps, a.Denials, a.InputTokens+a.OutputTokens, money.Micros(a.CostMicros))
	}
	var total recordsv1beta1.Activity
	for i := range items {
		a := &items[i].Activity
		row(items[i].Namespace, items[i].Start.Format(layout), a)
		total.RunsEnded += a.RunsEnded
		total.Steps += a.Steps
		total.Denials += a.Denials
		total.InputTokens += a.InputTokens
		total.OutputTokens += a.OutputTokens
		total.CostMicros += a.CostMicros
	}
	if len(items) > 1 {
		row("", "TOTAL", &total)
	}
	_ = w.Flush()
}
