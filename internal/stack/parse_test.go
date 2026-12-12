package stack

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeStack(t *testing.T, dir, content string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, FileName)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	return path
}

func problemsOf(t *testing.T, err error) []Problem {
	t.Helper()
	var errs *Errors
	require.ErrorAs(t, err, &errs)
	return errs.Problems
}

func TestParseAcmeExample(t *testing.T) {
	path, err := filepath.Abs("testdata/acme.toml")
	require.NoError(t, err)
	dir := filepath.Dir(path)

	s, err := Parse(path)
	require.NoError(t, err)

	assert.Equal(t, "acme", s.Name)
	assert.Equal(t, path, s.File)
	assert.Equal(t, dir, s.Dir)
	backend := s.Services["backend"]
	assert.Equal(t, 8000, backend.Port)
	assert.Equal(t, []string{"postgres", "resend"}, backend.Needs)
	assert.Equal(t, 60*time.Second, backend.ReadyTimeout)
	assert.Equal(t, filepath.Join(dir, "../acme/backend"), backend.Path)
	assert.Equal(t, "acme.settings.dev", backend.Env["DJANGO_SETTINGS_MODULE"])
	assert.Equal(t, 8080, s.Proteus.Port)
	assert.Equal(t, "local", s.Mocks["resend"].Backend)
	assert.Equal(t, filepath.Join(dir, "../specs/resend.yaml"), s.Mocks["resend"].Spec)
	assert.Equal(t, 5432, s.Infra["postgres"].ContainerPort)
	assert.Equal(t, "acme", s.Infra["postgres"].Env["POSTGRES_USER"])
	assert.Equal(t, "full", s.DefaultProfile)
	assert.Equal(t, []string{"web"}, s.Profiles["web-only"])
	assert.NotContains(t, s.Profiles, "default")
	assert.Equal(t, SecretSpec{Generate: "hex32"}, s.Secrets["jwt_signing_key"])
}

func TestParseDefaults(t *testing.T) {
	path := writeStack(t, t.TempDir(), "[stack]\nname = \"x\"\n")

	s, err := Parse(path)
	require.NoError(t, err)

	assert.Equal(t, Proteus{Image: "", Port: 8080}, s.Proteus)
	for name, m := range map[string]any{
		"profiles": s.Profiles, "secrets": s.Secrets, "services": s.Services,
		"infra": s.Infra, "mocks": s.Mocks,
	} {
		assert.NotNil(t, m, name)
		assert.Empty(t, m, name)
	}
	assert.Equal(t, "", s.DefaultProfile)
}

func TestParseUnknownKeys(t *testing.T) {
	path := writeStack(t, t.TempDir(), `
[stack]
name = "x"

[services.a]
path = "."
run = "x"
colour = "red"
env = { ANYTHING = "goes" }

[stak]
name = "y"
`)

	_, err := Parse(path)

	assert.Equal(t, []Problem{
		{Path: "services.a.colour", Message: "unknown key"},
		{Path: "stak", Message: "unknown key"},
	}, problemsOf(t, err))
}

func TestParseSyntaxError(t *testing.T) {
	path := writeStack(t, t.TempDir(), "[stack]\nname = \n")

	_, err := Parse(path)

	problems := problemsOf(t, err)
	require.Len(t, problems, 1)
	assert.Equal(t, "", problems[0].Path)
	assert.Contains(t, problems[0].Message, "line 2")
}

func TestParseInvalidDuration(t *testing.T) {
	path := writeStack(t, t.TempDir(), `
[stack]
name = "x"
[services.a]
path = "."
run = "x"
ready_timeout = "soon"
`)

	_, err := Parse(path)

	assert.Equal(t, []Problem{
		{Path: "services.a.ready_timeout", Message: `invalid duration "soon"`},
	}, problemsOf(t, err))
}

func TestParseProfileTypes(t *testing.T) {
	path := writeStack(t, t.TempDir(), `
[stack]
name = "x"
[profiles]
default = ["a"]
full = "a"
mixed = ["a", 1]
`)

	_, err := Parse(path)

	problems := problemsOf(t, err)
	paths := make([]string, len(problems))
	for i, p := range problems {
		paths[i] = p.Path
	}
	assert.Equal(t, []string{"profiles.default", "profiles.full", "profiles.mixed"}, paths)
}

