package setup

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

// recorder is a fake Exec: it records step names, can fail a step and can
// run a side effect, standing in for what the step's command would do.
type recorder struct {
	ran    []string
	fail   string
	effect map[string]func()
}

func (r *recorder) exec(_ context.Context, step stack.SetupStep) error {
	r.ran = append(r.ran, step.Name)
	if f := r.effect[step.Name]; f != nil {
		f()
	}
	if step.Name == r.fail {
		return errors.New("exit status 1")
	}
	return nil
}

type notes []string

func (n *notes) add(msg string) { *n = append(*n, msg) }

func backendSpec(dir string) Spec {
	return Spec{
		Service: "backend", Dir: dir, Env: map[string]string{"DB": "x"},
		Steps: []stack.SetupStep{
			{Name: "install", Run: "poetry install", Inputs: []string{"poetry.lock"}},
			{Name: "migrate", Run: "migrate", Inputs: []string{"**/migrations/*.py"}},
		},
	}
}

func TestRunFirstTimeRunsAndSaves(t *testing.T) {
	spec, store, rec := backendSpec(tree(t, "poetry.lock", "app/migrations/1.py")), newStore(t), &recorder{}

	require.NoError(t, Run(context.Background(), spec, store, false, rec.exec, (&notes{}).add))

	assert.Equal(t, []string{"install", "migrate"}, rec.ran)
	stored, err := store.Load("backend")
	require.NoError(t, err)
	assert.Len(t, stored, 2)
}

func TestRunSkipsUnchanged(t *testing.T) {
	spec, store := backendSpec(tree(t, "poetry.lock", "app/migrations/1.py")), newStore(t)
	require.NoError(t, Run(context.Background(), spec, store, false, (&recorder{}).exec, (&notes{}).add))
	rec, n := &recorder{}, &notes{}

	require.NoError(t, Run(context.Background(), spec, store, false, rec.exec, n.add))

	assert.Empty(t, rec.ran)
	assert.Equal(t, notes{"setup: install (unchanged)", "setup: migrate (unchanged)"}, *n)
}

func TestRunRerunsChangedOnly(t *testing.T) {
	dir := tree(t, "poetry.lock", "app/migrations/1.py")
	spec, store := backendSpec(dir), newStore(t)
	require.NoError(t, Run(context.Background(), spec, store, false, (&recorder{}).exec, (&notes{}).add))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "app/migrations/2.py"), nil, 0o644))
	rec := &recorder{}

	require.NoError(t, Run(context.Background(), spec, store, false, rec.exec, (&notes{}).add))

	assert.Equal(t, []string{"migrate"}, rec.ran)
}

func TestRunForce(t *testing.T) {
	spec, store := backendSpec(tree(t, "poetry.lock")), newStore(t)
	require.NoError(t, Run(context.Background(), spec, store, false, (&recorder{}).exec, (&notes{}).add))
	rec := &recorder{}

	require.NoError(t, Run(context.Background(), spec, store, true, rec.exec, (&notes{}).add))

	assert.Equal(t, []string{"install", "migrate"}, rec.ran)
}

func TestRunNoInputsAlwaysRuns(t *testing.T) {
	spec := Spec{Service: "web", Dir: t.TempDir(), Steps: []stack.SetupStep{{Name: "seed", Run: "seed"}}}
	store, rec := newStore(t), &recorder{}

	require.NoError(t, Run(context.Background(), spec, store, false, rec.exec, (&notes{}).add))
	require.NoError(t, Run(context.Background(), spec, store, false, rec.exec, (&notes{}).add))

	assert.Equal(t, []string{"seed", "seed"}, rec.ran)
	stored, err := store.Load("web")
	require.NoError(t, err)
	assert.Empty(t, stored)
}

func TestRunSavesPostRunFingerprint(t *testing.T) {
	dir := tree(t, "package-lock.json")
	spec := Spec{Service: "web", Dir: dir, Steps: []stack.SetupStep{{Name: "install", Run: "npm install", Inputs: []string{"package-lock.json"}}}}
	store := newStore(t)
	rewrite := &recorder{effect: map[string]func(){"install": func() {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "package-lock.json"), []byte("rewritten"), 0o644))
	}}}
	require.NoError(t, Run(context.Background(), spec, store, false, rewrite.exec, (&notes{}).add))
	rec := &recorder{}

	require.NoError(t, Run(context.Background(), spec, store, false, rec.exec, (&notes{}).add))

	assert.Empty(t, rec.ran, "the step's own rewrite of its inputs does not make it run again")
}

func TestRunStopsOnFailure(t *testing.T) {
	spec, store, rec := backendSpec(tree(t, "poetry.lock")), newStore(t), &recorder{fail: "install"}

	err := Run(context.Background(), spec, store, false, rec.exec, (&notes{}).add)

	assert.EqualError(t, err, `setup step "install" failed: exit status 1`)
	assert.Equal(t, []string{"install"}, rec.ran)
	stored, _ := store.Load("backend")
	assert.Empty(t, stored)
}

func TestRunCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	spec, store := backendSpec(tree(t, "poetry.lock")), newStore(t)
	rec := &recorder{effect: map[string]func(){"install": cancel}}

	err := Run(ctx, spec, store, false, func(ctx context.Context, step stack.SetupStep) error {
		_ = rec.exec(ctx, step)
		return ctx.Err()
	}, (&notes{}).add)

	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, []string{"install"}, rec.ran)
	stored, _ := store.Load("backend")
	assert.Empty(t, stored)
}

func TestPreview(t *testing.T) {
	dir := tree(t, "poetry.lock", "app/migrations/1.py")
	spec := backendSpec(dir)
	spec.Steps = append(spec.Steps, stack.SetupStep{Name: "seed", Run: "seed"})
	store, rec := newStore(t), &recorder{}

	first, err := Preview(spec, store)
	require.NoError(t, err)
	require.NoError(t, Run(context.Background(), spec, store, false, (&recorder{}).exec, (&notes{}).add))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "poetry.lock"), []byte("bumped"), 0o644))
	second, err := Preview(spec, store)
	require.NoError(t, err)

	assert.Equal(t, []Decision{
		{Step: "install", Run: true, Reason: "never run"},
		{Step: "migrate", Run: true, Reason: "never run"},
		{Step: "seed", Run: true, Reason: "no inputs"},
	}, first)
	assert.Equal(t, []Decision{
		{Step: "install", Run: true, Reason: "inputs changed"},
		{Step: "migrate", Run: false, Reason: "unchanged"},
		{Step: "seed", Run: true, Reason: "no inputs"},
	}, second)
	assert.Empty(t, rec.ran)
}
