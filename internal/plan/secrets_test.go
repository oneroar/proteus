package plan

import (
	"reflect"
	"testing"

	"github.com/oneroar/proteus/internal/stack"
)

func secretsStack() stack.Stack {
	s := acmeStack()
	s.Secrets = map[string]stack.SecretSpec{"jwt": {}, "pypi": {}, "worker_tok": {}, "db_pw": {}, "redis_pw": {}}
	backend := s.Services["backend"]
	backend.Env = map[string]string{"JWT": "{{secrets.jwt}}", "AGAIN": "{{secrets.jwt}}"}
	backend.Needs = []string{"postgres"}
	backend.Setup = []stack.SetupStep{{Name: "install", Run: "pip install --token {{secrets.pypi}}"}}
	s.Services["backend"] = backend
	worker := s.Services["worker"]
	worker.Env = map[string]string{"TOK": "{{secrets.worker_tok}}"}
	s.Services["worker"] = worker
	pg := s.Infra["postgres"]
	pg.URL = "postgres://u:{{secrets.db_pw}}@127.0.0.1:{{port}}/db"
	s.Infra["postgres"] = pg
	s.Infra["redis"] = stack.Infra{Name: "redis", Image: "redis", Env: map[string]string{"PW": "{{secrets.redis_pw}}"}}
	return s
}

func TestSecretRefsSelected(t *testing.T) {
	got := SecretRefs(mustSelect(t, secretsStack(), []string{"backend"}, nil))

	if want := []string{"db_pw", "jwt", "pypi"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("SecretRefs = %v, want %v", got, want)
	}
}

func TestSecretRefsExternal(t *testing.T) {
	got := SecretRefs(mustSelect(t, secretsStack(), []string{"web"}, []string{"backend"}))

	if want := []string{"db_pw", "jwt"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("SecretRefs = %v, want %v (no setup refs for an external service)", got, want)
	}
}

func TestSecretRefsNone(t *testing.T) {
	got := SecretRefs(mustSelect(t, spec(), nil, nil))

	if got == nil || len(got) != 0 {
		t.Fatalf("SecretRefs = %#v, want empty non-nil", got)
	}
}