func TestParseExpandsHomeAndSpaces(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()
	path := writeStack(t, dir, `
[stack]
name = "x"
[services.api]
path = "~/my repo/api"
run = "x"
[mocks.m]
spec = "specs/my spec.yaml"
`)

	s, err := Parse(path)
	require.NoError(t, err)

	assert.Equal(t, filepath.Join(home, "my repo", "api"), s.Services["api"].Path)
	assert.Equal(t, filepath.Join(dir, "specs", "my spec.yaml"), s.Mocks["m"].Spec)
	assert.Equal(t, "", s.Mocks["m"].Overlay)
}

func TestParseMockOptionalFields(t *testing.T) {
	path := writeStack(t, t.TempDir(), `
[stack]
name = "x"
[mocks.a]
spec = "a.yaml"
handlers = "mocks/a.py"
seed_random = 7
strict = false
[mocks.b]
spec = "b.yaml"
`)

	s, err := Parse(path)
	require.NoError(t, err)

	require.NotNil(t, s.Mocks["a"].SeedRandom)
	assert.Equal(t, 7, *s.Mocks["a"].SeedRandom)
	require.NotNil(t, s.Mocks["a"].Strict)
	assert.False(t, *s.Mocks["a"].Strict)
	assert.Nil(t, s.Mocks["b"].SeedRandom)
	assert.Nil(t, s.Mocks["b"].Strict)
	assert.Equal(t, filepath.Join(filepath.Dir(path), "mocks", "a.py"), s.Mocks["a"].Handlers)
	assert.Equal(t, "", s.Mocks["b"].Handlers)
}

func TestFindWalksUp(t *testing.T) {
	root := t.TempDir()
	want := writeStack(t, root, "[stack]\nname = \"x\"\n")
	start := filepath.Join(root, "a", "b")
	require.NoError(t, os.MkdirAll(start, 0o755))

	got, err := Find(start)

	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestFindMissing(t *testing.T) {
	empty := t.TempDir()
	t.Setenv("HOME", empty)

	_, err := Find(empty)

	assert.EqualError(t, err, "no proteus.stack.toml found in "+empty+" or any parent")
}

func TestParseLeavesOmittedPathsEmpty(t *testing.T) {
	path := writeStack(t, t.TempDir(), `
[stack]
name = "x"
[services.api]
run = "x"
[mocks.m]
`)

	s, err := Parse(path)
	require.NoError(t, err)

	assert.Equal(t, "", s.Services["api"].Path)
	assert.Equal(t, "", s.Mocks["m"].Spec)
}

func TestComposeProjectIsNamespaced(t *testing.T) {
	assert.Equal(t, "proteus-acme", Stack{Name: "acme"}.ComposeProject())
}

func TestParseSetupSteps(t *testing.T) {
	path := writeStack(t, t.TempDir(), `
[stack]
name = "x"

[services.backend]
path = "."
run = "serve"

[[services.backend.setup]]
name = "install"
run = "poetry install"
inputs = ["poetry.lock", "pyproject.toml"]

[[services.backend.setup]]
name = "migrate"
run = "manage.py migrate"
`)

	s, err := Parse(path)

	require.NoError(t, err)
	assert.Equal(t, []SetupStep{
		{Name: "install", Run: "poetry install", Inputs: []string{"poetry.lock", "pyproject.toml"}},
		{Name: "migrate", Run: "manage.py migrate"},
	}, s.Services["backend"].Setup)
}

func TestParseSecretShapes(t *testing.T) {
	path := writeStack(t, t.TempDir(), `
[stack]
name = "x"

[secrets]
gen = { generate = "hex32" }
cmd = { command = "gh auth token" }
manual = {}
`)

	s, err := Parse(path)

	require.NoError(t, err)
	assert.Equal(t, SecretSpec{Generate: "hex32"}, s.Secrets["gen"])
	assert.Equal(t, SecretSpec{Command: "gh auth token"}, s.Secrets["cmd"])
	assert.Equal(t, SecretSpec{}, s.Secrets["manual"])
}

func TestParseUnknownSetupKey(t *testing.T) {
	path := writeStack(t, t.TempDir(), `
[stack]
name = "x"

[services.backend]
path = "."
run = "serve"

[[services.backend.setup]]
name = "install"
run = "x"
timeout = "5m"
`)

	_, err := Parse(path)

	assert.Equal(t, []Problem{{Path: "services.backend.setup.timeout", Message: "unknown key"}}, problemsOf(t, err))
}
