package plan

import (
	"reflect"
	"testing"

	"github.com/oneroar/proteus/internal/stack"
)

func spec() stack.Stack {
	return stack.Stack{
		Profiles: map[string][]string{
			"full":     {"backend", "worker", "web"},
			"web-only": {"web"},
		},
		DefaultProfile: "full",
		Services: map[string]stack.Service{
			"backend": {Name: "backend", Port: 8000, Needs: []string{"postgres", "resend"}},
			"worker":  {Name: "worker", Needs: []string{"postgres", "backend"}},
			"web":     {Name: "web", Port: 3000, Needs: []string{"backend"}},
		},
		Infra: map[string]stack.Infra{"postgres": {Name: "postgres"}},
		Mocks: map[string]stack.Mock{"resend": {Name: "resend"}},
	}
}

func mustSelect(t *testing.T, s stack.Stack, args, external []string) Plan {
	t.Helper()
	p, err := Select(s, args, external)
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	return p
}

func assertStrings(t *testing.T, what string, got, want []string) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestSelectDefaultProfile(t *testing.T) {
	p := mustSelect(t, spec(), nil, nil)
	assertStrings(t, "Order", p.Order, []string{"backend", "web", "worker"})
	assertStrings(t, "Infra", p.Infra, []string{"postgres"})
	assertStrings(t, "Mocks", p.Mocks, []string{"resend"})
	assertStrings(t, "Warnings", p.Warnings, nil)
	if !p.NeedsDocker() || !p.NeedsProteus() {
		t.Errorf("NeedsDocker/NeedsProteus = %v/%v, want true/true", p.NeedsDocker(), p.NeedsProteus())
	}
}

func TestSelectProfileWebOnly(t *testing.T) {
	p := mustSelect(t, spec(), []string{"web-only"}, nil)
	if p.States["backend"] != Absent || p.States["web"] != Selected {
		t.Errorf("States = %v", p.States)
	}
	assertStrings(t, "Order", p.Order, []string{"web"})
	assertStrings(t, "Infra", p.Infra, nil)
	assertStrings(t, "Warnings", p.Warnings, []string{
		"web needs backend, which is not running (start it, or mark it --external)",
	})
	if p.NeedsDocker() || p.NeedsProteus() {
		t.Error("web-only must not need Docker or Proteus")
	}
}

func TestSelectExternal(t *testing.T) {
	p := mustSelect(t, spec(), []string{"web"}, []string{"backend"})
	if p.States["backend"] != External {
		t.Errorf("backend state = %v, want External", p.States["backend"])
	}
	assertStrings(t, "Order", p.Order, []string{"backend", "web"})
	assertStrings(t, "Infra", p.Infra, []string{"postgres"})
	assertStrings(t, "Mocks", p.Mocks, []string{"resend"})
	assertStrings(t, "Warnings", p.Warnings, nil)
}

func TestSelectExternalOverridesSelected(t *testing.T) {
	p := mustSelect(t, spec(), []string{"backend", "backend", "web"}, []string{"backend", "backend"})
	if p.States["backend"] != External {
		t.Errorf("backend state = %v, want External", p.States["backend"])
	}
	assertStrings(t, "Order", p.Order, []string{"backend", "web"})
	assertStrings(t, "External", p.External, []string{"backend"})
	assertStrings(t, "Args", p.Args, []string{"backend", "web"})
}

func TestSelectExplicitServices(t *testing.T) {
	p := mustSelect(t, spec(), []string{"worker", "backend"}, nil)
	assertStrings(t, "Order", p.Order, []string{"backend", "worker"})
	if p.States["web"] != Absent {
		t.Errorf("web state = %v, want Absent", p.States["web"])
	}
}

func TestSelectWarningsSorted(t *testing.T) {
	p := mustSelect(t, spec(), []string{"web", "worker"}, nil)
	assertStrings(t, "Warnings", p.Warnings, []string{
		"web needs backend, which is not running (start it, or mark it --external)",
		"worker needs backend, which is not running (start it, or mark it --external)",
	})
}

