package plan

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oneroar/proteus/internal/stack"
)

// acmeStack extends spec() with the commands, env and infra urls of the Acme
// example.
func acmeStack() stack.Stack {
	s := spec()
	s.Proteus = stack.Proteus{Port: 8080}
	s.Secrets = map[string]stack.SecretSpec{"jwt_signing_key": {Generate: "hex32"}}
	s.Infra = map[string]stack.Infra{"postgres": {
		Name: "postgres", Image: "postgres:16", Port: 5432, ContainerPort: 5432,
		URL:     "postgres://acme:acme@127.0.0.1:{{port}}/acme",
		Env:     map[string]string{"POSTGRES_PASSWORD": "acme"},
		Volumes: []string{"pgdata:/var/lib/postgresql/data"},
	}}
	s.Services = map[string]stack.Service{
		"backend": {
			Name: "backend", Path: "/src/backend", Port: 8000, Needs: []string{"postgres", "resend"},
			Run:          "poetry run python manage.py runserver 127.0.0.1:{{port}}",
			Ready:        "{{url}}/health/",
			ReadyTimeout: 30 * time.Second,
			Env: map[string]string{
				"DATABASE_URL":    "{{postgres.url}}",
				"RESEND_BASE_URL": "{{resend.url}}",
				"JWT_SIGNING_KEY": "{{secrets.jwt_signing_key}}",
			},
		},
		"worker": {Name: "worker", Path: "/src/backend", Run: "poetry run worker", Needs: []string{"postgres", "backend"}},
		"web": {
			Name: "web", Path: "/src/web", Port: 3000, Run: "npm run dev -- -p {{port}}", Needs: []string{"backend"},
			Env: map[string]string{"NEXT_PUBLIC_API_URL": "{{backend.url}}"},
		},
	}
	return s
}

var inputs = Inputs{Secrets: map[string]string{"jwt_signing_key": "abc"}}

func mustResolve(t *testing.T, p Plan, in Inputs) Resolution {
	t.Helper()
	res, err := Resolve(p, in)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return res
}

func service(t *testing.T, res Resolution, name string) ResolvedService {
	t.Helper()
	for _, s := range res.Services {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("service %q not resolved", name)
	return ResolvedService{}
}

func TestResolveDefault(t *testing.T) {
	res := mustResolve(t, mustSelect(t, acmeStack(), nil, nil), inputs)

	backend := service(t, res, "backend")
	want := map[string]string{
		"Command": "poetry run python manage.py runserver 127.0.0.1:8000",
		"Ready":   "http://127.0.0.1:8000/health/",
		"Dir":     "/src/backend",
	}
	got := map[string]string{"Command": backend.Command, "Ready": backend.Ready, "Dir": backend.Dir}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("backend = %v, want %v", got, want)
	}
	wantEnv := map[string]string{
		"DATABASE_URL":    "postgres://acme:acme@127.0.0.1:5432/acme",
		"RESEND_BASE_URL": "http://127.0.0.1:8080/resend",
		"JWT_SIGNING_KEY": "abc",
	}
	if !reflect.DeepEqual(backend.Env, wantEnv) {
		t.Errorf("backend env = %v, want %v", backend.Env, wantEnv)
	}
	if backend.Port != 8000 || backend.ReadyTimeout != 30*time.Second || backend.External {
		t.Errorf("backend = %+v", backend)
	}

	names := make([]string, len(res.Services))
	for i, s := range res.Services {
		names[i] = s.Name
	}
	assertStrings(t, "service order", names, []string{"backend", "web", "worker"})

	if len(res.Infra) != 1 {
		t.Fatalf("Infra = %+v", res.Infra)
	}
	pg := res.Infra[0]
	if pg.URL != "postgres://acme:acme@127.0.0.1:5432/acme" || pg.Image != "postgres:16" ||
		pg.Port != 5432 || pg.ContainerPort != 5432 || pg.Env["POSTGRES_PASSWORD"] != "acme" ||
		!reflect.DeepEqual(pg.Volumes, []string{"pgdata:/var/lib/postgresql/data"}) {
		t.Errorf("postgres = %+v", pg)
	}
}

