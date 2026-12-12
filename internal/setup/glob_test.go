package setup

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func tree(t *testing.T, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range files {
		path := filepath.Join(dir, f)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(f), 0o644))
	}
	return dir
}

func sample(t *testing.T) string {
	return tree(t,
		"poetry.lock",
		"app/migrations/0001.py",
		"app/migrations/__init__.py",
		".venv/lib/django/migrations/0001.py",
		"node_modules/x/migrations/1.py",
		".git/HEAD",
	)
}

func TestMatchLiteral(t *testing.T) {
	got, err := Match(sample(t), []string{"poetry.lock"})
	require.NoError(t, err)
	assert.Equal(t, []string{"poetry.lock"}, got)
}

func TestMatchSkipsHiddenAndNodeModules(t *testing.T) {
	got, err := Match(sample(t), []string{"**/migrations/*.py"})
	require.NoError(t, err)
	assert.Equal(t, []string{"app/migrations/0001.py", "app/migrations/__init__.py"}, got)
}

func TestMatchExplicitHiddenBase(t *testing.T) {
	got, err := Match(sample(t), []string{".venv/lib/**/migrations/*.py"})
	require.NoError(t, err)
	assert.Equal(t, []string{".venv/lib/django/migrations/0001.py"}, got)
}

func TestMatchExplicitHiddenSegment(t *testing.T) {
	got, err := Match(sample(t), []string{"**/.git/HEAD"})
	require.NoError(t, err)
	assert.Equal(t, []string{".git/HEAD"}, got)
}

func TestMatchDedupAndSort(t *testing.T) {
	got, err := Match(sample(t), []string{"app/migrations/*.py", "**/0001.py", "poetry.lock"})
	require.NoError(t, err)
	assert.Equal(t, []string{"app/migrations/0001.py", "app/migrations/__init__.py", "poetry.lock"}, got)
}

func TestMatchNothing(t *testing.T) {
	got, err := Match(sample(t), []string{"missing/*.x"})
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestMatchFilesOnly(t *testing.T) {
	got, err := Match(sample(t), []string{"app/*", "app/**"})
	require.NoError(t, err)
	assert.Equal(t, []string{"app/migrations/0001.py", "app/migrations/__init__.py"}, got)
}

func TestMatchNoSymlinkDirs(t *testing.T) {
	dir := tree(t, "real/a.py", "outside/b.py")
	require.NoError(t, os.Symlink(filepath.Join(dir, "outside"), filepath.Join(dir, "real", "linked")))
	require.NoError(t, os.Symlink(filepath.Join(dir, "outside", "b.py"), filepath.Join(dir, "real", "file.py")))

	got, err := Match(dir, []string{"real/**/*.py"})

	require.NoError(t, err)
	assert.Equal(t, []string{"real/a.py", "real/file.py"}, got)
}

func TestMatchDoesNotEnterSkipped(t *testing.T) {
	dir := sample(t)
	locked := filepath.Join(dir, "node_modules")
	require.NoError(t, os.Chmod(locked, 0o000))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	got, err := Match(dir, []string{"**/*.py"})

	require.NoError(t, err)
	assert.Equal(t, []string{"app/migrations/0001.py", "app/migrations/__init__.py"}, got)
}

func TestMatchSkipsUnreadableDirectories(t *testing.T) {
	dir := tree(t, "app/migrations/1.py", "pgdata/base/x.py")
	locked := filepath.Join(dir, "pgdata")
	require.NoError(t, os.Chmod(locked, 0o000))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	got, err := Match(dir, []string{"**/*.py"})

	require.NoError(t, err)
	assert.Equal(t, []string{"app/migrations/1.py"}, got)
}
