package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// ErrUnavailable reports that the Docker daemon cannot be reached.
var ErrUnavailable = errors.New("Docker is not running")

// Compose drives one compose project.
type Compose struct {
	Project, File string
	Exec          Exec
}

// Container is one row of `docker compose ps`.
type Container struct {
	Service, State, Health string
	Publishers             []struct{ PublishedPort int }
}

// Available checks that the Docker daemon answers. The error carries docker's
// stderr, or the exec error when there is none, such as a missing binary.
func (c Compose) Available(ctx context.Context) error {
	_, stderr, err := c.run(ctx, "docker", "info")
	if err != nil {
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			detail = err.Error()
		}
		return fmt.Errorf("%w (docker info failed): %s", ErrUnavailable, detail)
	}
	return nil
}

// Up starts the given services and waits until they are healthy. With
// recreate their containers are recreated even when their configuration is
// unchanged. With no services it does nothing. The wait timeout is rounded
// up to whole seconds.
func (c Compose) Up(ctx context.Context, services []string, wait time.Duration, recreate bool) error {
	if len(services) == 0 {
		return nil
	}
	secs := int((wait + time.Second - 1) / time.Second)
	args := []string{"up", "-d", "--wait", "--wait-timeout", strconv.Itoa(secs)}
	if recreate {
		args = append(args, "--force-recreate")
	}
	return c.compose(ctx, "up", append(args, services...)...)
}

// Down stops and removes the project's containers, and its volumes if asked.
// When the compose file is gone, as after a clean stop, the project is
// addressed by name alone, which compose supports.
func (c Compose) Down(ctx context.Context, volumes bool) error {
	args := []string{"down", "--remove-orphans"}
	if volumes {
		args = append(args, "--volumes")
	}
	if _, err := os.Stat(c.File); err != nil {
		return c.projectOnly(ctx, "down", args...)
	}
	return c.compose(ctx, "down", args...)
}

// PS lists the project's containers, running or not. Compose versions differ
// in emitting one JSON object per line or a single JSON array; both are read.
func (c Compose) PS(ctx context.Context) ([]Container, error) {
	stdout, stderr, err := c.run(ctx, "docker", c.composeArgs("ps", "-a", "--format", "json")...)
	if err != nil {
		return nil, fmt.Errorf("docker compose ps: %w: %s", err, strings.TrimSpace(stderr))
	}
	out := bytes.TrimSpace([]byte(stdout))
	if len(out) == 0 {
		return []Container{}, nil
	}
	if out[0] == '[' {
		var all []Container
		if err := json.Unmarshal(out, &all); err != nil {
			return nil, fmt.Errorf("parse docker compose ps output: %w", err)
		}
		return all, nil
	}
	all := []Container{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var ct Container
		if err := dec.Decode(&ct); err != nil {
			return nil, fmt.Errorf("parse docker compose ps output: %w", err)
		}
		all = append(all, ct)
	}
	return all, nil
}

// Logs returns the last tail lines a service's containers wrote.
func (c Compose) Logs(ctx context.Context, service string, tail int) (string, error) {
	stdout, stderr, err := c.run(ctx, "docker", c.composeArgs("logs", "--no-color", "--no-log-prefix", "--tail", strconv.Itoa(tail), service)...)
	if err != nil {
		return "", fmt.Errorf("docker compose logs: %w: %s", err, strings.TrimSpace(stderr))
	}
	return stdout, nil
}

// LogsCommand returns a shell command that follows a service's logs, for the
// runner to execute like any other host process.
func (c Compose) LogsCommand(service string) string {
	parts := []string{"docker", "compose", "-p", shellQuote(c.Project), "-f", shellQuote(c.File),
		"logs", "-f", "--no-log-prefix", "--no-color", shellQuote(service)}
	return strings.Join(parts, " ")
}

func (c Compose) composeArgs(args ...string) []string {
	return append([]string{"compose", "-p", c.Project, "-f", c.File}, args...)
}

func (c Compose) projectOnly(ctx context.Context, name string, args ...string) error {
	_, stderr, err := c.run(ctx, "docker", append([]string{"compose", "-p", c.Project}, args...)...)
	if err != nil {
		return fmt.Errorf("docker compose %s: %w: %s", name, err, strings.TrimSpace(stderr))
	}
	return nil
}

func (c Compose) compose(ctx context.Context, name string, args ...string) error {
	_, stderr, err := c.run(ctx, "docker", c.composeArgs(args...)...)
	if err != nil {
		return fmt.Errorf("docker compose %s: %w: %s", name, err, strings.TrimSpace(stderr))
	}
	return nil
}

func (c Compose) run(ctx context.Context, name string, args ...string) (stdout, stderr string, err error) {
	var out, errBuf bytes.Buffer
	err = c.Exec.Run(ctx, &out, &errBuf, name, args...)
	return out.String(), errBuf.String(), err
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
