package secrets

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func gitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	require.NoError(t, exec.Command("git", "-C", dir, "init", "-q").Run())
	return dir
}

func TestUnignoredInRepo(t *testing.T) {
	dir := gitRepo(t)
	path := filepath.Join(dir, FileName)
	require.NoError(t, os.WriteFile(path, []byte("a=1\n"), 0o600))

	assert.True(t, Unignored(path))

	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(FileName+"\n"), 0o644))
	assert.False(t, Unignored(path))
}

func TestUnignoredOutsideRepoOrMissing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)

	assert.False(t, Unignored(path), "a missing file is not a risk")
	require.NoError(t, os.WriteFile(path, []byte("a=1\n"), 0o600))
	assert.False(t, Unignored(path), "outside a git work tree there is nothing to commit it to")
}
