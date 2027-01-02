// Package cli implements the kubectl plugin of the Kube Agent Platform.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/version"
)

// errSilent reports a failure whose details were already printed.
var errSilent = errors.New("failed")

// Execute runs the plugin with the arguments and returns the exit code.
func Execute(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	cmd := NewCommand(stdout, stderr)
	cmd.SetArgs(args)
	if err := cmd.ExecuteContext(ctx); err != nil {
		if !errors.Is(err, errSilent) {
			fmt.Fprintln(textWriter{stderr}, "Error:", err)
		}
		return 1
	}
	return 0
}

// globals holds the connection flags shared by all commands, which follow
// kubectl's.
type globals struct {
	kubeconfig        string
	context           string
	namespace         string
	platformNamespace string
	out               io.Writer
}

// session holds the clients of a command.
type session struct {
	namespace string
	records   rest.Interface
	kube      client.Client
}

// NewCommand returns the root command of the plugin.
func NewCommand(stdout, stderr io.Writer) *cobra.Command {
	g := &globals{out: textWriter{stdout}}
	root := &cobra.Command{
		Use:   "kubectl-kap",
		Short: "Operate agents governed by the Kube Agent Platform",
		Long: `kubectl kap inspects and controls the agents that the Kube Agent Platform governs:
it lists recorded runs and their steps, shows activity and cost over time,
stops runs, decides tool calls held for approval, tests policies against past
requests, controls the rollout of new revisions, suspends and quarantines
agents, and exports and verifies audit chains.`,
		Annotations:   map[string]string{cobra.CommandDisplayNameAnnotation: "kubectl kap"},
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	f := root.PersistentFlags()
	f.StringVar(&g.kubeconfig, "kubeconfig", "", "Path to the kubeconfig file.")
	f.StringVar(&g.context, "context", "", "The kubeconfig context to use.")
	f.StringVarP(&g.namespace, "namespace", "n", "", "The namespace of the agents.")
	f.StringVar(&g.platformNamespace, "platform-namespace", "kap-system", "The namespace in which the platform is installed.")

	root.AddCommand(newRunsCommand(g), newStepsCommand(g), newAuditCommand(g), newActivityCommand(g), newAnomaliesCommand(g), newApprovalsCommand(g), newRolloutCommand(g), newPolicyCommand(g),
		newDecideCommand(g, recordsv1beta1.ApprovalApproved), newDecideCommand(g, recordsv1beta1.ApprovalDenied))
	root.AddCommand(newAgentCommands(g)...)
	root.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print the version of the plugin",
		Args:  cobra.NoArgs,
		Run: func(*cobra.Command, []string) {
			fmt.Fprintln(stdout, "kubectl-kap", version.String())
		},
	})
	return root
}

// connect builds the clients from the kubeconfig.
func (g *globals) connect() (*session, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = g.kubeconfig
	overrides := &clientcmd.ConfigOverrides{CurrentContext: g.context}
	if g.namespace != "" {
		overrides.Context.Namespace = g.namespace
	}
	loader := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides)
	cfg, err := loader.ClientConfig()
	if err != nil {
		return nil, err
	}
	ns, _, err := loader.Namespace()
	if err != nil {
		return nil, err
	}
	cfg.UserAgent = "kubectl-kap/" + version.Version
	// The API server limits its clients itself. The limiter of the client fails requests
	// that it would delay beyond the deadline of a command, with an error of its own.
	cfg.QPS = -1

	recordsCfg := rest.CopyConfig(cfg)
	recordsCfg.APIPath = "/apis"
	recordsCfg.GroupVersion = &recordsv1beta1.GroupVersion
	recordsCfg.NegotiatedSerializer = clientgoscheme.Codecs.WithoutConversion()
	records, err := rest.RESTClientFor(recordsCfg)
	if err != nil {
		return nil, err
	}

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, err
	}
	if err := kapv1beta1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	// A static mapping of the few kinds the plugin uses avoids discovering
	// every API of the cluster on each invocation.
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(kapv1beta1.GroupVersion.WithKind("Agent"), meta.RESTScopeNamespace)
	mapper.Add(kapv1beta1.GroupVersion.WithKind("AgentRevision"), meta.RESTScopeNamespace)
	mapper.Add(kapv1beta1.GroupVersion.WithKind("AgentPolicy"), meta.RESTScopeNamespace)
	mapper.Add(corev1.SchemeGroupVersion.WithKind("ConfigMap"), meta.RESTScopeNamespace)
	kube, err := client.New(cfg, client.Options{Scheme: scheme, Mapper: mapper})
	if err != nil {
		return nil, err
	}
	return &session{namespace: ns, records: records, kube: kube}, nil
}

// get reads a records API resource into v.
func (s *session) get(ctx context.Context, path string, query url.Values, v any) error {
	req := s.records.Get().AbsPath("/apis/" + recordsv1beta1.GroupVersion.String() + path)
	for key, values := range query {
		for _, value := range values {
			req = req.Param(key, value)
		}
	}
	res := req.Do(ctx)
	// Error, unlike the error of Raw, carries the message of a Status
	// response.
	if err := res.Error(); err != nil {
		return err
	}
	raw, err := res.Raw()
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

// printObject prints v in the output format, json or yaml.
func printObject(w io.Writer, format string, v any) error {
	w = machineWriter(w)
	switch format {
	case "json":
		enc := json.NewEncoder(w)
		enc.SetIndent("", "    ")
		return enc.Encode(v)
	case "yaml":
		out, err := yaml.Marshal(v)
		if err != nil {
			return err
		}
		_, err = w.Write(out)
		return err
	default:
		return fmt.Errorf("unsupported output format %q: use json or yaml", format)
	}
}
