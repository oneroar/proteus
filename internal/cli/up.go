package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/session"
	"github.com/oneroar/proteus/internal/stack"
	"github.com/oneroar/proteus/internal/state"
)

const exitInterrupted = 130

func newUpCmd() *cobra.Command {
	var (
		external  []string
		keepGoing bool
		noColor   bool
		noTUI     bool
		detach    bool
		supervise bool
		setup     bool
	)
	cmd := &cobra.Command{
		Use:   "up [profile|service...]",
		Short: "Start the stack and supervise it until interrupted",
		RunE: func(cmd *cobra.Command, args []string) error {
			file, err := stackFile(cmd)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if supervise {
				return superviseUp(cmd.Context(), out, file, session.UpOptions{
					Args: args, External: external, KeepGoing: keepGoing, KeepAlive: true, ForceSetup: setup,
				})
			}
			if live, err := liveSession(file); err != nil {
				return err
			} else if live != "" {
				if len(external) > 0 || keepGoing {
					return fmt.Errorf("stack %q is already up; --external and --keep-going apply at startup", live)
				}
				return startInRunning(cmd.Context(), out, file, args, setup)
			}
			opts := session.UpOptions{Args: args, External: external, KeepGoing: keepGoing, ForceSetup: setup}
			if detach {
				return upDetached(cmd.Context(), out, cmd.ErrOrStderr(), file, opts)
			}
			deps := session.Deps{Docker: newDocker, Environ: os.Environ()}
			if in := cmd.InOrStdin(); !noTUI && interactive(in, out) {
				return upTUI(cmd.Context(), in, out, file, opts, deps)
			}
			return upPlain(cmd.Context(), out, file, opts, deps, !noColor && isTerminal(out))
		},
	}
	cmd.Flags().StringArrayVar(&external, "external", nil, "a service you run yourself; proteus waits for it (repeatable)")
	cmd.Flags().BoolVar(&keepGoing, "keep-going", false, "carry on when a component fails to start")
	cmd.Flags().BoolVar(&noColor, "no-color", false, "disable coloured log prefixes")
	cmd.Flags().BoolVar(&noTUI, "no-tui", false, "print plain prefixed logs instead of the terminal UI")
	cmd.Flags().BoolVar(&setup, "setup", false, "run setup steps even when their inputs are unchanged")
	cmd.Flags().BoolVarP(&detach, "detach", "d", false, "start the stack in the background; stop it with 'proteus down'")
	cmd.Flags().BoolVar(&supervise, "supervise", false, "run as the background supervisor of a detached up")
	_ = cmd.Flags().MarkHidden("supervise")
	return cmd
}

// upPlain runs the session with prefixed logs on out until interrupted.
func upPlain(ctx context.Context, out io.Writer, file string, opts session.UpOptions, deps session.Deps, color bool) error {
	ctx, _, stop := interruptContext(ctx, func() { forceKill(file) })
	defer stop()
	deps.Out, deps.Color = out, color
	return upFunc(ctx, file, opts, deps)
}

// superviseUp is the detached supervisor: the plain session, kept alive until
// `proteus down`. It skips the live-session check, so a stack that is already
// up fails on session.Up's lock and the waiting parent reports it.
func superviseUp(ctx context.Context, out io.Writer, file string, opts session.UpOptions) error {
	return upPlain(ctx, out, file, opts, session.Deps{Docker: newDocker, Environ: os.Environ()}, false)
}

// liveSession returns the name of the stack when a session is running it: the
// run lock is held and the session answers on its control socket. A held lock
// with no answer is left to `up`, which reports the conflict; a free lock
// means no session, whatever stale socket file remains.
func liveSession(file string) (string, error) {
	s, err := stack.Parse(file)
	if err != nil {
		return "", err
	}
	dir := state.For(s)
	release, err := dir.Lock()
	if err == nil {
		release()
		return "", nil
	}
	if !errors.Is(err, state.ErrLocked) {
		return "", err
	}
	if _, err := callFunc(dir.Socket(), session.Request{Cmd: "status"}); err != nil {
		return "", nil
	}
	return s.Name, nil
}

// startInRunning asks the live session to start the services args select,
// and reports what it did with each. The session decides which are new; its
// needs that are absent are started as dependencies, so no absent-need
// warnings arise. Services the session runs as external are the user's, so
// they are left out silently rather than reported as failures.
func startInRunning(ctx context.Context, out io.Writer, file string, args []string, forceSetup bool) error {
	s, err := stack.Load(file)
	if err != nil {
		return err
	}
	p, err := plan.Select(s, args, nil)
	if err != nil {
		return err
	}
	socket := state.For(s).Socket()
	status, err := callFunc(socket, session.Request{Cmd: "status"})
	if err != nil {
		return notRunning(s.Name)
	}
	var names []string
	for _, name := range p.Order {
		if p.States[name] == plan.Selected && status.Services[name] != "external" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	reply, err := callFunc(socket, session.Request{Cmd: "start", Services: names, Setup: forceSetup})
	if err != nil {
		return notRunning(s.Name)
	}
	if reply.Error != "" {
		return errors.New(reply.Error)
	}
	failed := false
	for _, r := range reply.Results {
		fmt.Fprintln(out, describe(r))
		failed = failed || strings.HasPrefix(r.Outcome, "failed: ")
	}
	if failed {
		return exitError{code: 1}
	}
	return nil
}

// describe is the line reporting one start result.
func describe(r session.StartResult) string {
	switch {
	case r.Outcome == "started":
		return "started " + r.Service
	case r.Outcome == "already running":
		return r.Service + " was already running"
	case strings.HasPrefix(r.Outcome, "failed: "):
		return "failed to start " + r.Service + ": " + strings.TrimPrefix(r.Outcome, "failed: ")
	default:
		return r.Service + " " + r.Outcome
	}
}

// interruptContext returns a context cancelled by the first SIGINT, SIGTERM or
// SIGHUP (a closed terminal), or by calling interrupt, which counts as a
// signal. A second, arriving while the stack is tearing down, calls force.
func interruptContext(parent context.Context, force func()) (ctx context.Context, interrupt, stop func()) {
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	ctx, stopWatch := interruptOn(parent, sigs, force)
	interrupt = func() {
		select {
		case sigs <- os.Interrupt:
		default:
		}
	}
	return ctx, interrupt, func() {
		signal.Stop(sigs)
		stopWatch()
	}
}

// interruptOn is interruptContext reading signals from sigs. The watcher
// outlives the cancelled context so it can see the second signal; it ends
// when the returned stop function is called or the parent is done.
func interruptOn(parent context.Context, sigs <-chan os.Signal, force func()) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	var once sync.Once
	go func() {
		for _, act := range []func(){cancel, force} {
			select {
			case <-done:
				return
			default:
			}
			select {
			case <-sigs:
				act()
			case <-done:
				return
			case <-parent.Done():
				return
			}
		}
	}()
	return ctx, func() {
		once.Do(func() { close(done) })
		cancel()
	}
}

// forceKill SIGKILLs every process group the stack's run record names and
// exits with the conventional interrupted status.
func forceKill(file string) {
	if s, err := stack.Parse(file); err == nil {
		if rec, ok, _ := state.For(s).ReadRunning(); ok {
			killGroups(rec)
		}
	}
	os.Exit(exitInterrupted)
}

func killGroups(rec state.Running) {
	for _, p := range rec.Procs {
		if p.PGID > 0 {
			_ = syscall.Kill(-p.PGID, syscall.SIGKILL)
		}
	}
}

// isTerminal reports whether w is a character device such as a terminal.
func isTerminal(w any) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
