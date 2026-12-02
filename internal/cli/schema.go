package cli

import (
	"github.com/spf13/cobra"

	"github.com/oneroar/proteus/internal/schema"
	"github.com/oneroar/proteus/internal/stack"
)

func newSchemaCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "schema",
		Short: "Print the JSON Schema for " + stack.FileName,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := cmd.OutOrStdout().Write(schema.JSON())
			return err
		},
	}
}
