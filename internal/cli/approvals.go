package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/duration"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
)

func newApprovalsCommand(g *globals) *cobra.Command {
	o := &listApprovalsOptions{globals: g}
	cmd := &cobra.Command{
		Use:     "approvals",
		Aliases: []string{"approval"},
		Short:   "List and inspect tool calls held for approval",
		Long: `List the tool calls that RequireApproval rules hold, most recently held first.
By default only pending approvals are listed.

Approvals are read from the records.kap.dev API, which requires list on
approvals in the namespace, or cluster-wide with --all-namespaces.`,
		Example: `  # Approvals awaiting a decision in the current namespace
  kubectl kap approvals

  # Every approval of one agent, whatever its state
  kubectl kap approvals --agent support-assistant --state all`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return o.run(cmd.Context()) },
	}
	f := cmd.Flags()
	f.BoolVarP(&o.allNamespaces, "all-namespaces", "A", false, "List the approvals of all namespaces.")
	f.StringVar(&o.agent, "agent", "", "List only the approvals of this agent.")
	f.StringVar(&o.state, "state", string(recordsv1alpha1.ApprovalPending),
		"List only approvals in this state: Pending, Approved, Denied, Expired, Canceled, or all.")
	f.IntVar(&o.limit, "limit", 50, "Maximum number of approvals to list; 0 lists all.")
	f.StringVarP(&o.output, "output", "o", "", "Output format: json or yaml. Prints a table by default.")
	cmd.AddCommand(newShowApprovalCommand(g))
	return cmd
}

type listApprovalsOptions struct {
	*globals
	allNamespaces bool
	agent         string
	state         string
	limit         int
	output        string
	now           func() time.Time
}

func (o *listApprovalsOptions) run(ctx context.Context) error {
	if o.limit < 0 {
		return fmt.Errorf("--limit must not be negative")
	}
	query := url.Values{}
	switch state := recordsv1alpha1.ApprovalState(o.state); state {
	case "all", "":
	case recordsv1alpha1.ApprovalPending, recordsv1alpha1.ApprovalApproved, recordsv1alpha1.ApprovalDenied,
		recordsv1alpha1.ApprovalExpired, recordsv1alpha1.ApprovalCanceled:
		query.Set("fieldSelector", "status.state="+o.state)
	default:
		return fmt.Errorf("unknown state %q: use Pending, Approved, Denied, Expired, Canceled or all", o.state)
	}
	if o.agent != "" {
		query.Set("labelSelector", recordsv1alpha1.AgentLabel+"="+o.agent)
	}
	s, err := o.connect()
	if err != nil {
		return err
	}
	path := "/namespaces/" + s.namespace + "/approvals"
	if o.allNamespaces {
		path = "/approvals"
	}
	all := recordsv1alpha1.ApprovalList{Items: []recordsv1alpha1.Approval{}}
	all.APIVersion, all.Kind = recordsv1alpha1.GroupVersion.String(), "ApprovalList"
	for {
		pageSize := 500
		if o.limit > 0 {
			pageSize = min(pageSize, o.limit-len(all.Items))
		}
		query.Set("limit", strconv.Itoa(pageSize))
		var page recordsv1alpha1.ApprovalList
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
		what := "approvals"
		if o.state != "all" && o.state != "" {
			what = strings.ToLower(o.state) + " approvals"
		}
		if o.allNamespaces {
			fmt.Fprintf(o.out, "No %s found.\n", what)
		} else {
			fmt.Fprintf(o.out, "No %s found in %s namespace.\n", what, s.namespace)
		}
		return nil
	}
	now := time.Now()
	if o.now != nil {
		now = o.now()
	}
	printApprovalTable(o.out, all.Items, o.allNamespaces, now)
	return nil
}

