package stack

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/oneroar/proteus/internal/tmpl"
)

const (
	minPort        = 1
	maxPort        = 65535
	backendLocal   = "local"
	backendHosted  = "hosted"
	generatorHex32 = "hex32"

	sectionService = "services"
	sectionInfra   = "infra"
	sectionMock    = "mocks"
)

var (
	namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	// "up" names the detached supervisor's log and the UI's own messages.
	reservedNames = map[string]bool{"proteus": true, "secrets": true, "env": true, "up": true}
)

// component records what other blocks may reference on a service, infra
// entry or mock.
type component struct{ hasPort, hasURL bool }

// Validate checks every semantic rule of a parsed stack and returns all
// problems together as *Errors, or nil. It reads the file system only to
// stat the directories and files the stack points at.
func Validate(s Stack) error {
	comps := components(s)
	var problems []Problem
	problems = append(problems, validateStackName(s)...)
	problems = append(problems, validateNames(s)...)
	problems = append(problems, validateServices(s, comps)...)
	problems = append(problems, validateInfra(s, comps)...)
	problems = append(problems, validateMocks(s)...)
	problems = append(problems, validatePorts(s)...)
	problems = append(problems, validateProfiles(s)...)
	problems = append(problems, validateSecrets(s)...)
	return newErrors(problems)
}

func components(s Stack) map[string]component {
	comps := make(map[string]component, len(s.Services)+len(s.Infra)+len(s.Mocks))
	for name := range s.Mocks {
		comps[name] = component{hasURL: true}
	}
	for name, i := range s.Infra {
		comps[name] = component{hasPort: i.Port != 0, hasURL: i.URL != ""}
	}
	for name, svc := range s.Services {
		comps[name] = component{hasPort: svc.Port != 0, hasURL: svc.Port != 0}
	}
	return comps
}

func validateStackName(s Stack) []Problem {
	switch {
	case s.Name == "":
		return []Problem{{"stack.name", "required"}}
	case !namePattern.MatchString(s.Name):
		return []Problem{{"stack.name", "must match [a-z0-9][a-z0-9_-]* (it names the compose project)"}}
	}
	return nil
}

// validateNames rejects reserved names and names shared between sections. The
// problem lands on every later path, naming the first one.
func validateNames(s Stack) []Problem {
	byName := map[string][]string{}
	for _, section := range []struct {
		name  string
		names []string
	}{
		{sectionInfra, keys(s.Infra)},
		{sectionMock, keys(s.Mocks)},
		{sectionService, keys(s.Services)},
	} {
		for _, n := range section.names {
			byName[n] = append(byName[n], section.name+"."+n)
		}
	}

	var problems []Problem
	for _, name := range keys(byName) {
		paths := byName[name]
		if reservedNames[name] {
			for _, p := range paths {
				problems = append(problems, Problem{p, fmt.Sprintf("name %q is reserved", name)})
			}
			continue
		}
		for _, p := range paths[1:] {
			problems = append(problems, Problem{p, fmt.Sprintf("name %q is already used by %s", name, paths[0])})
		}
	}
	return problems
}

func validateServices(s Stack, comps map[string]component) []Problem {
	var problems []Problem
	for _, name := range keys(s.Services) {
		svc := s.Services[name]
		base := sectionService + "." + name

		if svc.Path == "" {
			problems = append(problems, Problem{base + ".path", "required"})
		} else if info, err := os.Stat(svc.Path); err != nil || !info.IsDir() {
			problems = append(problems, Problem{base + ".path", "directory not found: " + svc.Path})
		}
		if svc.Run == "" {
			problems = append(problems, Problem{base + ".run", "required"})
		}
		for _, need := range svc.Needs {
			if _, ok := comps[need]; !ok {
				problems = append(problems, Problem{base + ".needs", fmt.Sprintf("unknown component %q", need)})
			}
		}

		self := comps[name]
		problems = append(problems, checkTemplate(s, comps, self, base+".run", svc.Run)...)
		problems = append(problems, checkTemplate(s, comps, self, base+".ready", svc.Ready)...)
		for _, v := range keys(svc.Env) {
			problems = append(problems, checkTemplate(s, comps, self, base+".env."+v, svc.Env[v])...)
		}
		problems = append(problems, validateSetup(s, comps, self, base, svc.Setup)...)
	}
	return append(problems, dependencyCycles(s)...)
}

