package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/duration"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
)

func newPolicyCommand(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "policy",
		Aliases: []string{"policies"},
		Short:   "Test policies",
	}
	cmd.AddCommand(newSimulatePolicyCommand(g))
	return cmd
}

func newSimulatePolicyCommand(g *globals) *cobra.Command {
	o := &simulateOptions{globals: g}
	cmd := &cobra.Command{
		Use:   "simulate [POLICY]",
		Short: "Show what a policy would have changed for past requests",
		Long: `Evaluate an AgentPolicy against the recorded requests of the agents that it
selects, and show those that it would have denied, held for approval or allowed
in contrast to what happened. Nothing is changed.

The policy is read from a file, or from the cluster if no file is given. It is
evaluated as if it were enforced, in place of the policy with the same name and
in addition to all others.

Conditions that refer to arguments of tool calls or messages to agents can be
evaluated only for requests that were recorded with payload capture. Requests
whose outcome depends on a value that was not recorded are undetermined.

Requires create on policysimulations and list on steps in records.kap.dev.`,
		Example: `  # What a changed policy would have done in the last week
  kubectl kap policy simulate -f guardrails.yaml --since 168h

  # Whether a policy in dry-run mode can be enforced
  kubectl kap policy simulate refund-limits -n shop`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				o.name = args[0]
			}
			if o.name == "" && o.file == "" {
				return errors.New("name a policy of the cluster, or a file with --filename")
			}
			o.in = cmd.InOrStdin()
			return o.run(cmd.Context())
		},
	}
	f := cmd.Flags()
	f.StringVarP(&o.file, "filename", "f", "", "File that contains the policy, or - for the standard input. If it has several, name one.")
	f.StringVar(&o.agent, "agent", "", "Evaluate only the requests of this agent.")
	f.DurationVar(&o.since, "since", 24*time.Hour, "Evaluate the requests within this duration.")
	f.StringVarP(&o.output, "output", "o", "", "Output format: json or yaml. Prints a summary by default.")
	return cmd
}

type simulateOptions struct {
	*globals
	in     io.Reader
	name   string
	file   string
	agent  string
	since  time.Duration
	output string
}

