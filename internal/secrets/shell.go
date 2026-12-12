package secrets

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os/exec"
	"syscall"
	"time"
)

// waitDelay bounds how long a cancelled command's output may keep it alive.
const waitDelay = 2 * time.Second

// ShellRunner runs commands via `sh -c` with exactly environ, no stdin and no
// controlling terminal (a new session), so a command that would prompt fails
// instead of waiting or reading the UI's keystrokes. Cancelling ctx kills
// the command's whole process group.
func ShellRunner(environ []string) Runner {
	return func(ctx context.Context, dir, command string) (string, string, error) {
		cmd := exec.CommandContext(ctx, "sh", "-c", command)
		cmd.Dir = dir
		cmd.Env = append([]string{}, environ...) // never nil: nil would inherit our environment
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = waitDelay
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
}

// GenerateHex32 returns 32 random bytes, hex-encoded.
func GenerateHex32() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
