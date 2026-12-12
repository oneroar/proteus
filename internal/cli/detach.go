package cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/session"
	"github.com/oneroar/proteus/internal/stack"
	"github.com/oneroar/proteus/internal/state"
)

const (
	// supervisorLog names the log, in the stack's log directory, that a
	// detached supervisor's own output is appended to.
	supervisorLog = "up"
	failureLines  = 20
)

var (
	// startDetached starts the supervisor and returns a channel closed once it
	// exits; tests replace it.
	startDetached = func(c *exec.Cmd) (<-chan struct{}, error) {
		if err := c.Start(); err != nil {
			return nil, err
		}
		exited := make(chan struct{})
		go func() {
			_ = c.Wait()
			close(exited)
		}()
		return exited, nil
	}
	detachPoll = 200 * time.Millisecond
	// composeAllowance is the time the wait allows for bringing up infra and
	// mocks, on top of the selected services' ready timeouts.
	composeAllowance = 120 * time.Second
)

// upDetached starts the stack in the background: it re-executes proteus as a
// supervisor in its own session, which runs the plain session until `proteus
// down`, then waits for startup to finish. It prints the status table once no
// selected service is starting, or the supervisor's last lines when it exits
// first. A startup still running after the wait's timeout is left running.
func upDetached(ctx context.Context, out, errOut io.Writer, file string, o session.UpOptions) error {
	s, err := stack.Load(file)
	if err != nil {
		return err
	}
	p, err := plan.Select(s, o.Args, o.External)
	if err != nil {
		return err
	}
	dir := state.For(s)
	if err := os.MkdirAll(dir.LogDir(), 0o755); err != nil {
		return err
	}
	log, err := os.OpenFile(logPath(dir.LogDir(), supervisorLog), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer log.Close()
	info, err := log.Stat()
	if err != nil {
		return err
	}
	exited, err := spawnSupervisor(file, o, log)
	if err != nil {
		return fmt.Errorf("start the supervisor: %w", err)
	}

	timeout := startupTimeout(p)
	reply, outcome := awaitStartup(ctx, dir.Socket(), exited, startupDone(p, o.KeepGoing), timeout)
	switch outcome {
	case startupReady:
		printStatus(ctx, out, errOut, s, reply)
		return nil
	case startupSlow:
		fmt.Fprintf(out, "still starting after %s; see 'proteus status'\n", timeout)
		return nil
	case startupCancelled:
		return ctx.Err()
	}
	fmt.Fprintln(out, "up failed; last lines:")
	for _, line := range linesSince(log.Name(), info.Size(), failureLines) {
		fmt.Fprintln(out, "  "+line)
	}
	return exitError{code: 1}
}

// spawnSupervisor starts `proteus up --supervise` with the options of this
// run, detached from the terminal: a new session, the null device for stdin
// and log for its output.
func spawnSupervisor(file string, o session.UpOptions, log *os.File) (<-chan struct{}, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	file, err = filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	args := []string{"up", "--supervise", "--no-tui", "--no-color", "--stack", file}
	for _, name := range o.External {
		args = append(args, "--external", name)
	}
	if o.KeepGoing {
		args = append(args, "--keep-going")
	}
	if o.ForceSetup {
		args = append(args, "--setup")
	}
	c := exec.Command(exe, append(args, o.Args...)...)
	c.Stdout, c.Stderr = log, log
	c.Env = os.Environ()
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return startDetached(c)
}

type startupOutcome int

const (
	startupReady startupOutcome = iota
	startupFailed
	startupSlow
	startupCancelled
)

// awaitStartup polls the session's status until done accepts a reply, the
// supervisor exits (a failure, whether or not the socket answered yet), the
// timeout passes or ctx is cancelled. Time a service spends setting up does
// not count against the timeout: setup steps have no timeout of their own.
func awaitStartup(ctx context.Context, socket string, exited <-chan struct{}, done func(session.Reply) bool, timeout time.Duration) (session.Reply, startupOutcome) {
	deadline := time.Now().Add(timeout)
	last := time.Now()
	for {
		select {
		case <-exited:
			return session.Reply{}, startupFailed
		default:
		}
		reply, err := callFunc(socket, session.Request{Cmd: "status"})
		if err == nil && reply.Error == "" && done(reply) {
			return reply, startupReady
		}
		now := time.Now()
		if err == nil && settingUp(reply) {
			deadline = deadline.Add(now.Sub(last))
		}
		last = now
		if time.Now().After(deadline) {
			return session.Reply{}, startupSlow
		}
		select {
		case <-exited:
			return session.Reply{}, startupFailed
		case <-ctx.Done():
			return session.Reply{}, startupCancelled
		case <-time.After(detachPoll):
		}
	}
}

func settingUp(r session.Reply) bool {
	return slices.Contains(slices.Collect(maps.Values(r.Services)), stateSettingUp)
}

// startupDone reports whether a status reply shows startup finished: no
// service is setting up or starting. Without keepGoing a selected service that is absent
// failed to start, and the supervisor is about to tear down and exit, so that
// is not done either.
func startupDone(p plan.Plan, keepGoing bool) func(session.Reply) bool {
	return func(r session.Reply) bool {
		for name, st := range r.Services {
			if st == stateStarting || st == stateSettingUp {
				return false
			}
			if !keepGoing && st == stateAbsent && p.States[name] == plan.Selected {
				return false
			}
		}
		return true
	}
}

// startupTimeout is how long the wait allows: every selected service's ready
// timeout, as they start one at a time, plus composeAllowance.
func startupTimeout(p plan.Plan) time.Duration {
	d := composeAllowance
	for _, name := range p.Order {
		if p.States[name] == plan.Selected {
			d += p.Stack.Services[name].ReadyTimeout
		}
	}
	return d
}

// linesSince returns the last n lines written to path after offset.
func linesSince(path string, offset int64, n int) []string {
	data, err := os.ReadFile(path)
	if err != nil || int64(len(data)) < offset {
		return nil
	}
	return lastLines(string(data[offset:]), n)
}