func TestResolveAbsentIsEmpty(t *testing.T) {
	res := mustResolve(t, mustSelect(t, acmeStack(), []string{"web-only"}, nil), inputs)
	if got := service(t, res, "web").Env["NEXT_PUBLIC_API_URL"]; got != "" {
		t.Errorf("NEXT_PUBLIC_API_URL = %q, want empty", got)
	}
}

func TestResolveExternalStillResolves(t *testing.T) {
	res := mustResolve(t, mustSelect(t, acmeStack(), []string{"web"}, []string{"backend"}), inputs)
	if got := service(t, res, "web").Env["NEXT_PUBLIC_API_URL"]; got != "http://127.0.0.1:8000" {
		t.Errorf("NEXT_PUBLIC_API_URL = %q", got)
	}
	if !service(t, res, "backend").External || service(t, res, "web").External {
		t.Error("External flags wrong")
	}
}

func TestResolveEnvPassthrough(t *testing.T) {
	s := acmeStack()
	web := s.Services["web"]
	web.Env = map[string]string{"A": "{{env.HOME}}", "B": "{{env.MISSING}}"}
	s.Services["web"] = web

	res := mustResolve(t, mustSelect(t, s, []string{"web-only"}, nil), Inputs{Environ: map[string]string{"HOME": "/h"}})

	env := service(t, res, "web").Env
	if env["A"] != "/h" || env["B"] != "" {
		t.Errorf("env = %v", env)
	}
}

func TestResolveMissingSecret(t *testing.T) {
	_, err := Resolve(mustSelect(t, acmeStack(), nil, nil), Inputs{})
	if err == nil || !strings.Contains(err.Error(), `secret "jwt_signing_key" has no value`) {
		t.Errorf("error = %v", err)
	}
}

func TestResolveInfraURLWithSecretAndEnv(t *testing.T) {
	s := acmeStack()
	pg := s.Infra["postgres"]
	pg.URL = "postgres://{{env.USER}}:{{secrets.jwt_signing_key}}@127.0.0.1:{{port}}/db"
	pg.Env = map[string]string{"SELF": "{{url}}"}
	s.Infra["postgres"] = pg
	p := mustSelect(t, s, nil, nil)

	res := mustResolve(t, p, Inputs{Secrets: inputs.Secrets, Environ: map[string]string{"USER": "me"}})

	want := "postgres://me:abc@127.0.0.1:5432/db"
	if res.Infra[0].URL != want || res.Infra[0].Env["SELF"] != want {
		t.Errorf("infra = %+v", res.Infra[0])
	}
	if got := service(t, res, "backend").Env["DATABASE_URL"]; got != want {
		t.Errorf("DATABASE_URL = %q", got)
	}
}

func TestResolveInfraURLCannotReferenceURL(t *testing.T) {
	s := acmeStack()
	pg := s.Infra["postgres"]
	pg.URL = "{{backend.url}}"
	s.Infra["postgres"] = pg

	_, err := Resolve(mustSelect(t, s, nil, nil), inputs)

	if err == nil || !strings.Contains(err.Error(), "an infra url cannot reference a url") {
		t.Errorf("error = %v", err)
	}
}

func TestURL(t *testing.T) {
	p := mustSelect(t, acmeStack(), []string{"web"}, []string{"backend"})
	tests := []struct{ name, want string }{
		{"web", "http://127.0.0.1:3000"},
		{"backend", "http://127.0.0.1:8000"},
		{"worker", ""},
		{"postgres", "postgres://acme:acme@127.0.0.1:5432/acme"},
		{"resend", "http://127.0.0.1:8080/resend"},
		{"nope", ""},
	}
	for _, tt := range tests {
		got, err := URL(p, inputs, tt.name)
		if err != nil || got != tt.want {
			t.Errorf("URL(%q) = %q, %v; want %q", tt.name, got, err, tt.want)
		}
	}
	got, err := URL(mustSelect(t, acmeStack(), []string{"web-only"}, nil), inputs, "backend")
	if err != nil || got != "" {
		t.Errorf("URL(absent backend) = %q, %v; want empty", got, err)
	}
}

