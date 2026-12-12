package stack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func touch(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, nil, 0o644))
}

func TestValidateAcmeExampleIsClean(t *testing.T) {
	src, err := os.ReadFile("testdata/acme.toml")
	require.NoError(t, err)
	root := t.TempDir()
	dir := filepath.Join(root, "stack")
	path := writeStack(t, dir, string(src))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "acme", "backend"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "acme", "web"), 0o755))
	touch(t, filepath.Join(root, "specs", "resend.yaml"))
	touch(t, filepath.Join(root, "catalog", "resend", "overlay.yaml"))
	touch(t, filepath.Join(root, "catalog", "resend", "seed.json"))

	_, err = Load(path)

	require.NoError(t, err)
}

func TestValidateRules(t *testing.T) {
	const svc = "[services.api]\npath = \".\"\nrun = \"x\"\n"
	tests := []struct {
		name string
		toml string
		want Problem
	}{
		{"missing stack name", "", Problem{"stack.name", "required"}},
		{"bad stack name", "[stack]\nname = \"Bad Name\"\n", Problem{"stack.name", "must match [a-z0-9][a-z0-9_-]* (it names the compose project)"}},
		{"name reused", svc + "[infra.api]\nimage = \"x\"\n", Problem{"services.api", `name "api" is already used by infra.api`}},
		{"reserved name", "[infra.secrets]\nimage = \"x\"\n", Problem{"infra.secrets", `name "secrets" is reserved`}},
		{"reserved proteus", "[mocks.proteus]\nspec = \"s.yaml\"\n", Problem{"mocks.proteus", `name "proteus" is reserved`}},
		{"reserved up", "[services.up]\npath = \".\"\nrun = \"x\"\n", Problem{"services.up", `name "up" is reserved`}},
		{"service missing path", "[services.api]\nrun = \"x\"\n", Problem{"services.api.path", "required"}},
		{"service missing run", "[services.api]\npath = \".\"\n", Problem{"services.api.run", "required"}},
		{"service path not a directory", "[services.api]\npath = \"nope\"\nrun = \"x\"\n", Problem{"services.api.path", "directory not found: {dir}/nope"}},
		{"unknown need", svc + "needs = [\"ghost\"]\n", Problem{"services.api.needs", `unknown component "ghost"`}},
		{"dependency cycle", "[services.b]\npath = \".\"\nrun = \"x\"\nneeds = [\"c\"]\n[services.c]\npath = \".\"\nrun = \"x\"\nneeds = [\"a\"]\n[services.a]\npath = \".\"\nrun = \"x\"\nneeds = [\"b\"]\n", Problem{"services.a.needs", "dependency cycle: a -> b -> c -> a"}},
		{"self cycle", svc + "needs = [\"api\"]\n", Problem{"services.api.needs", "dependency cycle: api -> api"}},
		{"unknown component ref", svc + "env.X = \"{{ghost.url}}\"\n", Problem{"services.api.env.X", "unknown reference {{ghost.url}}"}},
		{"unknown secret", svc + "env.X = \"{{secrets.nope}}\"\n", Problem{"services.api.env.X", "unknown reference {{secrets.nope}}"}},
		{"unknown field", "[infra.db]\nimage = \"x\"\nport = 1\n" + svc + "env.X = \"{{db.host}}\"\n", Problem{"services.api.env.X", "unknown reference {{db.host}}"}},
		{"bare port without port", "[services.api]\npath = \".\"\nrun = \"x {{port}}\"\n", Problem{"services.api.run", "unknown reference {{port}}"}},
		{"bare url without port", svc + "ready = \"{{url}}\"\n", Problem{"services.api.ready", "unknown reference {{url}}"}},
		{"url of portless service", "[services.w]\npath = \".\"\nrun = \"x\"\n" + svc + "env.X = \"{{w.url}}\"\n", Problem{"services.api.env.X", "unknown reference {{w.url}}"}},
		{"infra url without url", "[infra.db]\nimage = \"x\"\nport = 1\n" + svc + "env.X = \"{{db.url}}\"\n", Problem{"services.api.env.X", "unknown reference {{db.url}}"}},
		{"infra url references a url", "[infra.db]\nimage = \"x\"\nurl = \"{{other.url}}\"\n[infra.other]\nimage = \"x\"\nurl = \"u\"\n", Problem{"infra.db.url", "{{other.url}}: an infra url cannot reference a url"}},
		{"infra url references its own url", "[infra.db]\nimage = \"x\"\nurl = \"{{url}}\"\n", Problem{"infra.db.url", "{{url}}: an infra url cannot reference a url"}},
		{"infra bare url without url", "[infra.db]\nimage = \"x\"\nport = 1\nenv.X = \"{{url}}\"\n", Problem{"infra.db.env.X", "unknown reference {{url}}"}},
		{"template syntax", svc + "env.X = \"{{ \"\n", Problem{"services.api.env.X", `unterminated "{{" at offset 0`}},
		{"port of portless service", "[services.w]\npath = \".\"\nrun = \"x\"\n" + svc + "env.X = \"{{w.port}}\"\n", Problem{"services.api.env.X", "{{w.port}}: w has no port"}},
		{"port of mock", "[mocks.m]\nspec = \"s.yaml\"\n" + svc + "env.X = \"{{m.port}}\"\n", Problem{"services.api.env.X", "{{m.port}}: m has no port"}},
		{"port too high", "[services.api]\npath = \".\"\nrun = \"x\"\nport = 70000\n", Problem{"services.api.port", "must be between 1 and 65535"}},
		{"port negative", "[infra.db]\nimage = \"x\"\nport = -1\n", Problem{"infra.db.port", "must be between 1 and 65535"}},
		{"port clash", "[services.api]\npath = \".\"\nrun = \"x\"\nport = 5432\n[infra.postgres]\nimage = \"x\"\nport = 5432\n", Problem{"services.api.port", "port 5432 is also used by infra.postgres.port"}},
		{"proteus port clash", "[proteus]\nport = 3000\n[mocks.m]\nspec = \"s.yaml\"\n[services.api]\npath = \".\"\nrun = \"x\"\nport = 3000\n", Problem{"services.api.port", "port 3000 is also used by proteus.port"}},
		{"infra missing image", "[infra.db]\nport = 1\n", Problem{"infra.db.image", "required"}},
		{"mock missing spec", "[mocks.m]\n", Problem{"mocks.m.spec", "required"}},
		{"mock spec not found", "[mocks.m]\nspec = \"s.yaml\"\n", Problem{"mocks.m.spec", "file not found: {dir}/s.yaml"}},
		{"mock overlay not found", "[mocks.m]\nspec = \"s.yaml\"\noverlay = \"o.yaml\"\n", Problem{"mocks.m.overlay", "file not found: {dir}/o.yaml"}},
		{"mock seed not found", "[mocks.m]\nspec = \"s.yaml\"\nseed = \"seed.json\"\n", Problem{"mocks.m.seed", "file not found: {dir}/seed.json"}},
		{"mock handlers not found", "[mocks.m]\nspec = \"present.yaml\"\noverlay = \"present.yaml\"\nhandlers = \"h.py\"\n", Problem{"mocks.m.handlers", "file not found: {dir}/h.py"}},
		{"mock handlers not python", "[mocks.m]\nspec = \"present.yaml\"\noverlay = \"present.yaml\"\nhandlers = \"present.yaml\"\n", Problem{"mocks.m.handlers", "must be a .py file"}},
		{"mock handlers without overlay", "[mocks.m]\nspec = \"present.yaml\"\nhandlers = \"present.py\"\n", Problem{"mocks.m.handlers", "needs an overlay, which names the handlers"}},
		{"hosted backend", "[mocks.m]\nbackend = \"hosted\"\nspec = \"s.yaml\"\n", Problem{"mocks.m.backend", `"hosted" is not available yet; use "local"`}},
		{"mocks without engine image", "[mocks.m]\nspec = \"present.yaml\"\n", Problem{"proteus.image", unpublishedEngine}},
		{"unknown backend", "[mocks.m]\nbackend = \"cloud\"\nspec = \"s.yaml\"\n", Problem{"mocks.m.backend", `must be "local"`}},
		{"profile member not a service", "[infra.db]\nimage = \"x\"\n[profiles]\nfull = [\"db\"]\n", Problem{"profiles.full", `unknown service "db"`}},
		{"unknown default profile", "[profiles]\ndefault = \"nope\"\n", Problem{"profiles.default", `unknown profile "nope"`}},
		{"step missing name", svc + "[[services.api.setup]]\nrun = \"x\"\n", Problem{"services.api.setup[0].name", "required"}},
		{"step bad name", svc + "[[services.api.setup]]\nname = \"Install!\"\nrun = \"x\"\n", Problem{"services.api.setup[0].name", "must match [a-z0-9][a-z0-9_-]*"}},
		{"step duplicate name", svc + "[[services.api.setup]]\nname = \"install\"\nrun = \"x\"\n[[services.api.setup]]\nname = \"install\"\nrun = \"y\"\n", Problem{"services.api.setup[1].name", `name "install" is already used by setup[0]`}},
		{"step missing run", svc + "[[services.api.setup]]\nname = \"install\"\n", Problem{"services.api.setup[0].run", "required"}},
		{"step unknown reference", svc + "[[services.api.setup]]\nname = \"install\"\nrun = \"{{nope.url}}\"\n", Problem{"services.api.setup[0].run", "unknown reference {{nope.url}}"}},
		{"step bare port without port", svc + "[[services.api.setup]]\nname = \"install\"\nrun = \"x {{port}}\"\n", Problem{"services.api.setup[0].run", "unknown reference {{port}}"}},
		{"step absolute input", svc + "[[services.api.setup]]\nname = \"install\"\nrun = \"x\"\ninputs = [\"/abs/*.py\"]\n", Problem{"services.api.setup[0].inputs[0]", "must be relative to the service path"}},
		{"step invalid glob", svc + "[[services.api.setup]]\nname = \"install\"\nrun = \"x\"\ninputs = [\"ok\", \"[bad\"]\n", Problem{"services.api.setup[0].inputs[1]", "invalid glob: [bad"}},
		{"step empty input", svc + "[[services.api.setup]]\nname = \"install\"\nrun = \"x\"\ninputs = [\"\"]\n", Problem{"services.api.setup[0].inputs[0]", "must not be empty"}},
		{"secret with both sources", "[secrets]\nk = { generate = \"hex32\", command = \"x\" }\n", Problem{"secrets.k", "set generate or command, not both"}},
		{"secret empty command", "[secrets]\nk = { command = \"\" }\n", Problem{"secrets.k.command", "must not be empty"}},
		{"bad secret generator", "[secrets]\nk = { generate = \"uuid\" }\n", Problem{"secrets.k.generate", `must be "hex32"`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			content := tt.toml
			if !strings.Contains(content, "[stack]") && tt.name != "missing stack name" {
				content = "[stack]\nname = \"x\"\n" + content
			}
			path := writeStack(t, dir, content)
			touch(t, filepath.Join(dir, "present.yaml"))
			touch(t, filepath.Join(dir, "present.py"))

			_, err := Load(path)

			want := tt.want
			want.Message = strings.ReplaceAll(want.Message, "{dir}", dir)
			require.Error(t, err)
			assert.Contains(t, problemsOf(t, err), want)
		})
	}
}

