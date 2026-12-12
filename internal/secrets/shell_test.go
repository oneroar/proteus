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

func TestShellRunnerHasNoTerminal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, _, err := ShellRunner(nil)(ctx, t.TempDir(), "exec </dev/tty")

	assert.Error(t, err, "a command must not be able to open the controlling terminal")
	assert.NoError(t, ctx.Err())
}

func TestShellRunnerCancelKillsGrandchildren(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	start := time.Now()

	_, _, err := ShellRunner(nil)(ctx, t.TempDir(), "sleep 30 | cat")

	assert.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second, "cancel must not wait for a grandchild holding stdout")
}
