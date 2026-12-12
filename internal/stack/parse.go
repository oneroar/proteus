package stack

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	defaultProteusPort  = 8080
	defaultReadyTimeout = 60 * time.Second
	defaultBackend      = "local"
)

// Pointer fields distinguish "unset" from zero values so defaults can apply.
type rawStack struct {
	Stack    struct{ Name string } `toml:"stack"`
	Profiles map[string]any        `toml:"profiles"`
	Secrets  map[string]struct {
		Generate string  `toml:"generate"`
		Command  *string `toml:"command"`
	} `toml:"secrets"`
	Services map[string]rawService `toml:"services"`
	Infra    map[string]rawInfra   `toml:"infra"`
	Proteus  struct {
		Image *string `toml:"image"`
		Port  *int    `toml:"port"`
	} `toml:"proteus"`
	Mocks map[string]rawMock `toml:"mocks"`
}

type rawService struct {
	Path         string            `toml:"path"`
	Run          string            `toml:"run"`
	Port         int               `toml:"port"`
	Needs        []string          `toml:"needs"`
	Ready        string            `toml:"ready"`
	ReadyTimeout *string           `toml:"ready_timeout"`
	Env          map[string]string `toml:"env"`
	Setup        []rawStep         `toml:"setup"`
}

type rawStep struct {
	Name   string   `toml:"name"`
	Run    string   `toml:"run"`
	Inputs []string `toml:"inputs"`
}

type rawInfra struct {
	Image         string            `toml:"image"`
	Port          int               `toml:"port"`
	ContainerPort *int              `toml:"container_port"`
	Env           map[string]string `toml:"env"`
	Volumes       []string          `toml:"volumes"`
	Healthcheck   string            `toml:"healthcheck"`
	URL           string            `toml:"url"`
}

type rawMock struct {
	Backend    *string `toml:"backend"`
	Spec       string  `toml:"spec"`
	Overlay    string  `toml:"overlay"`
	Seed       string  `toml:"seed"`
	Handlers   string  `toml:"handlers"`
	SeedRandom *int    `toml:"seed_random"`
	Strict     *bool   `toml:"strict"`
}

// Parse reads the stack file at path. It reports syntax errors and unknown
// keys, applies defaults and resolves paths; semantic checks (missing
// directories, unknown needs and so on) belong to validation. Failures are
// returned as *Errors.
func Parse(path string) (Stack, error) {
	s, problems, err := parse(path)
	if err != nil {
		return Stack{}, err
	}
	if err := newErrors(problems); err != nil {
		return Stack{}, err
	}
	return s, nil
}

// Load parses and validates the stack file at path, reporting the problems of
// both phases together. Only unreadable or syntactically invalid files stop
// before validation.
func Load(path string) (Stack, error) {
	s, problems, err := parse(path)
	if err != nil {
		return Stack{}, err
	}
	var errs *Errors
	if verr := Validate(s); errors.As(verr, &errs) {
		problems = append(problems, errs.Problems...)
	}
	if err := newErrors(problems); err != nil {
		return Stack{}, err
	}
	return s, nil
}

