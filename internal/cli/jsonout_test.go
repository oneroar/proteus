package cli

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/stack"
)

func marshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

func TestCheckJSONBuilder(t *testing.T) {
	ok, handled := checkJSON("a.toml", nil, nil)
	assert.True(t, handled)
	assert.JSONEq(t, `{"ok":true,"file":"a.toml","problems":[],"warnings":[]}`, marshal(t, ok))

	bad, handled := checkJSON("a.toml", &stack.Errors{Problems: []stack.Problem{{Path: "x", Message: "m"}, {Message: "whole"}}}, nil)
	assert.True(t, handled)
	assert.JSONEq(t, `{"ok":false,"file":"a.toml","problems":[{"path":"x","message":"m"},{"path":"","message":"whole"}],"warnings":[]}`, marshal(t, bad))

	_, handled = checkJSON("a.toml", errors.New("permission denied"), nil)
	assert.False(t, handled)
}

func TestStatusJSONBuilder(t *testing.T) {
	rows := []statusRow{
		{"backend", kindService, "ready", 8000, 42},
		{"proteus", kindMock, "absent", 0, 0},
	}
	assert.JSONEq(t, `{"running":true,"stack":"demo","components":[`+
		`{"name":"backend","kind":"service","state":"ready","port":8000,"pid":42},`+
		`{"name":"proteus","kind":"mock","state":"absent","port":null,"pid":null}]}`, marshal(t, statusJSON("demo", true, rows)))
	assert.JSONEq(t, `{"running":false,"stack":"demo"}`, marshal(t, statusJSON("demo", false, rows)))
}

func TestStatusJSONRunningWithoutComponents(t *testing.T) {
	assert.JSONEq(t, `{"running":true,"stack":"demo","components":[]}`, marshal(t, statusJSON("demo", true, nil)))
}

func TestPlanJSONBuilder(t *testing.T) {
	p := plan.Plan{
		Order:  []string{"db-admin", "backend", "worker"},
		States: map[string]plan.State{"backend": plan.Selected, "worker": plan.Selected, "db-admin": plan.External},
	}
	r := plan.Resolution{Services: []plan.ResolvedService{
		{Name: "db-admin", External: true, Port: 9000},
		{Name: "backend", Command: "run", Dir: "/d", Port: 8000, Ready: "http://x", Env: map[string]string{"A": "b"}},
		{Name: "worker", Command: "work", Dir: "/d"},
	}}
	assert.JSONEq(t, `{"profile":"","order":["db-admin","backend","worker"],`+
		`"states":{"backend":"selected","worker":"selected","db-admin":"external"},`+
		`"infra":[],"mocks":[],"warnings":[],"services":[`+
		`{"name":"backend","command":"run","dir":"/d","port":8000,"url":"http://127.0.0.1:8000","ready":"http://x","env":{"A":"b"},"setup":[]},`+
		`{"name":"worker","command":"work","dir":"/d","port":null,"url":null,"ready":"","env":{},"setup":[]}]}`,
		marshal(t, planJSON(p, r, nil)))
}
