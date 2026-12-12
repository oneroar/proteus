package secrets

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeLegacy(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secrets.json")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestMigrateLegacyCopiesAll(t *testing.T) {
	legacy := writeLegacy(t, `{"jwt": "abc", "retired": "old"}`)
	envFile := filepath.Join(t.TempDir(), ".proteus.env")

	conflicts, err := MigrateLegacy(legacy, envFile)
	require.NoError(t, err)
	again, err := MigrateLegacy(legacy, envFile)
	require.NoError(t, err)

	assert.Empty(t, conflicts)
	assert.Empty(t, again)
	got, err := ReadFile(envFile)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"jwt": "abc", "retired": "old"}, got)
	_, statErr := os.Stat(legacy)
	assert.True(t, os.IsNotExist(statErr))
}

func TestMigrateLegacyKeepsExisting(t *testing.T) {
	legacy := writeLegacy(t, `{"jwt": "B", "same": "S", "new": "N"}`)
	envFile := writeEnv(t, "jwt=A\nsame=S\n")

	conflicts, err := MigrateLegacy(legacy, envFile)

	require.NoError(t, err)
	assert.Equal(t, []string{"jwt"}, conflicts)
	got, err := ReadFile(envFile)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"jwt": "A", "same": "S", "new": "N"}, got)
}

func TestMigrateLegacyAbsent(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), ".proteus.env")

	conflicts, err := MigrateLegacy(filepath.Join(t.TempDir(), "secrets.json"), envFile)

	require.NoError(t, err)
	assert.Empty(t, conflicts)
	_, statErr := os.Stat(envFile)
	assert.True(t, os.IsNotExist(statErr))
}

func TestMigrateLegacyCorrupt(t *testing.T) {
	legacy := writeLegacy(t, `{not json`)

	_, err := MigrateLegacy(legacy, filepath.Join(t.TempDir(), ".proteus.env"))

	assert.ErrorContains(t, err, "read "+legacy)
	_, statErr := os.Stat(legacy)
	assert.NoError(t, statErr, "a file that could not be read is kept")
}
