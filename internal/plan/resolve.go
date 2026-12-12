package plan

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/oneroar/proteus/internal/stack"
	"github.com/oneroar/proteus/internal/tmpl"
)

const loopback = "http://127.0.0.1"

// Inputs are the runtime values templates draw on besides the plan itself.
type Inputs struct {
	Secrets map[string]string // name -> value (from state.Dir.Secrets)
	Environ map[string]string // the invoking shell's environment
}

// ResolvedService is a service with every template rendered.
type ResolvedService struct {
	Name, Dir, Command, Ready string
	Port                      int
	ReadyTimeout              time.Duration
	Env                       map[string]string // stack-declared env only, resolved
	External                  bool
	Setup                     []stack.SetupStep // runs rendered; nil for External services, which skip setup
}

// ResolvedInfra is an infra entry with every template rendered.
type ResolvedInfra struct {
	Name, Image, Healthcheck, URL string
	Port, ContainerPort           int
	Env                           map[string]string
	Volumes                       []string
}

// Resolution is a plan turned into concrete commands and environment. It
// shares no maps or slices with the Plan it came from.
type Resolution struct {
	Services []ResolvedService // in Plan.Order
	Infra    []ResolvedInfra   // in Plan.Infra order
}

var errInfraURLRef = errors.New("an infra url cannot reference a url")

// Resolve renders every template of the plan's services and infra. Infra urls
// are rendered first, so services and infra env may reference them; an infra
// url may not reference a url itself, which keeps resolution non-recursive.
// References to Absent services render as "".
func Resolve(p Plan, in Inputs) (Resolution, error) {
	r := resolver{p: p, in: in}

	res := Resolution{
		Services: make([]ResolvedService, 0, len(p.Order)),
		Infra:    make([]ResolvedInfra, 0, len(p.Infra)),
	}
	for _, name := range p.Infra {
		i := p.Stack.Infra[name]
		path := "infra." + name
		url, err := r.url(name)
		if err != nil {
			return Resolution{}, err
		}
		lookup := r.lookup(name, true)
		env, err := r.renderEnv(path, i.Env, lookup)
		if err != nil {
			return Resolution{}, err
		}
		res.Infra = append(res.Infra, ResolvedInfra{
			Name:          name,
			Image:         i.Image,
			Healthcheck:   i.Healthcheck,
			URL:           url,
			Port:          i.Port,
			ContainerPort: i.ContainerPort,
			Env:           env,
			Volumes:       slices.Clone(i.Volumes),
		})
	}
	for _, name := range p.Order {
		svc := p.Stack.Services[name]
		path := "services." + name
		lookup := r.lookup(name, true)
		command, err := r.render(path+".run", svc.Run, lookup)
		if err != nil {
			return Resolution{}, err
		}
		ready, err := r.render(path+".ready", svc.Ready, lookup)
		if err != nil {
			return Resolution{}, err
		}
		env, err := r.renderEnv(path, svc.Env, lookup)
		if err != nil {
			return Resolution{}, err
		}
		external := p.States[name] == External
		var setup []stack.SetupStep
		if !external {
			if setup, err = r.renderSetup(path, svc.Setup, lookup); err != nil {
				return Resolution{}, err
			}
		}
		res.Services = append(res.Services, ResolvedService{
			Name:         name,
			Dir:          svc.Path,
			Command:      command,
			Ready:        ready,
			Port:         svc.Port,
			ReadyTimeout: svc.ReadyTimeout,
			Env:          env,
			External:     external,
			Setup:        setup,
		})
	}
	return res, nil
}

// URL returns the address other components use to reach name: a Selected or
// External service with a port, a needed infra entry's resolved url, or a
// mock's path on the Proteus engine. Absent and unknown names give "". Only
// the queried name is rendered, so an error means that infra url could not be
// rendered, for example because a secret has no value.
func URL(p Plan, in Inputs, name string) (string, error) {
	return resolver{p: p, in: in}.url(name)
}

// resolver renders templates against a plan and its inputs. Infra urls are
// rendered on demand, so a name's url never depends on unrelated infra.
type resolver struct {
	p  Plan
	in Inputs
}

// lookup builds the reference lookup for the block named self. Bare
// references address self. Urls are refused when allowURL is false.
func (r resolver) lookup(self string, allowURL bool) func(tmpl.Ref) (string, error) {
	return func(ref tmpl.Ref) (string, error) {
		switch ref.Scope {
		case "secrets":
			v, ok := r.in.Secrets[ref.Field]
			if !ok {
				return "", fmt.Errorf("secret %q has no value", ref.Field)
			}
			return v, nil
		case "env":
			return r.in.Environ[ref.Field], nil
		}

		name := ref.Scope
		if name == "" {
			name = self
		}
		switch ref.Field {
		case "port":
			return r.port(name), nil
		case "url":
			if !allowURL {
				return "", errInfraURLRef
			}
			return r.url(name)
		}
		return "", errors.New("unknown reference")
	}
}

func (r resolver) active(name string) bool {
	st, ok := r.p.States[name]
	return ok && st != Absent
}

// port returns the host port of an active service or needed infra entry, or "".
func (r resolver) port(name string) string {
	port := 0
	switch {
	case r.active(name):
		port = r.p.Stack.Services[name].Port
	case r.needsInfra(name):
		port = r.p.Stack.Infra[name].Port
	}
	if port == 0 {
		return ""
	}
	return strconv.Itoa(port)
}

func (r resolver) needsInfra(name string) bool { return slices.Contains(r.p.Infra, name) }

func (r resolver) url(name string) (string, error) {
	switch {
	case r.active(name):
		if port := r.port(name); port != "" {
			return loopback + ":" + port, nil
		}
	case r.needsInfra(name):
		return r.render("infra."+name+".url", r.p.Stack.Infra[name].URL, r.lookup(name, false))
	default:
		if _, ok := r.p.Stack.Mocks[name]; ok {
			return fmt.Sprintf("%s:%d/%s", loopback, r.p.Stack.Proteus.Port, name), nil
		}
	}
	return "", nil
}

func (r resolver) render(path, value string, lookup func(tmpl.Ref) (string, error)) (string, error) {
	out, err := tmpl.Render(value, lookup)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return out, nil
}

// renderSetup renders each step's run, in declaration order.
func (r resolver) renderSetup(path string, steps []stack.SetupStep, lookup func(tmpl.Ref) (string, error)) ([]stack.SetupStep, error) {
	if len(steps) == 0 {
		return nil, nil
	}
	out := make([]stack.SetupStep, len(steps))
	for i, step := range steps {
		run, err := r.render(fmt.Sprintf("%s.setup[%d].run", path, i), step.Run, lookup)
		if err != nil {
			return nil, err
		}
		out[i] = stack.SetupStep{Name: step.Name, Run: run, Inputs: slices.Clone(step.Inputs)}
	}
	return out, nil
}

// renderEnv renders env in name order, so the first error reported is stable.
func (r resolver) renderEnv(path string, env map[string]string, lookup func(tmpl.Ref) (string, error)) (map[string]string, error) {
	keys := slices.Collect(maps.Keys(env))
	sort.Strings(keys)
	out := make(map[string]string, len(env))
	for _, k := range keys {
		v, err := r.render(path+".env."+k, env[k], lookup)
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}