// validateSetup checks a service's setup steps. Templates in a step's run
// address the service, as its own run does.
func validateSetup(s Stack, comps map[string]component, self component, base string, steps []SetupStep) []Problem {
	var problems []Problem
	seen := map[string]int{}
	for i, step := range steps {
		path := fmt.Sprintf("%s.setup[%d]", base, i)
		switch {
		case step.Name == "":
			problems = append(problems, Problem{path + ".name", "required"})
		case !namePattern.MatchString(step.Name):
			problems = append(problems, Problem{path + ".name", "must match [a-z0-9][a-z0-9_-]*"})
		default:
			if first, ok := seen[step.Name]; ok {
				problems = append(problems, Problem{path + ".name", fmt.Sprintf("name %q is already used by setup[%d]", step.Name, first)})
			} else {
				seen[step.Name] = i
			}
		}
		if step.Run == "" {
			problems = append(problems, Problem{path + ".run", "required"})
		}
		problems = append(problems, checkTemplate(s, comps, self, path+".run", step.Run)...)
		for j, input := range step.Inputs {
			if msg := inputProblem(input); msg != "" {
				problems = append(problems, Problem{fmt.Sprintf("%s.inputs[%d]", path, j), msg})
			}
		}
	}
	return problems
}

func inputProblem(input string) string {
	switch {
	case input == "":
		return "must not be empty"
	case filepath.IsAbs(input) || strings.HasPrefix(input, "~"):
		return "must be relative to the service path"
	case !doublestar.ValidatePattern(input):
		return "invalid glob: " + input
	}
	return ""
}

func validateInfra(s Stack, comps map[string]component) []Problem {
	var problems []Problem
	for _, name := range keys(s.Infra) {
		i := s.Infra[name]
		base := sectionInfra + "." + name

		if i.Image == "" {
			problems = append(problems, Problem{base + ".image", "required"})
		}
		self := comps[name]
		problems = append(problems, checkTemplate(s, comps, self, base+".url", i.URL)...)
		problems = append(problems, infraURLRefs(base+".url", i.URL)...)
		for _, v := range keys(i.Env) {
			problems = append(problems, checkTemplate(s, comps, self, base+".env."+v, i.Env[v])...)
		}
	}
	return problems
}

// infraURLRefs rejects url references in an infra url. Infra urls are
// resolved before anything else, which keeps resolution non-recursive.
func infraURLRefs(path, value string) []Problem {
	refs, _ := tmpl.Refs(value)
	var problems []Problem
	for _, ref := range refs {
		if ref.Field == "url" {
			problems = append(problems, Problem{path, fmt.Sprintf("{{%s}}: an infra url cannot reference a url", ref)})
		}
	}
	return problems
}

// unpublishedEngine explains why mocks need an explicit engine image. Mocks are a
// preview until ghcr.io/oneroar/proteus-engine is published, which brings back a default.
const unpublishedEngine = `required with mocks while the Proteus engine image is unpublished; ` +
	`build it from oneroar/proteus-engine (make docker-build) and set "proteus-engine:local"`

func validateMocks(s Stack) []Problem {
	var problems []Problem
	if len(s.Mocks) > 0 && s.Proteus.Image == "" {
		problems = append(problems, Problem{"proteus.image", unpublishedEngine})
	}
	for _, name := range keys(s.Mocks) {
		m := s.Mocks[name]
		base := sectionMock + "." + name

		switch m.Backend {
		case backendLocal:
		case backendHosted:
			problems = append(problems, Problem{base + ".backend", `"hosted" is not available yet; use "local"`})
		default:
			problems = append(problems, Problem{base + ".backend", `must be "local"`})
		}

		if m.Spec == "" {
			problems = append(problems, Problem{base + ".spec", "required"})
		}
		if m.Handlers != "" {
			switch {
			case filepath.Ext(m.Handlers) != ".py":
				problems = append(problems, Problem{base + ".handlers", "must be a .py file"})
			case m.Overlay == "":
				problems = append(problems, Problem{base + ".handlers", "needs an overlay, which names the handlers"})
			}
		}
		for _, f := range []struct{ key, path string }{{"spec", m.Spec}, {"overlay", m.Overlay}, {"seed", m.Seed}, {"handlers", m.Handlers}} {
			if f.path == "" {
				continue
			}
			if info, err := os.Stat(f.path); err != nil || info.IsDir() {
				problems = append(problems, Problem{base + "." + f.key, "file not found: " + f.path})
			}
		}
	}
	return problems
}

// checkTemplate validates every reference in value, reporting problems at
// path. self is the block the value belongs to, which bare references address.
func checkTemplate(s Stack, comps map[string]component, self component, path, value string) []Problem {
	refs, err := tmpl.Refs(value)
	if err != nil {
		return []Problem{{path, err.Error()}}
	}
	var problems []Problem
	for _, ref := range refs {
		if msg := checkRef(s, comps, self, ref); msg != "" {
			problems = append(problems, Problem{path, msg})
		}
	}
	return problems
}

