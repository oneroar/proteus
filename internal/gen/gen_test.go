package gen

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"

	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/stack"
)

var update = flag.Bool("update", false, "rewrite golden files")

const (
	stackDir   = "/stacks/acme"
	configPath = "/stacks/acme/.proteus/acme/proteus/proteus.toml"
)

// acmeStack is the Acme example with absolute paths under a fixed stack dir,
// so golden files are machine-independent.
func acmeStack() stack.Stack {
	seed := 7
	strict := true
	return stack.Stack{
		Name: "acme", Dir: stackDir, File: stackDir + "/proteus.stack.toml",
		Proteus: stack.Proteus{Image: "ghcr.io/oneroar/proteus-engine:0.2", Port: 8080},
		Infra: map[string]stack.Infra{
			"postgres": {
				Name: "postgres", Image: "postgres:16", Port: 5432, ContainerPort: 5432,
				Healthcheck: "pg_isready -U acme",
				URL:         "postgres://acme:acme@127.0.0.1:{{port}}/acme",
				Env:         map[string]string{"POSTGRES_USER": "acme", "POSTGRES_PASSWORD": "acme", "POSTGRES_DB": "acme"},
				Volumes:     []string{"pgdata:/var/lib/postgresql/data"},
			},
			"redis": {Name: "redis", Image: "redis:7", Port: 6380, ContainerPort: 6379},
		},
		Mocks: map[string]stack.Mock{
			"resend": {
				Name: "resend", Backend: "local",
				Spec:     stackDir + "/mocks/resend/openapi.json",
				Overlay:  stackDir + "/mocks/resend/overlay.yaml",
				Seed:     stackDir + "/mocks/resend/seed.json",
				Handlers: stackDir + "/mocks/resend/handlers.py",
			},
			"stripe": {
				Name: "stripe", Backend: "local",
				Spec:       "/opt/specs/stripe.json",
				SeedRandom: &seed, Strict: &strict,
			},
		},
		Services: map[string]stack.Service{
			"backend": {Name: "backend", Path: stackDir + "/backend", Port: 8000, Needs: []string{"postgres", "redis", "resend", "stripe"}, ReadyTimeout: time.Minute},
			"web":     {Name: "web", Path: stackDir + "/web", Port: 3000, Needs: []string{"backend"}, ReadyTimeout: time.Minute},
		},
	}
}

func mustPlan(t *testing.T, s stack.Stack, args ...string) (plan.Plan, plan.Resolution) {
	t.Helper()
	p, err := plan.Select(s, args, nil)
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	r, err := plan.Resolve(p, plan.Inputs{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return p, r
}

// assertGolden compares got with testdata/<name>, rewriting it under -update.
func assertGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with -update): %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from golden:\n%s", name, lineDiff(string(want), string(got)))
	}
}

func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	var b strings.Builder
	for i := 0; i < max(len(w), len(g)); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl {
			fmt.Fprintf(&b, "line %d:\n- %s\n+ %s\n", i+1, wl, gl)
		}
	}
	return b.String()
}

func TestComposeAcme(t *testing.T) {
	p, r := mustPlan(t, acmeStack())
	out, err := Compose(p, r, configPath)
	if err != nil {
		t.Fatal(err)
	}
	assertGolden(t, "acme.golden.yaml", out)
}

func TestComposeNoMocks(t *testing.T) {
	s := acmeStack()
	s.Mocks = nil
	s.Services = map[string]stack.Service{"backend": {Name: "backend", Port: 8000, Needs: []string{"postgres"}}}
	p, r := mustPlan(t, s)
	out, err := Compose(p, r, configPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Services map[string]any `yaml:"services"`
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc.Services["proteus"]; ok {
		t.Error("proteus service present without mocks")
	}
	if _, ok := doc.Services["postgres"]; !ok {
		t.Error("postgres service missing")
	}
}

func TestComposeInfraWithoutPortHasNoPortMapping(t *testing.T) {
	s := acmeStack()
	s.Mocks = nil
	s.Infra = map[string]stack.Infra{"worker": {Name: "worker", Image: "busybox:1"}}
	s.Services = map[string]stack.Service{"backend": {Name: "backend", Port: 8000, Needs: []string{"worker"}}}
	p, r := mustPlan(t, s)
	out, err := Compose(p, r, configPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "services:\n  worker:\n    image: busybox:1\n"
	if string(out) != want {
		t.Errorf("compose:\n%s\nwant:\n%s", out, want)
	}
}

func spacesStack() stack.Stack {
	return stack.Stack{
		Name: "spaces", Dir: "/stacks/my stack",
		Proteus: stack.Proteus{Image: "ghcr.io/oneroar/proteus-engine:0.2", Port: 8080},
		Infra: map[string]stack.Infra{"db": {
			Name: "db", Image: "postgres:16", Port: 5432, ContainerPort: 5432,
			Volumes: []string{"./my data:/data", "named:/var/lib/db", "/abs/dir:/abs:ro"},
		}},
		Mocks: map[string]stack.Mock{"resend": {
			Name: "resend", Spec: "/stacks/my stack/my specs/x.json", Seed: "/stacks/my stack/my specs/x.json",
		}},
		Services: map[string]stack.Service{"app": {Name: "app", Port: 8000, Needs: []string{"db", "resend"}}},
	}
}

func TestComposeSpaces(t *testing.T) {
	p, r := mustPlan(t, spacesStack())
	out, err := Compose(p, r, "/stacks/my stack/.proteus/spaces/proteus/proteus.toml")
	if err != nil {
		t.Fatal(err)
	}
	assertGolden(t, "spaces.golden.yaml", out)

	var doc struct {
		Services map[string]struct {
			Volumes []string `yaml:"volumes"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if got := doc.Services["db"].Volumes[0]; got != "/stacks/my stack/my data:/data" {
		t.Errorf("db bind = %q", got)
	}
	want := "/stacks/my stack/my specs/x.json:/config/mocks/resend/spec-x.json:ro"
	if got := doc.Services["proteus"].Volumes[1]; got != want {
		t.Errorf("proteus spec mount = %q, want %q", got, want)
	}
}

func TestComposeExpandsHome(t *testing.T) {
	t.Setenv("HOME", "/home/dev")
	s := spacesStack()
	s.Infra = map[string]stack.Infra{"db": {Name: "db", Image: "x", Port: 1, ContainerPort: 1, Volumes: []string{"~/data:/data"}}}
	s.Mocks = nil
	s.Services = map[string]stack.Service{"app": {Name: "app", Needs: []string{"db"}}}
	p, r := mustPlan(t, s)
	out, err := Compose(p, r, configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "/home/dev/data:/data") {
		t.Errorf("home not expanded:\n%s", out)
	}
}

func TestProteusConfigAcme(t *testing.T) {
	p, _ := mustPlan(t, acmeStack())
	out, err := ProteusConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	assertGolden(t, "acme.golden.toml", out)
}

func TestProteusConfigMatchesEngineSchema(t *testing.T) {
	p, _ := mustPlan(t, acmeStack())
	out, err := ProteusConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	md, err := toml.Decode(string(out), &cfg)
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"server.port": true}
	for _, name := range []string{"resend", "stripe"} {
		for _, k := range []string{"spec", "overlay", "seed", "prefix", "seed_random", "strict"} {
			allowed["providers."+name+"."+k] = true
		}
	}
	for _, k := range md.Keys() {
		key := k.String()
		if key == "server" || key == "providers" || key == "providers.resend" || key == "providers.stripe" {
			continue
		}
		if !allowed[key] {
			t.Errorf("key %q is not in the engine schema", key)
		}
	}
}
