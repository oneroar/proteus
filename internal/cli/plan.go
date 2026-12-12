package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/secrets"
	"github.com/oneroar/proteus/internal/setup"
	"github.com/oneroar/proteus/internal/state"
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
			steps, err := setupPreview(p)
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), planJSON(p, res, steps))
			}
			writePlan(cmd.OutOrStdout(), p, res, steps)
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&external, "external", nil, "a service you run yourself (repeatable)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the plan as JSON")
	return cmd
}

func writePlan(w io.Writer, p plan.Plan, res plan.Resolution, steps map[string][]setup.Decision) {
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
		writeSteps(w, steps[svc.Name])
	}
}

func writeSteps(w io.Writer, decisions []setup.Decision) {
	if len(decisions) == 0 {
		return
	}
	fmt.Fprintln(w, "  setup:")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, d := range decisions {
		fmt.Fprintf(tw, "    %s\t%s (%s)\n", d.Step, action(d), d.Reason)
	}
	_ = tw.Flush()
}

func action(d setup.Decision) string {
	if d.Run {
		return "run"
	}
	return "skip"
}

// unfetchedMark stands in for a secret that is neither in the shell nor in
// .proteus.env, so the preview can tell which steps depend on one.
const unfetchedMark = "\x00unfetched:"

// setupPreview says what `up` would do with each setup step of the services
// p starts. Fingerprints need the real environment, so secrets are read from
// the shell and .proteus.env, never fetched or generated; a step whose
// service depends on a secret not there yet would run.
func setupPreview(p plan.Plan) (map[string][]setup.Decision, error) {
	refs := plan.SecretRefs(p)
	values, err := secrets.ForStack(p.Stack, os.Environ()).Known(refs)
	if err != nil {
		return nil, err
	}
	for _, name := range refs {
		if _, ok := values[name]; !ok {
			values[name] = unfetchedMark + name + "\x00"
		}
	}
	res, err := plan.Resolve(p, plan.Inputs{Secrets: values, Environ: environMap()})
	if err != nil {
		return nil, err
	}
	store := setup.Store{Dir: state.For(p.Stack).SetupDir()}
	out := map[string][]setup.Decision{}
	for _, svc := range res.Services {
		if len(svc.Setup) == 0 {
			continue
		}
		decisions, err := setup.Preview(setup.Spec{Service: svc.Name, Dir: svc.Dir, Env: svc.Env, Steps: svc.Setup}, store)
		if err != nil {
			return nil, err
		}
		if name := unfetchedIn(svc); name != "" {
			for i, d := range decisions {
				if d.Reason != setup.ReasonNoInputs {
					decisions[i] = setup.Decision{Step: d.Step, Run: true, Reason: "secret " + name + " not fetched yet"}
				}
			}
		}
		out[svc.Name] = decisions
	}
	return out, nil
}

// unfetchedIn names the first unfetched secret the service's fingerprint
// would include, or "".
func unfetchedIn(svc plan.ResolvedService) string {
	values := make([]string, 0, len(svc.Env)+len(svc.Setup))
	for _, k := range sortedKeys(svc.Env) {
		values = append(values, svc.Env[k])
	}
	for _, step := range svc.Setup {
		values = append(values, step.Run)
	}
	for _, v := range values {
		if _, rest, ok := strings.Cut(v, unfetchedMark); ok {
			name, _, _ := strings.Cut(rest, "\x00")
			return name
		}
	}
	return ""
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
