//go:build unix

package runner

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// outputSettle bounds how long an exited process's Exit waits for its output
// to be written out. A grandchild may keep the pipe open, or the terminal may
// be stuck; neither may delay reporting the exit for long.
const outputSettle = 500 * time.Millisecond

// Spec describes a host process to start.
type Spec struct {
	Name, Dir, Command string
	Env                []string // full environment, KEY=VALUE
	Prefix             string   // put before every output line, e.g. "setup:install | "
}

// Exit is how a process ended. Code is -1 when it was killed by a signal, and
// Err then names the signal.
type Exit struct {
	Code int
	Err  error
}

// Proc is a running host process, the leader of its own process group.
type Proc struct {
	pid      int
	done     chan Exit
	leaderUp chan struct{} // closed once the leader has been reaped
	exited   chan struct{} // closed once exit is set
	exit     Exit
}

// Start runs Command through `sh -c` in its own process group, with exactly
// the given environment, and sends its stdout and stderr to mux.Writer(Name).
//
// Output flows through a pipe the parent reads itself, so waiting for the
// leader never waits for grandchildren that inherited the pipe.
func Start(s Spec, mux *Mux) (*Proc, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", s.Name, err)
	}
	cmd := exec.Command("sh", "-c", s.Command)
	cmd.Dir = s.Dir
	cmd.Env = append([]string{}, s.Env...) // never nil: nil would inherit our environment
	cmd.Stdout, cmd.Stderr = w, w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out := mux.Writer(s.Name, s.Prefix)
	err = cmd.Start()
	_ = w.Close()
	if err != nil {
		_ = r.Close()
		_ = out.Close()
		return nil, fmt.Errorf("start %s: %w", s.Name, err)
	}

	p := &Proc{
		pid:      cmd.Process.Pid,
		done:     make(chan Exit, 1),
		leaderUp: make(chan struct{}),
		exited:   make(chan struct{}),
	}
	pumped := make(chan struct{})
	go func() {
		defer close(pumped)
		_, _ = io.Copy(out, r)
		_ = r.Close()
		_ = out.Close()
	}()
	go func() {
		ex := exitOf(cmd.Wait(), cmd.ProcessState)
		close(p.leaderUp)
		select {
		case <-pumped:
		case <-time.After(outputSettle):
		}
		p.exit = ex
		close(p.exited)
		p.done <- ex
		close(p.done)
	}()
	return p, nil
}

func exitOf(err error, state *os.ProcessState) Exit {
	if state == nil {
		return Exit{Code: -1, Err: err}
	}
	if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return Exit{Code: -1, Err: fmt.Errorf("terminated by signal %s", ws.Signal())}
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		return Exit{Code: state.ExitCode(), Err: err}
	}
	return Exit{Code: state.ExitCode()}
}

// PID is the process id of the group leader.
func (p *Proc) PID() int { return p.pid }

// PGID is the process group id, equal to the leader's PID.
func (p *Proc) PGID() int { return p.pid }

// Done delivers the Exit to a single receiver and is then closed; other
// goroutines that need the result should wait on Done and then call Exit.
func (p *Proc) Done() <-chan Exit { return p.done }

// Exit returns how the process ended, and false while it is still running.
func (p *Proc) Exit() (Exit, bool) {
	select {
	case <-p.exited:
		return p.exit, true
	default:
		return Exit{}, false
	}
}

// Stop sends SIGTERM to the process group and gives the whole group, not just
// the leader, up to grace to exit before sending SIGKILL. A shell leader of a
// compound command dies on SIGTERM at once while the real service may still be
// shutting down, so the group is only killed once grace runs out. Stop is
// idempotent and returns the stored Exit when the process has already exited.
func (p *Proc) Stop(grace time.Duration) Exit {
	if ex, ok := p.Exit(); ok {
		return ex
	}
	deadline := time.Now().Add(grace)
	_ = syscall.Kill(-p.pid, syscall.SIGTERM)
	select {
	case <-p.leaderUp:
	case <-time.After(grace):
	}
	awaitGroupGone(p.pid, deadline)
	if groupAlive(p.pid) {
		_ = syscall.Kill(-p.pid, syscall.SIGKILL)
	}
	<-p.exited
	return p.exit
}

// KillGroup stops a process group this process did not start, such as one left
// behind by a run that died: SIGTERM, up to grace for the group to go, then
// SIGKILL. It does nothing when the group no longer exists.
func KillGroup(pgid int, grace time.Duration) {
	if pgid <= 0 || !groupAlive(pgid) {
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	awaitGroupGone(pgid, time.Now().Add(grace))
	if groupAlive(pgid) {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
}

// awaitGroupGone polls until no process is left in the group or the deadline
// passes.
func awaitGroupGone(pgid int, deadline time.Time) {
	for groupAlive(pgid) && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
}

func groupAlive(pgid int) bool {
	return syscall.Kill(-pgid, 0) == nil
}
