package stack

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func lintStack(services map[string]Service, infra map[string]Infra) Stack {
	return Stack{Name: "x", Services: services, Infra: infra}
}

func TestLintWarnsOnVolumelessInfra(t *testing.T) {
	s := lintStack(
		map[string]Service{"backend": {
			Name: "backend", Needs: []string{"postgres"},
			Setup: []SetupStep{{Name: "install", Run: "i"}, {Name: "migrate", Run: "m", Inputs: []string{"**/migrations/*.py"}}},
		}},
		map[string]Infra{"postgres": {Name: "postgres", Image: "postgres:17"}},
	)

	assert.Equal(t, []Problem{{
		Path:    "services.backend.setup[1].inputs",
		Message: `postgres has no volumes, so its data is lost on every exit; if "migrate" writes to it, drop its inputs so it runs on every start`,
	}}, Lint(s))
}

func TestLintQuietWhenVolumeOrNoInputs(t *testing.T) {
	withVolume := lintStack(
		map[string]Service{"backend": {Name: "backend", Needs: []string{"postgres"}, Setup: []SetupStep{{Name: "m", Run: "m", Inputs: []string{"a"}}}}},
		map[string]Infra{"postgres": {Name: "postgres", Volumes: []string{"pg:/data"}}},
	)
	noInputs := lintStack(
		map[string]Service{"backend": {Name: "backend", Needs: []string{"postgres"}, Setup: []SetupStep{{Name: "m", Run: "m"}}}},
		map[string]Infra{"postgres": {Name: "postgres"}},
	)

	assert.Empty(t, Lint(withVolume))
	assert.Empty(t, Lint(noInputs))
}

func TestLintIgnoresNeededServices(t *testing.T) {
	s := lintStack(map[string]Service{
		"web":     {Name: "web", Needs: []string{"backend"}, Setup: []SetupStep{{Name: "m", Run: "m", Inputs: []string{"a"}}}},
		"backend": {Name: "backend"},
	}, nil)

	assert.Empty(t, Lint(s))
}

func TestLintSortedByPath(t *testing.T) {
	step := []SetupStep{{Name: "m", Run: "m", Inputs: []string{"a"}}}
	s := lintStack(
		map[string]Service{
			"b": {Name: "b", Needs: []string{"db"}, Setup: step},
			"a": {Name: "a", Needs: []string{"db"}, Setup: step},
		},
		map[string]Infra{"db": {Name: "db"}},
	)

	got := Lint(s)

	assert.Len(t, got, 2)
	assert.Equal(t, "services.a.setup[0].inputs", got[0].Path)
}

func TestReferencedSecrets(t *testing.T) {
	s := Stack{
		Services: map[string]Service{
			"api": {
				Run: "serve {{secrets.b}}", Ready: "http://x/{{secrets.a}}",
				Env:   map[string]string{"X": "{{ secrets.c }}", "Y": "{{env.HOME}}"},
				Setup: []SetupStep{{Name: "i", Run: "npm ci --token {{secrets.d}}"}},
			},
		},
		Infra: map[string]Infra{"db": {URL: "pg://{{secrets.e}}@x", Env: map[string]string{"P": "{{secrets.a}}"}}},
	}

	assert.Equal(t, []string{"a", "b", "c", "d", "e"}, ReferencedSecrets(s))
	assert.Empty(t, ReferencedSecrets(Stack{}))
}
