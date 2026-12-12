package secrets

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os/exec"
)

// ShellRunner runs commands via `sh -c` with exactly environ and no stdin,
// so a command that would prompt fails instead of waiting.
func ShellRunner(environ []string) Runner {
	return func(ctx context.Context, dir, command string) (string, string, error) {
		cmd := exec.CommandContext(ctx, "sh", "-c", command)
		cmd.Dir = dir
		cmd.Env = append([]string{}, environ...) // never nil: nil would inherit our environment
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