func TestSelectUnknown(t *testing.T) {
	if _, err := Select(spec(), []string{"nope"}, nil); err == nil || err.Error() != `unknown service or profile "nope"` {
		t.Errorf("args error = %v", err)
	}
	if _, err := Select(spec(), []string{"web"}, []string{"postgres"}); err == nil || err.Error() != `unknown service "postgres"` {
		t.Errorf("external error = %v", err)
	}
}

func TestSelectNoProfilesAllServices(t *testing.T) {
	s := spec()
	s.Profiles, s.DefaultProfile = nil, ""
	p := mustSelect(t, s, nil, nil)
	assertStrings(t, "Order", p.Order, []string{"backend", "web", "worker"})
}

func TestSelectCycle(t *testing.T) {
	s := stack.Stack{Services: map[string]stack.Service{
		"a": {Name: "a", Needs: []string{"b"}},
		"b": {Name: "b", Needs: []string{"a"}},
		"c": {Name: "c"},
	}}
	_, err := Select(s, nil, nil)
	if err == nil || err.Error() != "dependency cycle among: a, b" {
		t.Errorf("error = %v", err)
	}
}

func TestSelectDoesNotAliasInputs(t *testing.T) {
	s := spec()
	args, ext := []string{"web"}, []string{"backend"}
	p := mustSelect(t, s, args, ext)
	args[0], ext[0] = "x", "y"
	assertStrings(t, "Args", p.Args, []string{"web"})
	assertStrings(t, "External", p.External, []string{"backend"})
	p.States["web"] = Absent
	p.Order[0] = "zzz"

	again := mustSelect(t, s, []string{"web"}, []string{"backend"})
	if again.States["web"] != Selected {
		t.Errorf("States[web] = %v, want Selected", again.States["web"])
	}
	assertStrings(t, "Order", again.Order, []string{"backend", "web"})
}

func TestSelectEmptyProfileSelectsNothing(t *testing.T) {
	s := spec()
	s.Profiles["empty"] = nil
	p := mustSelect(t, s, []string{"empty"}, nil)
	assertStrings(t, "Order", p.Order, nil)
}

func TestSelectRecordsTheProfileUsed(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"default profile", nil, "full"},
		{"named profile", []string{"web-only"}, "web-only"},
		{"services named directly", []string{"worker"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := mustSelect(t, spec(), c.args, nil).Profile; got != c.want {
				t.Errorf("Profile = %q, want %q", got, c.want)
			}
		})
	}
	s := spec()
	s.Profiles, s.DefaultProfile = nil, ""
	if got := mustSelect(t, s, nil, nil).Profile; got != "" {
		t.Errorf("Profile with no profiles = %q, want empty", got)
	}
}

func TestSelectServicesNeverReadsAProfile(t *testing.T) {
	s := spec()
	s.Profiles["web"] = []string{"backend", "worker"}
	p, err := SelectServices(s, []string{"web"}, nil)
	if err != nil {
		t.Fatalf("SelectServices: %v", err)
	}
	assertStrings(t, "Order", p.Order, []string{"web"})
	if p.Profile != "" {
		t.Errorf("Profile = %q, want none", p.Profile)
	}
	assertStrings(t, "Args", p.Args, []string{"web"})
	if _, err := SelectServices(s, []string{"full"}, nil); err == nil || err.Error() != `unknown service "full"` {
		t.Errorf("err = %v, want unknown service", err)
	}
}

func TestStateString(t *testing.T) {
	for state, want := range map[State]string{Selected: "selected", External: "external", Absent: "absent", State(99): "State(99)"} {
		if got := state.String(); got != want {
			t.Errorf("State(%d).String() = %q, want %q", int(state), got, want)
		}
	}
}
