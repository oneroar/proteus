// Package cli wires the proteus commands; it stays thin and delegates to library packages.
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
)

// NewRoot builds the root command writing to out and errOut. Usage and error
// printing are silenced so Execute owns the error format.
func NewRoot(out, errOut io.Writer) *cobra.Command {
	root := &cobra.Command{
		Use:           "proteus",
		Short:         "Run a local dev stack of host services and Docker infra, with optional API mocks",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(out)
	root.SetErr(errOut)
	root.PersistentFlags().String("stack", "", "path to the stack file (default: proteus.stack.toml found by walking up)")
	root.AddCommand(
		newUpCmd(), newDownCmd(), newStatusCmd(), newLogsCmd(), newRestartCmd(),
		newEnvCmd(), newPlanCmd(), newCheckCmd(), newInitCmd(), newSchemaCmd(), newAgentGuideCmd(), newVersionCmd(),
	)
	return root
}

// Execute runs the CLI against the process arguments and returns the exit code.
func Execute() int {
	if err := NewRoot(os.Stdout, os.Stderr).Execute(); err != nil {
		var exit exitError
		if errors.As(err, &exit) {
			return exit.code
		}
		fmt.Fprintf(os.Stderr, "error: %s\n", err)
		return 1
	}
	return 0
}