func (o *simulateOptions) run(ctx context.Context) error {
	if o.since <= 0 {
		return errors.New("--since must be positive")
	}
	policy := &kapv1beta1.AgentPolicy{}
	if o.file != "" {
		var err error
		if policy, err = o.readPolicy(); err != nil {
			return err
		}
		switch {
		case o.namespace == "":
			o.namespace = policy.Namespace
		case policy.Namespace != "" && policy.Namespace != o.namespace:
			return fmt.Errorf("the namespace of the policy is %s, not %s", policy.Namespace, o.namespace)
		}
	}
	s, err := o.connect()
	if err != nil {
		return err
	}
	if o.file == "" {
		if err := s.kube.Get(ctx, types.NamespacedName{Namespace: s.namespace, Name: o.name}, policy); err != nil {
			return err
		}
	}

	sim := recordsv1beta1.PolicySimulation{
		TypeMeta:   metav1.TypeMeta{Kind: "PolicySimulation", APIVersion: recordsv1beta1.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{Namespace: s.namespace},
		Spec: recordsv1beta1.PolicySimulationSpec{PolicyName: policy.Name, Policy: policy.Spec, Agent: o.agent,
			Period: &metav1.Duration{Duration: o.since}},
	}
	body, err := json.Marshal(sim)
	if err != nil {
		return err
	}
	res := s.records.Post().
		AbsPath("/apis/"+recordsv1beta1.GroupVersion.String()+"/namespaces/"+s.namespace+"/policysimulations").
		SetHeader("Content-Type", "application/json").Body(body).Do(ctx)
	if err := res.Error(); err != nil {
		return err
	}
	raw, err := res.Raw()
	if err != nil {
		return err
	}
	var result recordsv1beta1.PolicySimulation
	if err := json.Unmarshal(raw, &result); err != nil {
		return err
	}
	if o.output != "" {
		return printObject(o.out, o.output, result)
	}
	if result.Status == nil {
		return errors.New("the server returned no result")
	}
	printSimulation(o.out, &result)
	return nil
}

// readPolicy returns the policy in the file. Other objects in it are skipped.
func (o *simulateOptions) readPolicy() (*kapv1beta1.AgentPolicy, error) {
	in, source := o.in, "the standard input"
	if o.file != "-" {
		f, err := os.Open(o.file)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		in, source = f, o.file
	}
	var found []*kapv1beta1.AgentPolicy
	docs := utilyaml.NewYAMLReader(bufio.NewReader(in))
	for {
		doc, err := docs.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		var meta metav1.PartialObjectMetadata
		if err := yaml.Unmarshal(doc, &meta); err != nil {
			return nil, fmt.Errorf("%s: %w", source, err)
		}
		if gvk := schema.FromAPIVersionAndKind(meta.APIVersion, meta.Kind); gvk.Kind != "AgentPolicy" || gvk.Group != kapv1beta1.GroupVersion.Group {
			continue
		}
		if o.name != "" && meta.Name != o.name {
			continue
		}
		p := &kapv1beta1.AgentPolicy{}
		// A misspelled field would otherwise make a rule match more than it says.
		if err := yaml.UnmarshalStrict(doc, p); err != nil {
			return nil, fmt.Errorf("%s: AgentPolicy %s: %w", source, meta.Name, err)
		}
		found = append(found, p)
	}
	switch {
	case len(found) == 1:
		return found[0], nil
	case len(found) > 1:
		names := make([]string, 0, len(found))
		for _, p := range found {
			names = append(names, p.Name)
		}
		return nil, fmt.Errorf("%s has several policies, name one of them: %s", source, strings.Join(names, ", "))
	case o.name != "":
		return nil, fmt.Errorf("%s has no AgentPolicy named %s", source, o.name)
	default:
		return nil, fmt.Errorf("%s has no AgentPolicy", source)
	}
}

func printSimulation(out io.Writer, sim *recordsv1beta1.PolicySimulation) {
	st := sim.Status
	const layout = "2006-01-02 15:04 MST"
	if len(st.Agents) == 0 {
		fmt.Fprintf(out, "The policy selects no agent in %s namespace.\n", sim.Namespace)
		return
	}
	fmt.Fprintf(out, "Evaluated %s of %s, from %s to %s.\n", plural(st.Evaluated, "request"), plural(int64(len(st.Agents)), "agent"),
		st.From.UTC().Format(layout), st.To.UTC().Format(layout))
	if st.Truncated {
		fmt.Fprintln(out, "Earlier requests were left out because there are too many; select a single agent to go back further.")
	}
	if st.Evaluated == 0 {
		return
	}
	fmt.Fprintln(out)
	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	for _, line := range []struct {
		count int64
		text  string
	}{
		{st.Denied, "would have been denied"},
		{st.Held, "would have been held for approval"},
		{st.Allowed, "were denied or held, and would have been allowed"},
		{st.Undetermined, "depend on values that were not recorded"},
		{st.Evaluated - st.Denied - st.Held - st.Allowed - st.Undetermined, "would have had the same outcome"},
	} {
		fmt.Fprintf(w, "  %d\t%s\n", line.count, line.text)
	}
	_ = w.Flush()

	fmt.Fprintln(out)
	w = tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "RULE\tACTION\tMATCHED\tFAILED\tUNDETERMINED")
	for _, r := range st.Rules {
		fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%d\n", r.Name, r.Action, r.Matched, r.Failed, r.Undetermined)
	}
	_ = w.Flush()

	agents := slices.DeleteFunc(slices.Clone(st.Agents), func(a recordsv1beta1.SimulatedAgent) bool { return a.Evaluated == 0 })
	if len(agents) > 1 {
		fmt.Fprintln(out)
		w = tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "AGENT\tREQUESTS\tDENIED\tHELD\tALLOWED\tUNDETERMINED")
		for _, a := range agents {
			fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\n", a.Name, a.Evaluated, a.Denied, a.Held, a.Allowed, a.Undetermined)
		}
		_ = w.Flush()
	}

	if len(st.Examples) > 0 {
		fmt.Fprintln(out, "\nLatest requests of each outcome:")
		w = tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "OUTCOME\tAGE\tAGENT\tRUN\tKIND\tTARGET\tRULE")
		for i := range st.Examples {
			e := &st.Examples[i]
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", e.Outcome, duration.HumanDuration(max(st.To.Sub(e.Time), 0)), e.Agent,
				dash(oneLine(e.RunID)), e.Kind, dash(oneLine(e.Target)), dash(e.Rule))
		}
		_ = w.Flush()
	}
}
