package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/stack"
	"github.com/oneroar/proteus/internal/state"
)

func newEnvCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "env <service>",
		Short: "Print the environment the stack gives a service, as export lines",
		Long: "Print the environment the stack gives a service, as export lines. " +
			"With the stack up it resolves against that run; otherwise the default " +
			"selection is used and the service is treated as external, so it can be " +
			"run from an IDE. Secrets are generated if missing.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadStack(cmd)
			if err != nil {
				return err
			}
			dir := state.For(s)
			name := args[0]

			p, err := envPlan(s, dir, name)
			if err != nil {
				return err
			}
			secrets, err := dir.Secrets(s.Secrets)
			if err != nil {
				return err
			}
			res, err := plan.Resolve(p, plan.Inputs{Secrets: secrets, Environ: environMap()})
			if err != nil {
				return err
			}
			for _, svc := range res.Services {
				if svc.Name == name {
					for _, k := range sortedKeys(svc.Env) {
						fmt.Fprintf(cmd.OutOrStdout(), "export %s=%s\n", k, shellQuote(svc.Env[k]))
					}
				}
			}
			return nil
		},
	}
}

// envPlan selects what `up` runs: the live run's selection when a stack is up,
// otherwise the default one. The service is made external unless the live run
// already includes it.
func envPlan(s stack.Stack, dir state.Dir, name string) (plan.Plan, error) {
	if rec, ok, _ := dir.ReadRunning(); ok && state.Alive(rec.PID) {
		selectRecorded := plan.Select
		if rec.ServiceArgs {
			selectRecorded = plan.SelectServices
		}
		p, err := selectRecorded(s, rec.Args, rec.External)
		if err != nil || p.States[name] != plan.Absent {
			return p, err
		}
		return selectRecorded(s, rec.Args, withService(rec.External, name))
	}
	return plan.Select(s, nil, []string{name})
}

// withService returns external plus name; the service is treated as external
// because it is being run outside the stack, from an IDE or a shell.
func withService(external []string, name string) []string {
	return append(append([]string(nil), external...), name)
}

func shellQuote(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}