func TestURLWithSecretInInfraURL(t *testing.T) {
	s := acmeStack()
	pg := s.Infra["postgres"]
	pg.URL = "postgres://acme:{{secrets.jwt_signing_key}}@127.0.0.1:{{port}}/acme"
	s.Infra["postgres"] = pg
	p := mustSelect(t, s, nil, nil)

	for name, want := range map[string]string{
		"postgres": "postgres://acme:abc@127.0.0.1:5432/acme",
		"web":      "http://127.0.0.1:3000",
	} {
		got, err := URL(p, inputs, name)
		if err != nil || got != want {
			t.Errorf("URL(%q) = %q, %v; want %q", name, got, err, want)
		}
	}
	got, err := URL(p, Inputs{}, "web")
	if err != nil || got != "http://127.0.0.1:3000" {
		t.Errorf("URL(web) without secrets = %q, %v", got, err)
	}
	if _, err := URL(p, Inputs{}, "postgres"); err == nil || !strings.Contains(err.Error(), `secret "jwt_signing_key" has no value`) {
		t.Errorf("URL(postgres) without secrets error = %v", err)
	}
}

func TestResolveIsPure(t *testing.T) {
	p := mustSelect(t, acmeStack(), nil, nil)
	before := mustSelect(t, acmeStack(), nil, nil)

	first := mustResolve(t, p, inputs)
	second := mustResolve(t, p, inputs)

	if !reflect.DeepEqual(first, second) {
		t.Error("two resolutions differ")
	}
	if !reflect.DeepEqual(p, before) {
		t.Error("plan was mutated")
	}

	first.Services[0].Env["JWT_SIGNING_KEY"] = "changed"
	first.Infra[0].Volumes[0] = "changed"
	first.Infra[0].Env["POSTGRES_PASSWORD"] = "changed"
	if !reflect.DeepEqual(p, before) {
		t.Error("mutating the resolution changed the plan")
	}
}

func setupStack() stack.Stack {
	s := acmeStack()
	backend := s.Services["backend"]
	backend.Setup = []stack.SetupStep{
		{Name: "install", Run: "poetry install", Inputs: []string{"poetry.lock"}},
		{Name: "migrate", Run: "manage.py migrate --database {{postgres.url}} --port {{port}}"},
		{Name: "seed", Run: "seed --key {{secrets.jwt_signing_key}}"},
	}
	s.Services["backend"] = backend
	return s
}

func TestResolveSetupSteps(t *testing.T) {
	s := setupStack()
	res := mustResolve(t, mustSelect(t, s, nil, nil), inputs)

	got := service(t, res, "backend").Setup

	want := []stack.SetupStep{
		{Name: "install", Run: "poetry install", Inputs: []string{"poetry.lock"}},
		{Name: "migrate", Run: "manage.py migrate --database postgres://acme:acme@127.0.0.1:5432/acme --port 8000"},
		{Name: "seed", Run: "seed --key abc"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Setup = %#v, want %#v", got, want)
	}
	got[0].Inputs[0] = "mutated"
	if s.Services["backend"].Setup[0].Inputs[0] != "poetry.lock" {
		t.Fatal("resolved Inputs share memory with the stack")
	}
	if web := service(t, res, "web").Setup; web != nil {
		t.Fatalf("web Setup = %#v, want nil", web)
	}
}

func TestResolveExternalHasNoSetup(t *testing.T) {
	res := mustResolve(t, mustSelect(t, setupStack(), []string{"web"}, []string{"backend"}), inputs)

	if got := service(t, res, "backend").Setup; got != nil {
		t.Fatalf("external Setup = %#v, want nil", got)
	}
}

func TestResolveSetupMissingSecret(t *testing.T) {
	_, err := Resolve(mustSelect(t, setupStack(), nil, nil), Inputs{Secrets: map[string]string{}})

	want := `services.backend.env.JWT_SIGNING_KEY: secrets.jwt_signing_key: secret "jwt_signing_key" has no value`
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %s", err, want)
	}

	s := setupStack()
	backend := s.Services["backend"]
	delete(backend.Env, "JWT_SIGNING_KEY")
	s.Services["backend"] = backend
	_, err = Resolve(mustSelect(t, s, nil, nil), Inputs{Secrets: map[string]string{}})

	want = `services.backend.setup[2].run: secrets.jwt_signing_key: secret "jwt_signing_key" has no value`
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %s", err, want)
	}
}
