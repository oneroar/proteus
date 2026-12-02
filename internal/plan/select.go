// Package plan decides which parts of a stack run and in what order. It is
// pure: it reads a validated stack.Stack and performs no I/O.
package plan

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/oneroar/proteus/internal/stack"
)

// State is the role a service plays in a plan.
type State int

const (
	// Absent services are neither started nor expected to be running.
	Absent State = iota
	// Selected services are started by the orchestrator.
	Selected
	// External services are started by the user; the orchestrator only waits
	// for them and wires their address into dependants.
	External
)

// String names the state as it appears in machine-readable output.
func (s State) String() string {
	switch s {
	case Selected:
		return "selected"
	case External:
		return "external"
	case Absent:
		return "absent"
	default:
		return fmt.Sprintf("State(%d)", int(s))
	}
}

// Plan is the outcome of selecting services from a stack. All slices and maps
// are owned by the Plan; none alias the Stack's.
type Plan struct {
	Stack    stack.Stack
	Args     []string         // as given, kept for `env` against a running stack
	Profile  string           // the profile the selection came from; "" when services were named or every service runs
	External []string         // as given
	States   map[string]State // every service in the stack
	Order    []string         // Selected and External services, dependencies first; ties alphabetical
	Infra    []string         // needed infra, sorted
	Mocks    []string         // needed mocks, sorted
	Warnings []string
}

// NeedsDocker reports whether any infra or mock must run in a container.
func (p Plan) NeedsDocker() bool { return len(p.Infra)+len(p.Mocks) > 0 }

// NeedsProteus reports whether the Proteus engine container is required.
func (p Plan) NeedsProteus() bool { return len(p.Mocks) > 0 }

// Select resolves args and external against a validated stack. A single arg
// naming a profile selects that profile; otherwise every arg must be a
// service. With no args the default profile applies, or every service when
// none is set. External services are never started by the orchestrator, even
// when also selected.
func Select(s stack.Stack, args, external []string) (Plan, error) {
	selected, profile, err := resolveSelection(s, args)
	if err != nil {
		return Plan{}, err
	}
	return build(s, args, selected, profile, external)
}

// SelectServices is Select for a list of services, never read as a profile
// even when one name matches a profile, and empty when names is.
func SelectServices(s stack.Stack, names, external []string) (Plan, error) {
	for _, name := range names {
		if _, ok := s.Services[name]; !ok {
			return Plan{}, fmt.Errorf("unknown service %q", name)
		}
	}
	return build(s, names, dedupe(names), "", external)
}

// build makes the plan of the selected services and the external ones.
func build(s stack.Stack, args, selected []string, profile string, external []string) (Plan, error) {
	for _, name := range external {
		if _, ok := s.Services[name]; !ok {
			return Plan{}, fmt.Errorf("unknown service %q", name)
		}
	}

	states := make(map[string]State, len(s.Services))
	for name := range s.Services {
		states[name] = Absent
	}
	for _, name := range selected {
		states[name] = Selected
	}
	for _, name := range external {
		states[name] = External
	}

	active := activeServices(states)
	order, err := startOrder(s, active)
	if err != nil {
		return Plan{}, err
	}

	return Plan{
		Stack:    s,
		Args:     dedupe(args),
		Profile:  profile,
		External: dedupe(external),
		States:   states,
		Order:    order,
		Infra:    neededKinds(s, active, func(n string) bool { _, ok := s.Infra[n]; return ok }),
		Mocks:    neededKinds(s, active, func(n string) bool { _, ok := s.Mocks[n]; return ok }),
		Warnings: absentWarnings(s, states, active),
	}, nil
}

func resolveSelection(s stack.Stack, args []string) (names []string, profile string, err error) {
	if len(args) == 1 {
		if members, ok := s.Profiles[args[0]]; ok {
			return dedupe(members), args[0], nil
		}
	}
	switch {
	case len(args) == 0 && s.DefaultProfile != "":
		return dedupe(s.Profiles[s.DefaultProfile]), s.DefaultProfile, nil
	case len(args) == 0:
		for name := range s.Services {
			names = append(names, name)
		}
		return dedupe(names), "", nil
	}
	for _, arg := range args {
		if _, ok := s.Services[arg]; !ok {
			return nil, "", fmt.Errorf("unknown service or profile %q", arg)
		}
	}
	return dedupe(args), "", nil
}

// activeServices returns the sorted names of Selected and External services.
func activeServices(states map[string]State) []string {
	var active []string
	for name, st := range states {
		if st != Absent {
			active = append(active, name)
		}
	}
	sort.Strings(active)
	return active
}

// startOrder is a Kahn topological sort over the needs among active services,
// always taking the alphabetically first ready service.
func startOrder(s stack.Stack, active []string) ([]string, error) {
	inPlan := make(map[string]bool, len(active))
	for _, name := range active {
		inPlan[name] = true
	}
	pending := make(map[string]int, len(active))
	dependants := make(map[string][]string)
	for _, name := range active {
		for _, need := range s.Services[name].Needs {
			if inPlan[need] {
				pending[name]++
				dependants[need] = append(dependants[need], name)
			}
		}
	}

	var ready []string
	for _, name := range active {
		if pending[name] == 0 {
			ready = append(ready, name)
		}
	}
	order := make([]string, 0, len(active))
	for len(ready) > 0 {
		sort.Strings(ready)
		next := ready[0]
		ready = ready[1:]
		order = append(order, next)
		for _, dep := range dependants[next] {
			if pending[dep]--; pending[dep] == 0 {
				ready = append(ready, dep)
			}
		}
	}
	if len(order) < len(active) {
		var stuck []string
		for _, name := range active {
			if pending[name] > 0 {
				stuck = append(stuck, name)
			}
		}
		return nil, fmt.Errorf("dependency cycle among: %s", strings.Join(stuck, ", "))
	}
	return order, nil
}

// neededKinds returns the sorted needs of active services that satisfy is.
func neededKinds(s stack.Stack, active []string, is func(string) bool) []string {
	seen := map[string]bool{}
	var out []string
	for _, name := range active {
		for _, need := range s.Services[name].Needs {
			if is(need) && !seen[need] {
				seen[need] = true
				out = append(out, need)
			}
		}
	}
	sort.Strings(out)
	return out
}

// absentWarnings reports active services that need a service which is Absent,
// sorted by dependant then dependency.
func absentWarnings(s stack.Stack, states map[string]State, active []string) []string {
	var out []string
	for _, name := range active {
		needs := slices.Clone(s.Services[name].Needs)
		sort.Strings(needs)
		for _, need := range needs {
			if st, isService := states[need]; isService && st == Absent {
				out = append(out, fmt.Sprintf("%s needs %s, which is not running (start it, or mark it --external)", name, need))
			}
		}
	}
	return out
}

// dedupe returns a fresh slice without repeated entries, keeping first-seen order.
func dedupe(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
