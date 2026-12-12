package setup

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newStore(t *testing.T) Store {
	return Store{Dir: filepath.Join(t.TempDir(), "setup")}
}

func TestStoreRoundTrip(t *testing.T) {
	s := newStore(t)

	require.NoError(t, s.Save("backend", "install", "sha256:a"))
	got, err := s.Load("backend")

	require.NoError(t, err)
	assert.Equal(t, map[string]string{"install": "sha256:a"}, got)
}

func TestStoreSaveKeepsOtherStepsAndServices(t *testing.T) {
	s := newStore(t)
	require.NoError(t, s.Save("backend", "install", "sha256:a"))
	require.NoError(t, s.Save("backend", "migrate", "sha256:b"))
	require.NoError(t, s.Save("worker", "install", "sha256:c"))
	require.NoError(t, s.Save("backend", "install", "sha256:a2"))

	backend, err := s.Load("backend")
	require.NoError(t, err)
	worker, err := s.Load("worker")
	require.NoError(t, err)

	assert.Equal(t, map[string]string{"install": "sha256:a2", "migrate": "sha256:b"}, backend)
	assert.Equal(t, map[string]string{"install": "sha256:c"}, worker)
}

func TestStoreLoadMissing(t *testing.T) {
	got, err := newStore(t).Load("backend")

	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestStoreClear(t *testing.T) {
	s := newStore(t)
	require.NoError(t, s.Save("backend", "install", "sha256:a"))

	require.NoError(t, s.Clear())
	require.NoError(t, s.Clear(), "clearing twice is fine")

	got, err := s.Load("backend")
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.NoDirExists(t, s.Dir)
}

func TestStoreCorrupt(t *testing.T) {
	s := newStore(t)
	require.NoError(t, os.MkdirAll(s.Dir, 0o755))
	path := filepath.Join(s.Dir, "backend.json")
	require.NoError(t, os.WriteFile(path, []byte("{nope"), 0o644))

	_, err := s.Load("backend")

	assert.ErrorContains(t, err, "read "+path+": ")
}
