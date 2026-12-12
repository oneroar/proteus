package secrets

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeEnv(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".proteus.env")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestReadFile(t *testing.T) {
	path := writeEnv(t, `a=1
export b=2

# a comment
c = spaced 
d=x # note
e="q \"x\"\nz"
f='lit $x # not a comment'
g=
h=first
h=second
`)

	got, err := ReadFile(path)

	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"a": "1", "b": "2", "c": "spaced", "d": "x",
		"e": "q \"x\"\nz", "f": "lit $x # not a comment", "g": "", "h": "second",
	}, got)
}

func TestReadFileErrors(t *testing.T) {
	_, err := ReadFile(writeEnv(t, "a=1\n\nnot a pair\n"))
	assert.EqualError(t, err, ".proteus.env:3: expected name=value")

	_, err = ReadFile(writeEnv(t, "a=\"open\n"))
	assert.EqualError(t, err, ".proteus.env:1: unterminated quote")

	got, err := ReadFile(filepath.Join(t.TempDir(), "missing"))
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestReadFileCRLFAndBOM(t *testing.T) {
	got, err := ReadFile(writeEnv(t, "\xef\xbb\xbfa=1\r\nexport b=\"two\"\r\n"))

	require.NoError(t, err)
	assert.Equal(t, map[string]string{"a": "1", "b": "two"}, got)
}

func TestAppendFileCreatesPrivateSorted(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".proteus.env")

	require.NoError(t, AppendFile(path, map[string]string{"b": "2", "a": "1"}))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "a=1\nb=2\n", string(data))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestAppendFileAfterMissingNewline(t *testing.T) {
	path := writeEnv(t, "a=1")
	require.NoError(t, os.Chmod(path, 0o640))

	require.NoError(t, AppendFile(path, map[string]string{"b": "2"}))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "a=1\nb=2\n", string(data))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o640), info.Mode().Perm(), "an existing file keeps its mode")
}

func TestAppendFileQuotesAndRoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".proteus.env")
	values := map[string]string{
		"plain":   "abc123",
		"space":   "a b",
		"hash":    "x#y",
		"quote":   `say "hi"`,
		"single":  "it's",
		"newline": "l1\nl2",
		"slash":   `back\slash`,
		"empty":   "",
	}

	require.NoError(t, AppendFile(path, values))
	got, err := ReadFile(path)

	require.NoError(t, err)
	assert.Equal(t, values, got)
	data, _ := os.ReadFile(path)
	assert.Contains(t, string(data), "plain=abc123\n")
}
