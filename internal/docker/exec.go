// Package docker is a thin wrapper over the `docker compose` CLI.
package docker

import (
	"context"
	"io"
	"os/exec"
)

// Exec runs an external command; it is the seam tests replace.
type Exec interface {
	Run(ctx context.Context, stdout, stderr io.Writer, name string, args ...string) error
}

// OSExec runs commands on the host.
type OSExec struct{}

// Run executes name with args, streaming output to the given writers.
func (OSExec) Run(ctx context.Context, stdout, stderr io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd.Run()
}
