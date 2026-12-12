package secrets

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oneroar/proteus/internal/stack"
)

const (
	generatorHex32 = "hex32"
	stderrLines    = 5
)

// Runner runs a source command via `sh -c` in dir; its stdout is the value.
type Runner func(ctx context.Context, dir, command string) (stdout, stderr string, err error)

// Resolver says where secrets come from. It is plain configuration: its
// methods never change it.
type Resolver struct {
	File     string            // absolute path of .proteus.env
	Dir      string            // where source commands run: the stack directory
	Environ  map[string]string // the invoking shell's environment
	Run      Runner
	Generate func() (string, error) // makes a hex32 value
}

// Result separates the secrets that resolved from those that did not, so a
// caller can report every failure at once.
type Result struct {
	Values map[string]string
	Failed map[string]error // secret name -> why it has no value
}

// Resolve returns the values of names. Each comes from the shell's variable of
// the same name, else .proteus.env, else its spec's source; what sources
// produce is appended to the file in one write, so they run once. Only an I/O
// error on the file is returned as err.
func (r Resolver) Resolve(ctx context.Context, specs map[string]stack.SecretSpec, names []string) (Result, error) {
	known, err := r.Known(names)
	if err != nil {
		return Result{}, err
	}
	res := Result{Values: known, Failed: map[string]error{}}
	produced := map[string]string{}
	for _, name := range names {
		if _, ok := known[name]; ok {
			continue
		}
		v, err := r.produce(ctx, name, specs)
		if err != nil {
			res.Failed[name] = err
			continue
		}
		produced[name] = v
	}
	if err := AppendFile(r.File, produced); err != nil {
		return Result{}, err
	}
	maps.Copy(res.Values, produced)
	return res, nil
}

// Known returns the values of names available without running a source: the
// shell's, then the file's.
func (r Resolver) Known(names []string) (map[string]string, error) {
	file, err := ReadFile(r.File)
	if err != nil {
		return nil, err
	}
	known := map[string]string{}
	for _, name := range names {
		if v, ok := r.Environ[name]; ok {
			known[name] = v
		} else if v, ok := file[name]; ok {
			known[name] = v
		}
	}
	return known, nil
}

func (r Resolver) produce(ctx context.Context, name string, specs map[string]stack.SecretSpec) (string, error) {
	spec, ok := specs[name]
	switch {
	case !ok:
		return "", fmt.Errorf("secrets.%s: not declared", name)
	case spec.Generate == generatorHex32:
		return r.Generate()
	case spec.Command != "":
		return r.command(ctx, name, spec.Command)
	}
	return "", fmt.Errorf("secrets.%s: not set; add %s=… to %s", name, name, r.File)
}

// command runs a secret's command. Its stdout is never quoted in an error,
// since it may hold the secret itself.
func (r Resolver) command(ctx context.Context, name, command string) (string, error) {
	stdout, stderr, err := r.Run(ctx, r.Dir, command)
	if err != nil {
		reason := lastLines(stderr, stderrLines)
		if reason == "" {
			reason = err.Error()
		}
		return "", fmt.Errorf("secrets.%s: command %q failed: %s", name, command, reason)
	}
	v := strings.TrimSpace(stdout)
	if v == "" {
		return "", fmt.Errorf("secrets.%s: command %q printed nothing", name, command)
	}
	return v, nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// FileName is the developer's secrets file, beside the stack file.
const FileName = ".proteus.env"

// ForStack is the resolver `up` and `env` use: the stack's .proteus.env,
// commands run in the stack directory with the invoking environment.
func ForStack(s stack.Stack, environ []string) Resolver {
	env := make(map[string]string, len(environ))
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	return Resolver{
		File:     filepath.Join(s.Dir, FileName),
		Dir:      s.Dir,
		Environ:  env,
		Run:      ShellRunner(environ),
		Generate: GenerateHex32,
	}
}

// Err reports every failed secret, one per line in name order, or nil.
func (r Result) Err() error {
	if len(r.Failed) == 0 {
		return nil
	}
	names := slices.Sorted(maps.Keys(r.Failed))
	msgs := make([]string, len(names))
	for i, name := range names {
		msgs[i] = r.Failed[name].Error()
	}
	return errors.New(strings.Join(msgs, "\n"))
}
