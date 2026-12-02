//go:build unix

package session

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/oneroar/proteus/internal/stack"
)

// chain is web -> backend -> auth, with backend also needing infra db and
// mock greeter, admin -> auth, and portal -> ext -> auth.
func chain() stack.Stack {
	return stack.Stack{
		Services: map[string]stack.Service{
			"web":     {Needs: []string{"backend"}, Env: map[string]string{"API": "{{backend.url}}"}},
			"backend": {Needs: []string{"auth", "db", "greeter"}, Run: "serve --port {{web.port}}"},
			"auth":    {Env: map[string]string{"CALLBACK": "{{admin.url}}/cb", "SELF": "{{port}}"}},
			"admin":   {Needs: []string{"auth"}},
			"portal":  {Needs: []string{"ext"}},
			"ext":     {Needs: []string{"auth"}},
		},
		Infra: map[string]stack.Infra{"db": {}},
		Mocks: map[string]stack.Mock{"greeter": {}},
	}
}

func TestLaunchSet(t *testing.T) {
	st := chain()
	tests := []struct {
		name   string
		status map[string]string
		wanted []string
		want   map[string]string
	}{
		{"absent needs start for the first requester", map[string]string{"auth": "absent", "backend": "absent"},
			[]string{"admin", "web"}, map[string]string{"admin": "", "web": "", "auth": "admin", "backend": "web"}},
		{"running needs are walked through, not started", map[string]string{"auth": "stopped", "backend": "ready"},
			[]string{"web"}, map[string]string{"web": "", "auth": "web"}},
		{"a requested need is its own requester", map[string]string{"auth": "absent", "backend": "absent"},
			[]string{"web", "backend"}, map[string]string{"web": "", "backend": "", "auth": "web"}},
		{"exited needs start", map[string]string{"auth": "ready", "backend": "exited (code 1)"},
			[]string{"web"}, map[string]string{"web": "", "backend": "web"}},
		{"external needs are left alone", map[string]string{"auth": "external", "backend": "ready"},
			[]string{"web"}, map[string]string{"web": ""}},
		{"the needs of an external service are its own", map[string]string{"ext": "external", "auth": "absent"},
			[]string{"portal"}, map[string]string{"portal": ""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, launchSet(st, tt.status, tt.wanted))
		})
	}
}

func TestBlockedBy(t *testing.T) {
	st := chain()
	assert.Equal(t, "", blockedBy(st, "web", map[string]string{}))
	assert.Equal(t, "db down", blockedBy(st, "web", map[string]string{"db": "db down"}))
	assert.Equal(t, "engine down", blockedBy(st, "web", map[string]string{"proteus": "engine down"}), "a mock stands for the engine")
	assert.Equal(t, "port", blockedBy(st, "web", map[string]string{"auth": "port"}))
	assert.Equal(t, "own port", blockedBy(st, "web", map[string]string{"web": "own port", "auth": "port"}))
	assert.Equal(t, "", blockedBy(st, "admin", map[string]string{"db": "db down"}))
}

func TestStaleReferences(t *testing.T) {
	st := chain()
	assert.Equal(t, []staleRef{{"backend", "web"}, {"auth", "admin"}},
		staleReferences(st, []string{"backend", "auth"}, []string{"admin", "web"}), "url and port references count; bare ones address self")
	assert.Empty(t, staleReferences(st, []string{"web"}, []string{"admin"}))
}