func printApprovalTable(out io.Writer, items []recordsv1alpha1.Approval, withNamespace bool, now time.Time) {
	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	header := "NAME\tAGENT\tTOOL\tSTATE\tREVIEWER\tEXPIRES\tAGE"
	if withNamespace {
		header = "NAMESPACE\t" + header
	}
	fmt.Fprintln(w, header)
	for i := range items {
		ap := &items[i]
		row := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s\t%s", ap.Name, ap.Spec.Agent, oneLine(ap.Spec.ToolServer+"/"+ap.Spec.Tool),
			approvalState(ap), dash(ap.Status.Reviewer), approvalExpires(ap, now), duration.HumanDuration(now.Sub(ap.CreationTimestamp.Time)))
		if withNamespace {
			row = ap.Namespace + "\t" + row
		}
		fmt.Fprintln(w, row)
	}
	_ = w.Flush()
}

func approvalState(ap *recordsv1alpha1.Approval) string {
	if ap.Status.UsedAt != nil {
		return string(ap.Status.State) + " (used)"
	}
	return string(ap.Status.State)
}

// approvalExpires is the time left to decide a pending call or to execute an
// approved one.
func approvalExpires(ap *recordsv1alpha1.Approval, now time.Time) string {
	if ap.Status.UsedAt != nil || (ap.Status.State != recordsv1alpha1.ApprovalPending && ap.Status.State != recordsv1alpha1.ApprovalApproved) {
		return "-"
	}
	return duration.HumanDuration(max(ap.Status.ExpiresAt.Sub(now), 0))
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func newShowApprovalCommand(g *globals) *cobra.Command {
	var output string
	var now func() time.Time
	cmd := &cobra.Command{
		Use:   "show APPROVAL",
		Short: "Show a held tool call with its arguments and the rules that hold it",
		Example: `  kubectl kap approvals show 3f9c2a7b1e0d4c5a
  kubectl kap approvals show 3f9c2a7b1e0d4c5a -o yaml`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			var ap recordsv1alpha1.Approval
			if err := s.get(cmd.Context(), "/namespaces/"+s.namespace+"/approvals/"+args[0], nil, &ap); err != nil {
				return err
			}
			if output != "" {
				return printObject(g.out, output, ap)
			}
			t := time.Now()
			if now != nil {
				t = now()
			}
			printApproval(g.out, &ap, t)
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output format: json or yaml.")
	return cmd
}

func printApproval(out io.Writer, ap *recordsv1alpha1.Approval, now time.Time) {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "Approval:\t%s\n", ap.Name)
	fmt.Fprintf(w, "Agent:\t%s/%s\n", ap.Namespace, ap.Spec.Agent)
	if ap.Spec.Run != "" {
		fmt.Fprintf(w, "Run:\t%s\n", ap.Spec.Run)
	}
	if ap.Spec.User != nil {
		fmt.Fprintf(w, "User:\t%s\n", describeUser(ap.Spec.User))
	}
	fmt.Fprintf(w, "Tool:\t%s\n", oneLine(ap.Spec.ToolServer+"/"+ap.Spec.Tool))
	fmt.Fprintf(w, "State:\t%s\n", approvalState(ap))
	fmt.Fprintf(w, "Requested:\t%s (%s ago)\n", ap.CreationTimestamp.UTC().Format(time.RFC3339),
		duration.HumanDuration(now.Sub(ap.CreationTimestamp.Time)))
	switch ap.Status.State {
	case recordsv1alpha1.ApprovalPending:
		fmt.Fprintf(w, "Expires:\t%s (in %s)\n", ap.Status.ExpiresAt.UTC().Format(time.RFC3339), approvalExpires(ap, now))
	default:
		if ap.Status.DecidedAt != nil {
			fmt.Fprintf(w, "Decided:\t%s\n", ap.Status.DecidedAt.UTC().Format(time.RFC3339))
		}
		if ap.Status.Reviewer != "" {
			fmt.Fprintf(w, "Reviewer:\t%s\n", ap.Status.Reviewer)
		}
		if ap.Status.Reason != "" {
			fmt.Fprintf(w, "Reason:\t%s\n", ap.Status.Reason)
		}
		if ap.Status.UsedAt != nil {
			fmt.Fprintf(w, "Executed:\t%s\n", ap.Status.UsedAt.UTC().Format(time.RFC3339))
		}
	}
	_ = w.Flush()

	fmt.Fprintln(out, "\nRules:")
	for _, r := range ap.Spec.Rules {
		line := "  " + r.Policy + "/" + r.Rule
		if r.Message != "" {
			line += ": " + r.Message
		}
		fmt.Fprintln(out, line)
		if len(r.Reviewers) > 0 {
			names := make([]string, len(r.Reviewers))
			for i, rv := range r.Reviewers {
				names[i] = strings.ToLower(string(rv.Kind)) + " " + rv.Name
			}
			fmt.Fprintln(out, "    reviewers: "+strings.Join(names, ", "))
		}
	}

	fmt.Fprintln(out, "\nArguments:")
	switch {
	case ap.Spec.ArgumentsOmitted:
		fmt.Fprintln(out, "  (larger than 64 KiB; not recorded)")
	case len(ap.Spec.Arguments) == 0:
		fmt.Fprintln(out, "  (none)")
	default:
		var buf bytes.Buffer
		if json.Indent(&buf, ap.Spec.Arguments, "  ", "  ") != nil {
			buf.Reset()
			buf.Write(ap.Spec.Arguments)
		}
		fmt.Fprintln(out, "  "+buf.String())
	}
}

func newDecideCommand(g *globals, state recordsv1alpha1.ApprovalState) *cobra.Command {
	var reason, output string
	verb, past := "approve", "approved"
	short := "Approve a tool call held for approval"
	long := `Approve a held tool call. The agent's sidecar forwards the call to the tool
server, once, within the approval's timeout.`
	example := `  kubectl kap approve 3f9c2a7b1e0d4c5a --reason "verified with the customer"`
	if state == recordsv1alpha1.ApprovalDenied {
		verb, past = "deny", "denied"
		short = "Deny a tool call held for approval"
		long = `Deny a held tool call. The agent receives an error result with the reason, so
that its model can adapt instead of retrying.`
		example = `  kubectl kap deny 3f9c2a7b1e0d4c5a --reason "refunds of this order are disputed"`
	}
	cmd := &cobra.Command{
		Use:   verb + " APPROVAL",
		Short: short,
		Long: long + `

Deciding requires update on approvals/approval in the namespace and, if the
rules that hold the call list reviewers, membership in every such list.`,
		Example: example,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			ap, err := s.decideApproval(cmd.Context(), args[0], state, reason)
			if err != nil {
				return err
			}
			if output != "" {
				return printObject(g.out, output, ap)
			}
			fmt.Fprintf(g.out, "approval %s of %s/%s (tool call %s) %s\n", ap.Name, ap.Namespace, ap.Spec.Agent,
				oneLine(ap.Spec.ToolServer+"/"+ap.Spec.Tool), past)
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "The reason for the decision, recorded with the approval and reported to the agent.")
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output format of the decided approval: json or yaml.")
	return cmd
}

// decideApproval records a decision through the approval subresource.
func (s *session) decideApproval(ctx context.Context, name string, state recordsv1alpha1.ApprovalState, reason string) (*recordsv1alpha1.Approval, error) {
	body, err := json.Marshal(recordsv1alpha1.Approval{
		TypeMeta:   metav1.TypeMeta{Kind: "Approval", APIVersion: recordsv1alpha1.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: s.namespace},
		Status:     recordsv1alpha1.ApprovalStatus{State: state, Reason: reason},
	})
	if err != nil {
		return nil, err
	}
	res := s.records.Put().
		AbsPath("/apis/"+recordsv1alpha1.GroupVersion.String()+"/namespaces/"+s.namespace+"/approvals/"+name+"/approval").
		SetHeader("Content-Type", "application/json").Body(body).Do(ctx)
	if err := res.Error(); err != nil {
		return nil, err
	}
	raw, err := res.Raw()
	if err != nil {
		return nil, err
	}
	var ap recordsv1alpha1.Approval
	return &ap, json.Unmarshal(raw, &ap)
}
