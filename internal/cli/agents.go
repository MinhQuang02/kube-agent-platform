package cli

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"
)

// newAgentCommands returns the commands that change the operational state of
// an agent.
func newAgentCommands(g *globals) []*cobra.Command {
	var quarantineReason string
	quarantine := agentCommand(g, "quarantine AGENT", "Block all network traffic of an agent",
		`Quarantine an agent: a NetworkPolicy blocks all traffic of its pods, which
keep running for investigation. The quarantine is independent of the sidecar.`,
		func() any {
			return map[string]any{"spec": map[string]any{"quarantine": map[string]string{"reason": quarantineReason}}}
		},
		"quarantined")
	quarantine.Flags().StringVar(&quarantineReason, "reason", "", "Why the agent is quarantined.")
	return []*cobra.Command{
		agentCommand(g, "suspend AGENT", "Suspend an agent",
			`Suspend an agent: managed workloads are scaled to zero, schedules are paused,
new tasks stay pending, and governed pods may not start new runs.`,
			func() any { return map[string]any{"spec": map[string]any{"suspend": true}} }, "suspended"),
		agentCommand(g, "resume AGENT", "Resume a suspended agent", "Resume a suspended agent.",
			func() any { return map[string]any{"spec": map[string]any{"suspend": nil}} }, "resumed"),
		quarantine,
		agentCommand(g, "release AGENT", "Release an agent from quarantine", "Release an agent from quarantine.",
			func() any { return map[string]any{"spec": map[string]any{"quarantine": nil}} }, "released from quarantine"),
	}
}

func agentCommand(g *globals, use, short, long string, patch func() any, done string) *cobra.Command {
	return &cobra.Command{
		Use:   use,
		Short: short,
		Long:  long + "\n\nThis requires patch on the agent.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			data, err := json.Marshal(patch())
			if err != nil {
				return err
			}
			if err := s.patchAgent(cmd.Context(), args[0], data); err != nil {
				return err
			}
			fmt.Fprintf(g.out, "agent %s/%s %s\n", s.namespace, args[0], done)
			return nil
		},
	}
}
