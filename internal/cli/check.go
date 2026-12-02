package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/oneroar/proteus/internal/stack"
)

func newCheckCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Validate the stack file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			file, err := stackFile(cmd)
			if err != nil {
				return err
			}
			s, err := stack.Load(file)
			if asJSON {
				return checkReport(cmd, file, err)
			}
			var problems *stack.Errors
			if errors.As(err, &problems) {
				fmt.Fprintln(cmd.ErrOrStderr(), problems)
				return exitError{code: 1}
			}
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "ok: %s\n", s.File)
			return err
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}

// checkReport prints the JSON report for load's result; problems exit 1.
func checkReport(cmd *cobra.Command, file string, err error) error {
	view, ok := checkJSON(file, err)
	if !ok {
		return err
	}
	if werr := writeJSON(cmd.OutOrStdout(), view); werr != nil {
		return werr
	}
	if !view.OK {
		return exitError{code: 1}
	}
	return nil
}
