package cli

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

func newTreeCommand(g *globals) *cobra.Command {
	var agent, output string
	cmd := &cobra.Command{
		Use:   "tree RUN_ID",
		Short: "Show the runs of a chain of calls between agents",
		Long: `Show all runs that descend from the same root run through calls between
agents, across agents and namespaces, with their totals. RUN_ID can be any run
of the tree.

Listing the tree requires list on runs in all namespaces. Without it, only the
runs of the current namespace are shown.`,
		Example: `  kubectl kap runs tree run-7f3a9c2e1b4d6a80`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			s, err := g.connect()
			if err != nil {
				return err
			}
			if agent, err = s.resolveAgent(ctx, args[0], agent); err != nil {
				return err
			}
			run, err := s.runWithoutSteps(ctx, event.RunRef{Namespace: s.namespace, Agent: agent, Run: args[0]})
			if err != nil {
				return err
			}
			tree, err := s.runTree(ctx, run)
			if err != nil {
				return err
			}
			if output != "" {
				list := recordsv1alpha1.RunList{Items: tree.runs}
				list.APIVersion, list.Kind = recordsv1alpha1.GroupVersion.String(), "RunList"
				return printObject(g.out, output, list)
			}
			tree.print(g.out)
			return nil
		},
	}
	cmd.Flags().StringVar(&agent, "agent", "", "The agent of the run; looked up by run ID if not set.")
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output format: json or yaml, as a list of runs.")
	return cmd
}

// runTree is the set of readable runs that descend from a root run.
type runTree struct {
	root event.RunRef
	runs []recordsv1alpha1.Run
	// partial names the only namespace whose runs could be listed.
	partial string
}

func refOf(r *recordsv1alpha1.Run) event.RunRef {
	return event.RunRef{Namespace: r.Namespace, Agent: r.Agent, Run: r.Name}
}

func (s *session) runWithoutSteps(ctx context.Context, ref event.RunRef) (*recordsv1alpha1.Run, error) {
	run := &recordsv1alpha1.Run{}
	path := "/namespaces/" + url.PathEscape(ref.Namespace) + "/agents/" + url.PathEscape(ref.Agent) + "/runs/" + url.PathEscape(ref.Run)
	if err := s.get(ctx, path, url.Values{"limit": {"1"}}, run); err != nil {
		return nil, err
	}
	run.Steps = nil
	return run, nil
}

// runTree reads the runs of the tree that a run belongs to.
func (s *session) runTree(ctx context.Context, run *recordsv1alpha1.Run) (*runTree, error) {
	t := &runTree{root: refOf(run)}
	if run.Origin != nil {
		t.root = run.Origin.Root
	}
	if t.root == refOf(run) {
		t.runs = append(t.runs, *run)
	} else if root, err := s.runWithoutSteps(ctx, t.root); err == nil {
		t.runs = append(t.runs, *root)
	} else if !apierrors.IsForbidden(err) && !apierrors.IsNotFound(err) {
		return nil, err
	}
	query := url.Values{"fieldSelector": {strings.Join([]string{
		"origin.root.namespace=" + t.root.Namespace, "origin.root.agent=" + t.root.Agent, "origin.root.run=" + t.root.Run,
	}, ",")}}
	path := "/runs"
	for {
		var page recordsv1alpha1.RunList
		err := s.get(ctx, path, query, &page)
		if apierrors.IsForbidden(err) && t.partial == "" {
			t.partial = s.namespace
			path = "/namespaces/" + s.namespace + "/runs"
			continue
		}
		if err != nil {
			return nil, err
		}
		t.runs = append(t.runs, page.Items...)
		if page.Continue == "" {
			return t, nil
		}
		query.Set("continue", page.Continue)
	}
}

func (t *runTree) print(out io.Writer) {
	known := map[event.RunRef]*recordsv1alpha1.Run{}
	for i := range t.runs {
		known[refOf(&t.runs[i])] = &t.runs[i]
	}
	children := map[event.RunRef][]event.RunRef{}
	add := func(parent, child event.RunRef) {
		if !slices.Contains(children[parent], child) {
			children[parent] = append(children[parent], child)
		}
	}
	slices.SortStableFunc(t.runs, func(a, b recordsv1alpha1.Run) int { return a.StartedAt.Compare(b.StartedAt) })
	for i := range t.runs {
		r := &t.runs[i]
		if r.Origin == nil || refOf(r) == t.root {
			continue
		}
		parent := r.Origin.Parent
		add(parent, refOf(r))
		// A parent that cannot be read has an unknown place in the tree.
		if known[parent] == nil && parent != t.root {
			add(t.root, parent)
		}
	}

	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "AGENT\tRUN\tSTATUS\tSTEPS\tDENIALS\tTOKENS\tCOST\tDURATION")
	var total recordsv1alpha1.RunSummary
	seen := map[event.RunRef]bool{}
	var walk func(ref event.RunRef, prefix, branch string)
	walk = func(ref event.RunRef, prefix, branch string) {
		if seen[ref] {
			return
		}
		seen[ref] = true
		name := prefix + branch + ref.Namespace + "/" + ref.Agent
		if r := known[ref]; r != nil {
			s := r.Summary
			status, end := runStatus(r)
			tokens := s.InputTokens + s.OutputTokens
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%d\t%s\t%s\n", name, ref.Run, status, s.Steps, s.Denials, tokens,
				dollars(s.CostMicros), shortDuration(end.Sub(r.StartedAt)))
			total.Steps += s.Steps
			total.Denials += s.Denials
			total.InputTokens += tokens
			total.CostMicros += s.CostMicros
		} else {
			fmt.Fprintf(w, "%s\t%s\tNot readable\t-\t-\t-\t-\t-\n", name, ref.Run)
		}
		switch branch {
		case "├─ ":
			prefix += "│  "
		case "└─ ":
			prefix += "   "
		}
		for i, child := range children[ref] {
			if i == len(children[ref])-1 {
				walk(child, prefix, "└─ ")
			} else {
				walk(child, prefix, "├─ ")
			}
		}
	}
	walk(t.root, "", "")
	_ = w.Flush()
	fmt.Fprintf(out, "\nTotal: %s, %s, %s, %d tokens, %s\n", plural(int64(len(t.runs)), "run"), plural(total.Steps, "step"),
		plural(total.Denials, "denial"), total.InputTokens, dollars(total.CostMicros))
	if t.partial != "" {
		fmt.Fprintf(out, "Runs outside the %s namespace may be missing: you cannot list the runs of all namespaces.\n", t.partial)
	}
}
