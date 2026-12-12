package secrets

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShellRunner(t *testing.T) {
	dir := t.TempDir()
	run := ShellRunner([]string{"ONLY=this"})
	ctx := context.Background()

	out, _, err := run(ctx, dir, "printf tok")
	require.NoError(t, err)
	assert.Equal(t, "tok", out)

	_, stderr, err := run(ctx, dir, "echo oops >&2; exit 3")
	assert.Error(t, err)
	assert.Equal(t, "oops\n", stderr)

	out, _, err = run(ctx, dir, "pwd -P")
	require.NoError(t, err)
	resolved, _ := filepath.EvalSymlinks(dir)
	assert.Equal(t, resolved+"\n", out)

	out, _, err = run(ctx, dir, `printf "%s|%s" "$ONLY" "$HOME"`)
	require.NoError(t, err)
	assert.Equal(t, "this|", out)
}

func TestShellRunnerNoStdin(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, _, err := ShellRunner(nil)(ctx, t.TempDir(), "read x")

	assert.Error(t, err)
	assert.NoError(t, ctx.Err(), "read must fail at once, not wait for input")
}

func TestGenerateHex32(t *testing.T) {
	a, err := GenerateHex32()
	require.NoError(t, err)
	b, err := GenerateHex32()
	require.NoError(t, err)

	assert.Len(t, a, 64)
	assert.NotEqual(t, a, b)
}
