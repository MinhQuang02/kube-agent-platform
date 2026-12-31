package cli

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/util/duration"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
)

func newAnomaliesCommand(g *globals) *cobra.Command {
	o := &listAnomaliesOptions{globals: g}
	cmd := &cobra.Command{
		Use:     "anomalies",
		Aliases: []string{"anomaly"},
		Short:   "List behavior that deviates from the agents' recent history",
		Long: `List detected anomalies, most recent first: the first use of a model, tool or
host, or the first execution of a program or access to a file, by an agent
(NewAccess), and runs whose cost, tokens, calls, denials or duration far exceed
those of the agent's recent runs (RunOutlier).

Anomalies are read from the records.kap.dev API, which requires list on
anomalies in the namespace, or cluster-wide with --all-namespaces.`,
		Example: `  # Anomalies of the last day in all namespaces
  kubectl kap anomalies -A --since 24h

  # Models, tools and hosts that an agent started to use
  kubectl kap anomalies --agent triage --type NewAccess`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return o.run(cmd.Context()) },
	}
	f := cmd.Flags()
	f.BoolVarP(&o.allNamespaces, "all-namespaces", "A", false, "List the anomalies of all namespaces.")
	f.StringVar(&o.agent, "agent", "", "List only the anomalies of this agent.")
	f.StringVar(&o.runID, "run", "", "List only the anomalies of this run.")
	f.StringVar(&o.kind, "type", "", "List only anomalies of this type: NewAccess or RunOutlier.")
	f.StringVar(&o.since, "since", "", "List only anomalies within this duration, such as 24h, or since this RFC 3339 time.")
	f.IntVar(&o.limit, "limit", 50, "Maximum number of anomalies to list; 0 lists all.")
	f.StringVarP(&o.output, "output", "o", "", "Output format: json or yaml. Prints a table by default.")
	return cmd
}

type listAnomaliesOptions struct {
	*globals
	allNamespaces bool
	agent         string
	runID         string
	kind          string
	since         string
	limit         int
	output        string
	now           func() time.Time
}

func (o *listAnomaliesOptions) run(ctx context.Context) error {
	if o.limit < 0 {
		return fmt.Errorf("--limit must not be negative")
	}
	query := url.Values{}
	if o.agent != "" {
		query.Set("labelSelector", recordsv1alpha1.AgentLabel+"="+o.agent)
	}
	selector := ""
	switch recordsv1alpha1.AnomalyType(o.kind) {
	case "":
	case recordsv1alpha1.AnomalyNewAccess, recordsv1alpha1.AnomalyRunOutlier:
		selector = "type=" + o.kind
	default:
		return fmt.Errorf("unknown type %q: use NewAccess or RunOutlier", o.kind)
	}
	if o.runID != "" {
		if selector != "" {
			selector += ","
		}
		selector += "run=" + o.runID
	}
	if selector != "" {
		query.Set("fieldSelector", selector)
	}
	if o.since != "" {
		query.Set("since", o.since)
	}
	s, err := o.connect()
	if err != nil {
		return err
	}
	path := "/namespaces/" + s.namespace + "/anomalies"
	if o.allNamespaces {
		path = "/anomalies"
	}
	all := recordsv1alpha1.AnomalyList{Items: []recordsv1alpha1.Anomaly{}}
	all.APIVersion, all.Kind = recordsv1alpha1.GroupVersion.String(), "AnomalyList"
	for {
		pageSize := 500
		if o.limit > 0 {
			pageSize = min(pageSize, o.limit-len(all.Items))
		}
		query.Set("limit", strconv.Itoa(pageSize))
		var page recordsv1alpha1.AnomalyList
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
			fmt.Fprintln(o.out, "No anomalies found.")
		} else {
			fmt.Fprintf(o.out, "No anomalies found in %s namespace.\n", s.namespace)
		}
		return nil
	}
	now := time.Now()
	if o.now != nil {
		now = o.now()
	}
	printAnomalyTable(o.out, all.Items, o.allNamespaces, now)
	return nil
}

func printAnomalyTable(out io.Writer, items []recordsv1alpha1.Anomaly, withNamespace bool, now time.Time) {
	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	header := "AGE\tAGENT\tTYPE\tRUN\tMESSAGE"
	if withNamespace {
		header = "NAMESPACE\t" + header
	}
	fmt.Fprintln(w, header)
	for i := range items {
		a := &items[i]
		row := fmt.Sprintf("%s\t%s\t%s\t%s\t%s", duration.HumanDuration(max(now.Sub(a.CreationTimestamp.Time), 0)), a.Agent, a.Type,
			dash(a.Run), oneLine(a.Message))
		if withNamespace {
			row = a.Namespace + "\t" + row
		}
		fmt.Fprintln(w, row)
	}
	_ = w.Flush()
}