func TestValidateStackWithoutMocksNeedsNoEngineImage(t *testing.T) {
	path := writeStack(t, t.TempDir(), "[stack]\nname = \"x\"\n[infra.db]\nimage = \"postgres:17\"\n")

	_, err := Load(path)

	require.NoError(t, err)
}

func TestValidateAcceptsLegalReferences(t *testing.T) {
	dir := t.TempDir()
	path := writeStack(t, dir, `
[stack]
name = "x"
[secrets]
k = { generate = "hex32" }
[services.api]
path = "."
run = "serve {{port}} {{url}} {{secrets.k}} {{env.ANYTHING}} {{db.url}} {{db.port}} {{m.url}}"
port = 8000
needs = ["db", "m"]
[infra.db]
image = "x"
port = 5432
url = "postgres://h:{{port}}/{{secrets.k}}{{env.DB}}"
[proteus]
image = "proteus-engine:local"
[mocks.m]
spec = "s.yaml"
`)
	touch(t, filepath.Join(dir, "s.yaml"))

	_, err := Load(path)

	require.NoError(t, err)
}

func TestValidateReportsAllProblemsAtOnce(t *testing.T) {
	dir := t.TempDir()
	path := writeStack(t, dir, `
[stack]
name = "x"
[services.api]
path = "missing"
run = "x"
needs = ["ghost"]
[infra.db]
unknown_key = 1
`)

	_, err := Load(path)

	assert.Equal(t, []Problem{
		{"infra.db.image", "required"},
		{"infra.db.unknown_key", "unknown key"},
		{"services.api.needs", `unknown component "ghost"`},
		{"services.api.path", "directory not found: " + filepath.Join(dir, "missing")},
	}, problemsOf(t, err))
}

func TestValidateAcceptsSetupStepsAndSecretShapes(t *testing.T) {
	dir := t.TempDir()
	path := writeStack(t, dir, `
[stack]
name = "x"

[secrets]
gen = { generate = "hex32" }
cmd = { command = "gh auth token" }
manual = {}

[services.api]
path = "."
run = "serve {{port}}"
port = 8000
env.TOKEN = "{{secrets.cmd}}"

[[services.api.setup]]
name = "install"
run = "npm ci --token {{secrets.manual}} --port {{port}}"
inputs = ["package-lock.json", "**/migrations/*.py", ".venv/lib/**/*.py"]
`)

	_, err := Load(path)

	require.NoError(t, err)
}
