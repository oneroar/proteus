package cli

import (
	"encoding/json"
	"errors"
	"io"
	"strconv"

	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/setup"
	"github.com/oneroar/proteus/internal/stack"
)

// CheckView is the `check --json` document.
type CheckView struct {
	OK       bool          `json:"ok"`
	File     string        `json:"file"`
	Problems []ProblemView `json:"problems"`
	Warnings []ProblemView `json:"warnings"` // advisory; never affect ok or the exit code
}

// ProblemView is one stack-file problem; Path is empty when it concerns the
// whole file, such as a syntax error.
type ProblemView struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// PlanView is the `plan --json` document. Every list and map is emitted as
// `[]` or `{}` when empty, never null. Secrets are masked as in the text plan.
type PlanView struct {
	Profile  string            `json:"profile"`
	Order    []string          `json:"order"`
	States   map[string]string `json:"states"`
	Infra    []string          `json:"infra"`
	Mocks    []string          `json:"mocks"`
	Warnings []string          `json:"warnings"`
	Services []PlanServiceView `json:"services"`
}

// PlanServiceView is a service the plan starts. Every key is always present:
// port and url are null for services without a port, ready is "" when no
// readiness check is set.
type PlanServiceView struct {
	Name    string            `json:"name"`
	Command string            `json:"command"`
	Dir     string            `json:"dir"`
	Port    *int              `json:"port"`
	URL     *string           `json:"url"`
	Ready   string            `json:"ready"`
	Env     map[string]string `json:"env"`
	Setup   []PlanStepView    `json:"setup"`
}

// PlanStepView is a setup step and what `up` would do with it: action is
// "run" or "skip", reason why. Run has secrets masked.
type PlanStepView struct {
	Name   string   `json:"name"`
	Run    string   `json:"run"`
	Inputs []string `json:"inputs"`
	Action string   `json:"action"`
	Reason string   `json:"reason"`
}

// StatusView is the `status --json` document. Components is omitted when the
// stack is not running; a running stack always has it, `[]` when empty.
type StatusView struct {
	Running    bool            `json:"running"`
	Stack      string          `json:"stack"`
	Components []ComponentView `json:"components,omitzero"`
}

// ComponentView is one component of a running stack. Port and pid are always
// present: JSON numbers, or null when the component has none.
type ComponentView struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	State string `json:"state"`
	Port  *int   `json:"port"`
	PID   *int   `json:"pid"`
}

// checkJSON builds the check report for the result of loading file. The bool
// is false when err is not a list of stack-file problems, which the caller
// reports as an ordinary error.
func checkJSON(file string, err error, warnings []stack.Problem) (CheckView, bool) {
	view := CheckView{File: file, Problems: []ProblemView{}, Warnings: problemViews(warnings)}
	if err == nil {
		view.OK = true
		return view, true
	}
	var problems *stack.Errors
	if !errors.As(err, &problems) {
		return CheckView{}, false
	}
	for _, p := range problems.Problems {
		view.Problems = append(view.Problems, ProblemView{Path: p.Path, Message: p.Message})
	}
	return view, true
}

func problemViews(problems []stack.Problem) []ProblemView {
	views := make([]ProblemView, len(problems))
	for i, p := range problems {
		views[i] = ProblemView{Path: p.Path, Message: p.Message}
	}
	return views
}

// planJSON builds the plan document; like the text plan it lists the services
// `up` would start, not the external ones.
func planJSON(p plan.Plan, r plan.Resolution, steps map[string][]setup.Decision) PlanView {
	view := PlanView{
		Profile:  p.Profile,
		Order:    nonNil(p.Order),
		States:   make(map[string]string, len(p.States)),
		Infra:    nonNil(p.Infra),
		Mocks:    nonNil(p.Mocks),
		Warnings: nonNil(p.Warnings),
		Services: []PlanServiceView{},
	}
	for name, st := range p.States {
		view.States[name] = st.String()
	}
	for _, svc := range r.Services {
		if svc.External {
			continue
		}
		sv := PlanServiceView{
			Name: svc.Name, Command: svc.Command, Dir: svc.Dir, Port: positive(svc.Port),
			Ready: svc.Ready, Env: svc.Env, Setup: []PlanStepView{},
		}
		for i, d := range steps[svc.Name] {
			step := svc.Setup[i]
			sv.Setup = append(sv.Setup, PlanStepView{
				Name: step.Name, Run: step.Run, Inputs: nonNil(step.Inputs), Action: action(d), Reason: d.Reason,
			})
		}
		if sv.Env == nil {
			sv.Env = map[string]string{}
		}
		if svc.Port != 0 {
			sv.URL = new("http://127.0.0.1:" + strconv.Itoa(svc.Port))
		}
		view.Services = append(view.Services, sv)
	}
	return view
}

// statusJSON builds the status document from the table rows; a stack that is
// not running has no components.
func statusJSON(name string, running bool, rows []statusRow) StatusView {
	view := StatusView{Running: running, Stack: name}
	if !running {
		return view
	}
	view.Components = []ComponentView{}
	for _, r := range rows {
		view.Components = append(view.Components, ComponentView{
			Name: r.Name, Kind: r.Kind, State: r.State, Port: positive(r.Port), PID: positive(r.PID),
		})
	}
	return view
}

// positive points at n, or is nil for the zero "none" value.
func positive(n int) *int {
	if n == 0 {
		return nil
	}
	return &n
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// writeJSON writes v as indented JSON with a trailing newline.
func writeJSON(w io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}
