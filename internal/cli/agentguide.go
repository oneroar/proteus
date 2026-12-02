package cli

import (
	_ "embed"

	"github.com/spf13/cobra"
)

// agentGuide is the guide for AI agents writing stack files. docs/agents.md
// and skills/proteus-stack/SKILL.md carry the same text; `make guide` syncs
// them and a test keeps them equal.
//
//go:embed guide/agents.md
var agentGuide string

func newAgentGuideCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "agent-guide",
		Short: "Print the guide for AI agents writing a stack file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := cmd.OutOrStdout().Write([]byte(agentGuide))
			return err
		},
	}
}
