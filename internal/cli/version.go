package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

// Version is the release version, stamped at build time with
// -ldflags "-X github.com/oneroar/proteus/internal/cli.Version=...".
var Version = "dev"

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the proteus version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "proteus %s\n", Version)
			return err
		},
	}
}
