package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oneroar/proteus/internal/stack"
)

func fp(t *testing.T, spec Spec, step stack.SetupStep) string {
	t.Helper()
	h, err := Fingerprint(spec, step)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(h, "sha256:"), h)
	return h
}

func TestFingerprintStable(t *testing.T) {
	dir := tree(t, "poetry.lock")
	step := stack.SetupStep{Name: "install", Run: "poetry install", Inputs: []string{"poetry.lock"}}
	a := Spec{Dir: dir, Env: map[string]string{"A": "1", "B": "2"}}
	b := Spec{Dir: dir, Env: map[string]string{"B": "2", "A": "1"}}

	assert.Equal(t, fp(t, a, step), fp(t, b, step))
}

func TestFingerprintChanges(t *testing.T) {
	dir := tree(t, "m/1.py")
	step := stack.SetupStep{Name: "migrate", Run: "migrate", Inputs: []string{"m/*.py"}}
	spec := Spec{Dir: dir, Env: map[string]string{"DB": "a"}}
	base := fp(t, spec, step)

	other := step
	other.Run = "migrate --fake"
	assert.NotEqual(t, base, fp(t, spec, other), "run")

	assert.NotEqual(t, base, fp(t, Spec{Dir: dir, Env: map[string]string{"DB": "b"}}, step), "env")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "m", "1.py"), []byte("changed"), 0o644))
	edited := fp(t, spec, step)
	assert.NotEqual(t, base, edited, "content")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "m", "2.py"), nil, 0o644))
	assert.NotEqual(t, edited, fp(t, spec, step), "new file")
}

func TestFingerprintIgnoresUnmatched(t *testing.T) {
	dir := tree(t, "m/1.py", "README.md")
	step := stack.SetupStep{Name: "migrate", Run: "migrate", Inputs: []string{"m/*.py"}}
	spec := Spec{Dir: dir}
	before := fp(t, spec, step)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte("edited"), 0o644))

	assert.Equal(t, before, fp(t, spec, step))
}

func TestFingerprintBrokenSymlink(t *testing.T) {
	dir := tree(t, "m/1.py")
	require.NoError(t, os.Symlink(filepath.Join(dir, "gone.py"), filepath.Join(dir, "m", "2.py")))
	step := stack.SetupStep{Name: "migrate", Run: "migrate", Inputs: []string{"m/*.py"}}

	fp(t, Spec{Dir: dir}, step)
}

func TestFingerprintVanishedFile(t *testing.T) {
	dir := tree(t, "m/1.py")
	step := stack.SetupStep{Name: "migrate", Run: "migrate", Inputs: []string{"m/*.py"}}
	spec := Spec{Dir: dir}

	h, err := fingerprintFiles(spec, step, []string{"m/1.py", "m/vanished.py"})

	require.NoError(t, err)
	assert.NotEmpty(t, h)
}
