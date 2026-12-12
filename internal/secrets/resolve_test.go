package secrets

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oneroar/proteus/internal/stack"
)

// fakeRunner answers commands from a table and records every call.
type fakeRunner struct {
	out   map[string]string
	fail  map[string]string // command -> stderr; the command exits non-zero
	calls []string
}

func (f *fakeRunner) run(_ context.Context, dir, command string) (string, string, error) {
	f.calls = append(f.calls, command)
	if stderr, ok := f.fail[command]; ok {
		return "", stderr, errors.New("exit status 1")
	}
	return f.out[command], "", nil
}

func newResolver(t *testing.T, fr *fakeRunner, environ map[string]string) (Resolver, *int) {
	t.Helper()
	generated := 0
	return Resolver{
		File:    filepath.Join(t.TempDir(), ".proteus.env"),
		Dir:     t.TempDir(),
		Environ: environ,
		Run:     fr.run,
		Generate: func() (string, error) {
			generated++
			return "generated", nil
		},
	}, &generated
}

var specs = map[string]stack.SecretSpec{
	"npm_token":  {Command: "gh auth token"},
	"jwt":        {Generate: "hex32"},
	"pypi_token": {},
}

func TestResolveOrder(t *testing.T) {
	fr := &fakeRunner{out: map[string]string{"gh auth token": "from-command"}}
	r, _ := newResolver(t, fr, map[string]string{"npm_token": "from-shell"})
	require.NoError(t, AppendFile(r.File, map[string]string{"npm_token": "from-file", "pypi_token": "file-only"}))

	res, err := r.Resolve(context.Background(), specs, []string{"npm_token", "pypi_token"})

	require.NoError(t, err)
	assert.Equal(t, map[string]string{"npm_token": "from-shell", "pypi_token": "file-only"}, res.Values)
	assert.Empty(t, res.Failed)
	assert.Empty(t, fr.calls)
}

func TestResolveCommandPersists(t *testing.T) {
	fr := &fakeRunner{out: map[string]string{"gh auth token": "tok\n"}}
	r, _ := newResolver(t, fr, nil)

	first, err := r.Resolve(context.Background(), specs, []string{"npm_token"})
	require.NoError(t, err)
	second, err := r.Resolve(context.Background(), specs, []string{"npm_token"})
	require.NoError(t, err)

	assert.Equal(t, "tok", first.Values["npm_token"])
	assert.Equal(t, "tok", second.Values["npm_token"])
	assert.Equal(t, []string{"gh auth token"}, fr.calls)
	stored, err := ReadFile(r.File)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"npm_token": "tok"}, stored)
}

func TestResolveGeneratePersists(t *testing.T) {
	r, generated := newResolver(t, &fakeRunner{}, nil)

	_, err := r.Resolve(context.Background(), specs, []string{"jwt"})
	require.NoError(t, err)
	res, err := r.Resolve(context.Background(), specs, []string{"jwt"})
	require.NoError(t, err)

	assert.Equal(t, "generated", res.Values["jwt"])
	assert.Equal(t, 1, *generated)
}

func TestResolveOnlyNames(t *testing.T) {
	fr := &fakeRunner{out: map[string]string{"gh auth token": "tok"}}
	r, generated := newResolver(t, fr, nil)

	res, err := r.Resolve(context.Background(), specs, []string{"jwt"})

	require.NoError(t, err)
	assert.Equal(t, map[string]string{"jwt": "generated"}, res.Values)
	assert.Empty(t, fr.calls)
	assert.Equal(t, 1, *generated)
}

