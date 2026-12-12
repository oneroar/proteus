package cli

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/oneroar/proteus/internal/secrets"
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
			var warnings []stack.Problem
			if err == nil {
				if warnings, err = checkWarnings(s); err != nil {
					return err
				}
			}
			if asJSON {
				return checkReport(cmd, file, err, warnings)
			}
			var problems *stack.Errors
			if errors.As(err, &problems) {
				fmt.Fprintln(cmd.ErrOrStderr(), problems)
				return exitError{code: 1}
			}
			if err != nil {
				return err
			}
			for _, w := range warnings {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", w)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "ok: %s\n", s.File)
			return err
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}

// checkReport prints the JSON report for load's result; problems exit 1.
func checkReport(cmd *cobra.Command, file string, err error, warnings []stack.Problem) error {
	view, ok := checkJSON(file, err, warnings)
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

// checkWarnings is the stack's lint findings plus every secret that is
// referenced, has no source and is set neither in the shell nor in
// .proteus.env, so `up` would fail on it.
func checkWarnings(s stack.Stack) ([]stack.Problem, error) {
	r := secrets.ForStack(s, os.Environ())
	var manual []string
	for _, name := range stack.ReferencedSecrets(s) {
		if spec, ok := s.Secrets[name]; ok && spec == (stack.SecretSpec{}) {
			manual = append(manual, name)
		}
	}
	known, err := r.Known(manual)
	if err != nil {
		return nil, err
	}
	warnings := stack.Lint(s)
	if secrets.Unignored(r.File) {
		warnings = append(warnings, stack.Problem{Path: secrets.FileName, Message: secrets.UnignoredWarning})
	}
	for _, name := range manual {
		if _, ok := known[name]; !ok {
			warnings = append(warnings, stack.Problem{Path: "secrets." + name, Message: "not set in the shell or " + r.File})
		}
	}
	return warnings, nil
}