// checkRef returns the problem with ref, or "" when it is valid. The "secrets"
// scope must name a declared secret; "env" accepts any variable name.
func checkRef(s Stack, comps map[string]component, self component, ref tmpl.Ref) string {
	unknown := fmt.Sprintf("unknown reference {{%s}}", ref)
	switch ref.Scope {
	case "env":
		return ""
	case "secrets":
		if _, ok := s.Secrets[ref.Field]; !ok {
			return unknown
		}
		return ""
	}

	target, name := self, ""
	if ref.Scope != "" {
		c, ok := comps[ref.Scope]
		if !ok {
			return unknown
		}
		target, name = c, ref.Scope
	}
	switch ref.Field {
	case "port":
		if target.hasPort {
			return ""
		}
		if name == "" {
			return unknown
		}
		return fmt.Sprintf("{{%s}}: %s has no port", ref, name)
	case "url":
		if target.hasURL {
			return ""
		}
	}
	return unknown
}

// dependencyCycles finds cycles among service-to-service needs. Services and
// their needs are visited alphabetically and each cycle is rotated to start at
// its alphabetically first member, so the output is deterministic.
func dependencyCycles(s Stack) []Problem {
	const (
		unvisited = iota
		visiting
		done
	)
	state := map[string]int{}
	var stack []string
	var problems []Problem

	var visit func(name string)
	visit = func(name string) {
		state[name] = visiting
		stack = append(stack, name)
		needs := append([]string(nil), s.Services[name].Needs...)
		sort.Strings(needs)
		for _, dep := range needs {
			if _, ok := s.Services[dep]; !ok {
				continue
			}
			switch state[dep] {
			case unvisited:
				visit(dep)
			case visiting:
				problems = append(problems, cycleProblem(stack, dep))
			}
		}
		stack = stack[:len(stack)-1]
		state[name] = done
	}
	for _, name := range keys(s.Services) {
		if state[name] == unvisited {
			visit(name)
		}
	}
	return problems
}

// cycleProblem describes the cycle formed by the tail of stack starting at
// from, which the current node depends on.
func cycleProblem(stack []string, from string) Problem {
	start := 0
	for i, n := range stack {
		if n == from {
			start = i
			break
		}
	}
	cycle := append([]string(nil), stack[start:]...)
	first := 0
	for i, n := range cycle {
		if n < cycle[first] {
			first = i
		}
	}
	cycle = append(cycle[first:], cycle[:first]...)
	cycle = append(cycle, cycle[0])
	return Problem{
		Path:    sectionService + "." + cycle[0] + ".needs",
		Message: "dependency cycle: " + strings.Join(cycle, " -> "),
	}
}

// validatePorts checks port ranges and host-port clashes. A clash is reported
// on the later of the two TOML paths, alphabetically.
func validatePorts(s Stack) []Problem {
	type use struct {
		path string
		port int
	}
	var uses []use
	for name, svc := range s.Services {
		uses = append(uses, use{sectionService + "." + name + ".port", svc.Port})
	}
	for name, i := range s.Infra {
		uses = append(uses, use{sectionInfra + "." + name + ".port", i.Port})
	}
	uses = append(uses, use{"proteus.port", s.Proteus.Port})
	sort.Slice(uses, func(i, j int) bool { return uses[i].path < uses[j].path })

	var problems []Problem
	first := map[int]string{}
	for _, u := range uses {
		isProteus := u.path == "proteus.port"
		if u.port == 0 && !isProteus {
			continue
		}
		if u.port < minPort || u.port > maxPort {
			problems = append(problems, Problem{u.path, "must be between 1 and 65535"})
			continue
		}
		if isProteus && len(s.Mocks) == 0 {
			continue
		}
		if other, ok := first[u.port]; ok {
			problems = append(problems, Problem{u.path, fmt.Sprintf("port %d is also used by %s", u.port, other)})
			continue
		}
		first[u.port] = u.path
	}
	return problems
}

func validateProfiles(s Stack) []Problem {
	var problems []Problem
	for _, name := range keys(s.Profiles) {
		for _, member := range s.Profiles[name] {
			if _, ok := s.Services[member]; !ok {
				problems = append(problems, Problem{"profiles." + name, fmt.Sprintf("unknown service %q", member)})
			}
		}
	}
	if s.DefaultProfile != "" {
		if _, ok := s.Profiles[s.DefaultProfile]; !ok {
			problems = append(problems, Problem{"profiles.default", fmt.Sprintf("unknown profile %q", s.DefaultProfile)})
		}
	}
	return problems
}

func validateSecrets(s Stack) []Problem {
	var problems []Problem
	for _, name := range keys(s.Secrets) {
		spec := s.Secrets[name]
		switch {
		case spec.Generate != "" && spec.Command != "":
			problems = append(problems, Problem{"secrets." + name, "set generate or command, not both"})
		case spec.Generate != "" && spec.Generate != generatorHex32:
			problems = append(problems, Problem{"secrets." + name + ".generate", `must be "hex32"`})
		}
	}
	return problems
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