func TestResolveFailures(t *testing.T) {
	fr := &fakeRunner{
		out:  map[string]string{"empty": "  \n"},
		fail: map[string]string{"gh auth token": "line1\nnot logged in\n"},
	}
	r, _ := newResolver(t, fr, nil)
	all := map[string]stack.SecretSpec{
		"npm_token":  {Command: "gh auth token"},
		"blank":      {Command: "empty"},
		"pypi_token": {},
	}

	res, err := r.Resolve(context.Background(), all, []string{"npm_token", "blank", "pypi_token"})

	require.NoError(t, err)
	assert.Empty(t, res.Values)
	require.Len(t, res.Failed, 3)
	assert.EqualError(t, res.Failed["npm_token"], "secrets.npm_token: command \"gh auth token\" failed: line1\nnot logged in")
	assert.EqualError(t, res.Failed["blank"], `secrets.blank: command "empty" printed nothing`)
	assert.EqualError(t, res.Failed["pypi_token"], "secrets.pypi_token: not set; add pypi_token=… to "+r.File)
	_, statErr := os.Stat(r.File)
	assert.True(t, os.IsNotExist(statErr), "failures write nothing")
}

func TestResolveFailureFallsBackToError(t *testing.T) {
	fr := &fakeRunner{fail: map[string]string{"gh auth token": ""}}
	r, _ := newResolver(t, fr, nil)

	res, err := r.Resolve(context.Background(), specs, []string{"npm_token"})

	require.NoError(t, err)
	assert.EqualError(t, res.Failed["npm_token"], `secrets.npm_token: command "gh auth token" failed: exit status 1`)
}

func TestResolveFailureKeepsLastLines(t *testing.T) {
	fr := &fakeRunner{fail: map[string]string{"gh auth token": "1\n2\n3\n4\n5\n6\n7\n"}}
	r, _ := newResolver(t, fr, nil)

	res, _ := r.Resolve(context.Background(), specs, []string{"npm_token"})

	assert.EqualError(t, res.Failed["npm_token"], "secrets.npm_token: command \"gh auth token\" failed: 3\n4\n5\n6\n7")
}

func TestResolveShellValueNotPersisted(t *testing.T) {
	r, _ := newResolver(t, &fakeRunner{}, map[string]string{"jwt": "shell"})

	res, err := r.Resolve(context.Background(), specs, []string{"jwt"})

	require.NoError(t, err)
	assert.Equal(t, "shell", res.Values["jwt"])
	_, statErr := os.Stat(r.File)
	assert.True(t, os.IsNotExist(statErr))
}

func TestResolveUndeclaredNameIsAnError(t *testing.T) {
	r, _ := newResolver(t, &fakeRunner{}, nil)

	res, err := r.Resolve(context.Background(), specs, []string{"ghost"})

	require.NoError(t, err)
	assert.EqualError(t, res.Failed["ghost"], `secrets.ghost: not declared`)
}

func TestKnown(t *testing.T) {
	fr := &fakeRunner{out: map[string]string{"gh auth token": "tok"}}
	r, generated := newResolver(t, fr, map[string]string{"jwt": "shell"})
	require.NoError(t, AppendFile(r.File, map[string]string{"pypi_token": "file"}))

	got, err := r.Known([]string{"jwt", "pypi_token", "npm_token"})

	require.NoError(t, err)
	assert.Equal(t, map[string]string{"jwt": "shell", "pypi_token": "file"}, got)
	assert.Empty(t, fr.calls)
	assert.Zero(t, *generated)
}

func TestResultErr(t *testing.T) {
	assert.NoError(t, Result{}.Err())

	err := Result{Failed: map[string]error{"b": errors.New("secrets.b: x"), "a": errors.New("secrets.a: y")}}.Err()

	assert.EqualError(t, err, "secrets.a: y\nsecrets.b: x")
}

func TestForStack(t *testing.T) {
	s := stack.Stack{Dir: "/work/stack"}

	r := ForStack(s, []string{"HOME=/h", "TOK=1"})

	assert.Equal(t, "/work/stack/.proteus.env", r.File)
	assert.Equal(t, "/work/stack", r.Dir)
	assert.Equal(t, map[string]string{"HOME": "/h", "TOK": "1"}, r.Environ)
	assert.NotNil(t, r.Run)
	assert.NotNil(t, r.Generate)
}