// parse returns the best-effort Stack alongside the problems found while
// building it. The error is set only when no Stack could be built.
func parse(path string) (Stack, []Problem, error) {
	file, err := filepath.Abs(path)
	if err != nil {
		return Stack{}, nil, err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return Stack{}, nil, err
	}

	var raw rawStack
	meta, err := toml.Decode(string(data), &raw)
	if err != nil {
		return Stack{}, nil, newErrors([]Problem{{Message: err.Error()}})
	}

	var problems []Problem
	problems = append(problems, unknownKeys(meta.Undecoded())...)

	dir := filepath.Dir(file)
	home, _ := os.UserHomeDir()
	resolve := func(p string) string { return resolvePath(dir, home, p) }

	s := Stack{
		Name:     raw.Stack.Name,
		File:     file,
		Dir:      dir,
		Profiles: map[string][]string{},
		Secrets:  map[string]SecretSpec{},
		Services: map[string]Service{},
		Infra:    map[string]Infra{},
		Mocks:    map[string]Mock{},
		Proteus: Proteus{
			Image: valueOr(raw.Proteus.Image, ""),
			Port:  valueOr(raw.Proteus.Port, defaultProteusPort),
		},
	}

	profiles, defaultProfile, profileProblems := convertProfiles(raw.Profiles)
	s.Profiles, s.DefaultProfile = profiles, defaultProfile
	problems = append(problems, profileProblems...)

	for name, sec := range raw.Secrets {
		if sec.Command != nil && *sec.Command == "" {
			problems = append(problems, Problem{"secrets." + name + ".command", "must not be empty"})
		}
		s.Secrets[name] = SecretSpec{Generate: sec.Generate, Command: valueOr(sec.Command, "")}
	}

	for name, r := range raw.Services {
		timeout := defaultReadyTimeout
		if r.ReadyTimeout != nil {
			d, err := time.ParseDuration(*r.ReadyTimeout)
			if err != nil {
				problems = append(problems, Problem{
					Path:    "services." + name + ".ready_timeout",
					Message: fmt.Sprintf("invalid duration %q", *r.ReadyTimeout),
				})
			} else {
				timeout = d
			}
		}
		s.Services[name] = Service{
			Name: name, Path: resolveOptional(resolve, r.Path), Run: r.Run, Ready: r.Ready,
			Port: r.Port, Needs: cloneSlice(r.Needs), ReadyTimeout: timeout,
			Env: cloneMap(r.Env), Setup: convertSteps(r.Setup),
		}
	}

	for name, r := range raw.Infra {
		s.Infra[name] = Infra{
			Name: name, Image: r.Image, Healthcheck: r.Healthcheck, URL: r.URL,
			Port: r.Port, ContainerPort: valueOr(r.ContainerPort, r.Port),
			Env: cloneMap(r.Env), Volumes: cloneSlice(r.Volumes),
		}
	}

	for name, r := range raw.Mocks {
		s.Mocks[name] = Mock{
			Name: name, Backend: valueOr(r.Backend, defaultBackend),
			Spec: resolveOptional(resolve, r.Spec), Overlay: resolveOptional(resolve, r.Overlay),
			Seed: resolveOptional(resolve, r.Seed), Handlers: resolveOptional(resolve, r.Handlers),
			SeedRandom: r.SeedRandom, Strict: r.Strict,
		}
	}

	return s, problems, nil
}

func convertSteps(raw []rawStep) []SetupStep {
	if len(raw) == 0 {
		return nil
	}
	steps := make([]SetupStep, len(raw))
	for i, r := range raw {
		steps[i] = SetupStep{Name: r.Name, Run: r.Run, Inputs: cloneSlice(r.Inputs)}
	}
	return steps
}

// unknownKeys reports each undecoded key once: a key nested inside an unknown
// table is covered by the table's own report.
func unknownKeys(keys []toml.Key) []Problem {
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		seen[k.String()] = true
	}
	var problems []Problem
	for _, k := range keys {
		nested := false
		for i := 1; i < len(k); i++ {
			if seen[k[:i].String()] {
				nested = true
				break
			}
		}
		if !nested {
			problems = append(problems, Problem{Path: k.String(), Message: "unknown key"})
		}
	}
	return problems
}

// convertProfiles splits the [profiles] table into named lists and the
// "default" selector, which is a string rather than a list.
func convertProfiles(raw map[string]any) (map[string][]string, string, []Problem) {
	profiles := map[string][]string{}
	var defaultProfile string
	var problems []Problem
	for key, v := range raw {
		bad := Problem{Path: "profiles." + key}
		if key == "default" {
			name, ok := v.(string)
			if !ok {
				bad.Message = "must be a string"
				problems = append(problems, bad)
				continue
			}
			defaultProfile = name
			continue
		}
		names, ok := stringList(v)
		if !ok {
			bad.Message = "must be a list of strings"
			problems = append(problems, bad)
			continue
		}
		profiles[key] = names
	}
	return profiles, defaultProfile, problems
}

func stringList(v any) ([]string, bool) {
	items, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(items))
	for i, item := range items {
		s, ok := item.(string)
		if !ok {
			return nil, false
		}
		out[i] = s
	}
	return out, true
}

// resolvePath expands a leading "~" and anchors relative paths at the stack
// file's directory. The result is cleaned.
func resolvePath(dir, home, p string) string {
	switch {
	case p == "~":
		p = home
	case strings.HasPrefix(p, "~/"):
		p = filepath.Join(home, p[2:])
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return filepath.Clean(p)
}

func resolveOptional(resolve func(string) string, p string) string {
	if p == "" {
		return ""
	}
	return resolve(p)
}

func valueOr[T any](p *T, def T) T {
	if p == nil {
		return def
	}
	return *p
}

func cloneSlice(s []string) []string {
	return append([]string(nil), s...)
}

func cloneMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
