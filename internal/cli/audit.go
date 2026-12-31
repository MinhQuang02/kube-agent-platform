package cli

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
)

func newAuditCommand(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Export and verify the audit chains of agents",
		Long: `Every recorded step of an agent is linked into the agent's hash chain, whose
head the platform signs periodically. An exported chain can be verified
independently of the platform, which detects modified, deleted, inserted or
reordered steps.

Exporting requires get on agents/audit in the records.kap.dev group.`,
	}
	cmd.AddCommand(newAuditExportCommand(g), newAuditVerifyCommand(g))
	return cmd
}

// fetchChain exports an agent's whole audit chain, following its pages.
func (s *session) fetchChain(ctx context.Context, agent string) (*recordsv1alpha1.AuditChain, error) {
	var chain *recordsv1alpha1.AuditChain
	query := url.Values{}
	for {
		var page recordsv1alpha1.AuditChain
		if err := s.get(ctx, "/namespaces/"+s.namespace+"/agents/"+agent+"/audit", query, &page); err != nil {
			return nil, err
		}
		if chain == nil {
			chain = &page
		} else {
			chain.Records = append(chain.Records, page.Records...)
		}
		if page.Next == 0 {
			chain.Next = 0
			return chain, nil
		}
		query.Set("from", strconv.FormatInt(page.Next, 10))
	}
}

func newAuditExportCommand(g *globals) *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "export AGENT",
		Short: "Export the audit chain of an agent",
		Long: `Export the audit chain of an agent, with the recorded steps and the signed
checkpoints, as JSON for archiving or for verification elsewhere.`,
		Example: `  kubectl kap audit export triage -f triage-audit.json`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			chain, err := s.fetchChain(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			out := g.out
			if file != "" {
				f, err := os.Create(file)
				if err != nil {
					return err
				}
				defer f.Close()
				out = f
			}
			if err := printObject(out, "json", chain); err != nil {
				return err
			}
			if file != "" {
				fmt.Fprintf(g.out, "exported %d records of %s/%s to %s\n", len(chain.Records), s.namespace, args[0], file)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Write the export to this file instead of the standard output.")
	return cmd
}

func newAuditVerifyCommand(g *globals) *cobra.Command {
	var file, keysFile, output string
	cmd := &cobra.Command{
		Use:   "verify [AGENT]",
		Short: "Verify the audit chain of an agent",
		Long: `Verify the audit chain of an agent, read from the cluster or from an export.

Verification recomputes the hash of every record from its step, checks that
the records are contiguous and linked, and checks the signatures of the
checkpoints with the public keys that the platform publishes in the
kap-audit-public-keys ConfigMap, or with the keys in --keys. It fails if the
chain was altered. Records after the latest checkpoint are linked to it but not
attested yet; the report counts them.`,
		Example: `  # Verify the chain of an agent in the cluster
  kubectl kap audit verify triage

  # Verify an export with keys kept outside the cluster
  kubectl kap audit verify -f triage-audit.json --keys audit-keys.pem`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if (len(args) == 0) == (file == "") {
				return fmt.Errorf("name an agent or an export with --file")
			}
			ctx := cmd.Context()
			var s *session
			if len(args) == 1 || keysFile == "" {
				var err error
				if s, err = g.connect(); err != nil {
					return err
				}
			}
			chain := &recordsv1alpha1.AuditChain{}
			if file != "" {
				data, err := os.ReadFile(file)
				if err != nil {
					return err
				}
				if err := json.Unmarshal(data, chain); err != nil {
					return fmt.Errorf("reading %s: %w", file, err)
				}
			} else {
				var err error
				if chain, err = s.fetchChain(ctx, args[0]); err != nil {
					return err
				}
			}
			keys, err := g.loadKeys(ctx, s, keysFile)
			if err != nil {
				return err
			}
			report := audit.Verify(chain.Records, chain.Checkpoints, audit.VerifyOptions{
				Namespace: chain.Namespace, Agent: chain.Name, Keys: keys, RetainedSince: chain.RetainedSince,
			})
			if output != "" {
				if err := printObject(g.out, output, report); err != nil {
					return err
				}
			} else {
				printReport(g.out, report)
			}
			if !report.OK() {
				return errSilent
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Verify an export instead of reading the chain from the cluster.")
	cmd.Flags().StringVar(&keysFile, "keys", "", "A file of PEM-encoded Ed25519 public keys to trust instead of the published keys.")
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output format of the report: json or yaml.")
	return cmd
}

// loadKeys returns the trusted public keys: those in keysFile, or those
// published in the cluster.
func (g *globals) loadKeys(ctx context.Context, s *session, keysFile string) (map[string]ed25519.PublicKey, error) {
	if keysFile != "" {
		data, err := os.ReadFile(keysFile)
		if err != nil {
			return nil, err
		}
		return parsePublicKeys(data)
	}
	cm := &corev1.ConfigMap{}
	key := client.ObjectKey{Namespace: g.platformNamespace, Name: certs.AuditPublicKeysConfigMapName}
	if err := s.kube.Get(ctx, key, cm); err != nil {
		return nil, fmt.Errorf("reading the published audit keys: %w", err)
	}
	return certs.ParseAuditPublicKeys(cm.Data)
}

// parsePublicKeys parses every PEM-encoded Ed25519 public key in data.
func parsePublicKeys(data []byte) (map[string]ed25519.PublicKey, error) {
	keys := map[string]ed25519.PublicKey{}
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			break
		}
		parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parsing a public key: %w", err)
		}
		pub, ok := parsed.(ed25519.PublicKey)
		if !ok {
			return nil, fmt.Errorf("a public key is a %T, not an Ed25519 key", parsed)
		}
		keys[audit.KeyID(pub)] = pub
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("no PEM-encoded public keys found")
	}
	return keys, nil
}

func printReport(out io.Writer, r *audit.Report) {
	result := "verified"
	switch {
	case !r.OK():
		result = "FAILED"
	case r.Records == 0:
		result = "nothing to verify"
	}
	fmt.Fprintf(out, "Audit chain of %s/%s: %s\n\n", r.Namespace, r.Agent, result)
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if r.Records == 0 {
		fmt.Fprintf(w, "Records:\tnone\n")
	} else {
		fmt.Fprintf(w, "Records:\t%d to %d (%d records)\n", r.FirstSeq, r.LastSeq, r.Records)
	}
	if r.PrunedData > 0 {
		fmt.Fprintf(w, "Pruned steps:\t%d records whose steps were removed by the retention policy\n", r.PrunedData)
	}
	if r.Checkpoints == 0 {
		fmt.Fprintf(w, "Checkpoints:\tnone\n")
	} else {
		fmt.Fprintf(w, "Checkpoints:\t%d valid, the latest attests record %d at %s\n",
			r.Checkpoints, r.AttestedSeq, r.LastCheckpoint.UTC().Format(time.RFC3339))
	}
	if n := r.LastSeq - r.AttestedSeq; n > 0 {
		fmt.Fprintf(w, "Not attested yet:\t%d of the latest records\n", n)
	}
	_ = w.Flush()
	if len(r.Problems) > 0 {
		fmt.Fprintf(out, "\nProblems:\n  - %s\n", strings.Join(r.Problems, "\n  - "))
	}
}
