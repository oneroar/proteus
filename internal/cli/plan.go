package cli

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/oneroar/proteus/internal/plan"
)

// secretMask stands in for every secret value in a plan, so the plan can be
// shown, and shared, without reading or generating real secrets.
const secretMask = "***"

func newPlanCmd() *cobra.Command {
	var external []string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "plan [profile|service...]",
		Short: "Show what `up` would start, without starting anything",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadStack(cmd)
			if err != nil {
				return err
			}
			p, err := plan.Select(s, args, external)
			if err != nil {
				return err
			}
			masked := make(map[string]string, len(s.Secrets))
			for name := range s.Secrets {
				masked[name] = secretMask
			}
			res, err := plan.Resolve(p, plan.Inputs{Secrets: masked, Environ: environMap()})
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), planJSON(p, res))
			}
			writePlan(cmd.OutOrStdout(), p, res)
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&external, "external", nil, "a service you run yourself (repeatable)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the plan as JSON")
	return cmd
}

func writePlan(w io.Writer, p plan.Plan, res plan.Resolution) {
	var started, external, absent []string
	for _, name := range p.Order {
		if p.States[name] == plan.External {
			external = append(external, name)
		} else {
			started = append(started, name)
		}
	}
	for _, name := range sortedKeys(p.States) {
		if p.States[name] == plan.Absent {
			absent = append(absent, name)
		}
	}
	writeProfiles(w, p)
	fmt.Fprintf(w, "Start order: %s\n", list(started))
	fmt.Fprintf(w, "External: %s\n", list(external))
	fmt.Fprintf(w, "Absent: %s\n", list(absent))
	fmt.Fprintf(w, "Infra: %s\n", list(p.Infra))
	fmt.Fprintf(w, "Mocks: %s\n", list(p.Mocks))
	for _, warning := range p.Warnings {
		fmt.Fprintf(w, "! %s\n", warning)
	}
	for _, svc := range res.Services {
		if svc.External {
			continue
		}
		fmt.Fprintf(w, "%s: %s\n", svc.Name, svc.Command)
		for _, k := range sortedKeys(svc.Env) {
			fmt.Fprintf(w, "  %s=%s\n", k, svc.Env[k])
		}
	}
}

// writeProfiles says which profile the selection came from, then lists every
// profile in the stack with its services, marking the default.
func writeProfiles(w io.Writer, p plan.Plan) {
	s := p.Stack
	switch {
	case p.Profile == "" && len(p.Args) > 0:
		fmt.Fprintln(w, "Profile: none (services named on the command line)")
	case p.Profile == "":
		fmt.Fprintln(w, "Profile: none (every service; no default profile)")
	case p.Profile == s.DefaultProfile && len(p.Args) == 0:
		fmt.Fprintf(w, "Profile: %s (default)\n", p.Profile)
	default:
		fmt.Fprintf(w, "Profile: %s\n", p.Profile)
	}
	if len(s.Profiles) == 0 {
		fmt.Fprintln(w, "Profiles: none")
		return
	}
	fmt.Fprintln(w, "Profiles:")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, name := range sortedKeys(s.Profiles) {
		line := fmt.Sprintf("  %s\t%s", name, list(s.Profiles[name]))
		if name == s.DefaultProfile {
			line += "\t(default)"
		}
		fmt.Fprintln(tw, line)
	}
	_ = tw.Flush()
}

func list(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}
