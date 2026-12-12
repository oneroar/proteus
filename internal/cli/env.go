package cli

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/secrets"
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
			"run from an IDE. Secrets missing from the shell and .proteus.env are fetched " +
			"from their source and saved there.",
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
			values, err := resolveSecrets(cmd.Context(), s, dir, slices.Sorted(maps.Keys(s.Secrets)))
			if err != nil {
				return err
			}
			res, err := plan.Resolve(p, plan.Inputs{Secrets: values, Environ: environMap()})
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

// resolveSecrets moves secrets an older proteus generated into .proteus.env,
// then resolves names, failing on any that have no value.
func resolveSecrets(ctx context.Context, s stack.Stack, dir state.Dir, names []string) (map[string]string, error) {
	r := secrets.ForStack(s, os.Environ())
	if _, err := secrets.MigrateLegacy(dir.LegacySecretsFile(), r.File); err != nil {
		return nil, err
	}
	res, err := r.Resolve(ctx, s.Secrets, names)
	if err != nil {
		return nil, err
	}
	return res.Values, res.Err()
}
