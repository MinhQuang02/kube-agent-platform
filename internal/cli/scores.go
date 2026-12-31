package cli

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
)

func newScoreRunCommand(g *globals) *cobra.Command {
	var comment string
	cmd := &cobra.Command{
		Use:   "score RUN_ID NAME=VALUE...",
		Short: "Record evaluation scores of a run",
		Long: `Record how well a run went in one or more respects. A value is between 0, the
worst, and 1, the best. Recording a score again replaces it.

Scoring a run requires create on runs/scores. The service account of an agent
cannot score the runs of the agent.`,
		Example: `  kubectl kap runs score run-7f3a9c2e1b4d6a80 helpfulness=0.8 accuracy=1

  kubectl kap runs score run-7f3a9c2e1b4d6a80 accuracy=0 --comment "closed the wrong ticket"`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			scores := make([]recordsv1alpha1.RunScore, 0, len(args)-1)
			for _, arg := range args[1:] {
				name, text, ok := strings.Cut(arg, "=")
				value, err := strconv.ParseFloat(text, 64)
				if !ok || name == "" || err != nil || !(value >= 0 && value <= 1) {
					return fmt.Errorf("invalid score %q: use NAME=VALUE with a value between 0 and 1", arg)
				}
				scores = append(scores, recordsv1alpha1.RunScore{
					TypeMeta: metav1.TypeMeta{Kind: "RunScore", APIVersion: recordsv1alpha1.GroupVersion.String()},
					Name:     name, Value: value, Comment: comment,
				})
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			for i := range scores {
				body, err := json.Marshal(scores[i])
				if err != nil {
					return err
				}
				res := s.records.Post().
					AbsPath("/apis/"+recordsv1alpha1.GroupVersion.String()+"/namespaces/"+s.namespace+"/runs/"+args[0]+"/scores").
					SetHeader("Content-Type", "application/json").Body(body).Do(cmd.Context())
				if err := res.Error(); err != nil {
					return err
				}
				fmt.Fprintf(g.out, "run %s scored %s for %s\n", args[0], formatScore(scores[i].Value), scores[i].Name)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&comment, "comment", "", "Explanation recorded with the scores.")
	return cmd
}

func formatScore(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func printScores(w *tabwriter.Writer, scores []recordsv1alpha1.RunScore) {
	fmt.Fprintln(w, "SCORE\tVALUE\tSCORER\tCOMMENT")
	for i := range scores {
		s := &scores[i]
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", oneLine(s.Name), formatScore(s.Value), dash(oneLine(s.Scorer)), dash(oneLine(s.Comment)))
	}
}
