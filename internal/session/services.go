//go:build unix

package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/runner"
	"github.com/oneroar/proteus/internal/state"
)

// Service states reported over the control socket.
const (
	statusStarting = "starting"
	// statusSettingUp is a service whose setup steps are running.
	statusSettingUp = "setting up"
	statusReady     = "ready"
	statusExternal  = "external"
	statusAbsent    = "absent"
	statusStopped   = "stopped"
	// statusExitedPrefix starts "exited (code N)".
	statusExitedPrefix = "exited"
)

var (
	errAllExited    = errors.New("all services exited")
	errShuttingDown = errors.New("the stack is shutting down")
)

// session is one `up` run. Fields above mu are set before the control socket
// serves, or only by the worker, which runs every change to the stack; the
// worker and teardown, which runs once the worker has stopped, read them
// freely. Fields from mu on, and cur when read off the worker, are guarded by
// mu.
type session struct {
	dir     state.Dir
	opts    UpOptions
	deps    Deps
	out     io.Writer
	mux     *runner.Mux
	events  *publisher
	release func()
	started time.Time

	inputs      plan.Inputs
	profile     string // the profile the session started with
	docker      Docker // set once the compose project may have containers
	followers   map[string]*runner.Proc
	engineMocks []string // the mocks the Proteus engine last came up with
	ln          net.Listener
	handlers    sync.WaitGroup
	exited      chan struct{} // signalled when a ready service exits
	ops         chan op
	workerDone  chan struct{} // closed once the worker has stopped

	mu          sync.Mutex
	cur         current
	procs       map[string]*hostProc
	status      map[string]string // every service of the stack
	containers  map[string]string // compose components (infra and "proteus"), once compose ran
	failed      []string          // compose components that did not come up
	args        []string          // the run record's Args: as given, then the grown selection
	serviceArgs bool              // args is a service list, once the stack grew
	busy        bool              // an op is running
	closed      bool
}

// hostProc is one started instance of a host service.
type hostProc struct {
	proc *runner.Proc
	gone chan struct{} // closed once the process has exited

	ready    bool // guarded by session.mu
	stopping bool // guarded by session.mu; its exit is expected, not reported
	setup    bool // a setup step: waited for by its runner, never watched
}

// newMux delivers log lines to the Deps' Sink, or as plain lines to out.
func newMux(d Deps, out io.Writer, logDir string) *runner.Mux {
	if d.Sink != nil {
		return runner.NewMuxWithSink(d.Sink, logDir)
	}
	return runner.NewMux(out, d.Color, logDir)
}

func newSession(p plan.Plan, dir state.Dir, o UpOptions, d Deps, out io.Writer, release func()) *session {
	status := make(map[string]string, len(p.States))
	for name := range p.States {
		status[name] = statusAbsent
	}
	for _, name := range p.Order {
		status[name] = statusStarting
	}
	s := &session{
		dir:        dir,
		opts:       o,
		deps:       d,
		out:        out,
		mux:        newMux(d, out, dir.LogDir()),
		release:    release,
		started:    time.Now(),
		profile:    p.Profile,
		followers:  map[string]*runner.Proc{},
		exited:     make(chan struct{}, 1),
		ops:        make(chan op, opQueue),
		workerDone: make(chan struct{}),
		cur:        current{plan: p},
		procs:      map[string]*hostProc{},
		status:     status,
		containers: map[string]string{},
		args:       o.Args,
	}
	s.events = &publisher{ch: d.Events, line: s.line}
	return s
}

// startServices brings every service up in Order. Starting one at a time and
// waiting for it to be ready means every service's needs are ready before it
// starts.
func (s *session) startServices(ctx context.Context) error {
	for _, svc := range s.cur.res.Services {
		err := s.bringUp(ctx, svc, s.opts.ForceSetup)
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.setStatus(svc.Name, statusAbsent)
		s.printTail(svc.Name, s.mux.Tail(svc.Name, tailLines))
		if err := s.startFailed([]string{svc.Name}, err); err != nil {
			return err
		}
	}
	return nil
}

// bringUp starts a host service, or for an External one only waits for it,
// and returns once it is ready. Its setup steps run first; forceSetup runs
// them whatever their fingerprints say. A host process that fails is
// stopped again.
func (s *session) bringUp(ctx context.Context, svc plan.ResolvedService, forceSetup bool) error {
	if !svc.External && len(svc.Setup) > 0 {
		s.setStatus(svc.Name, statusSettingUp)
		if err := s.runSetup(ctx, svc, forceSetup); err != nil {
			return err
		}
	}
	s.setStatus(svc.Name, statusStarting)
	if svc.External {
		if err := runner.WaitReady(ctx, probe(svc), svc.ReadyTimeout); err != nil {
			return err
		}
		s.setStatus(svc.Name, statusExternal)
		s.mux.Note(svc.Name, "ready (external)")
		return nil
	}

	hp, err := s.spawn(svc)
	if err != nil {
		return err
	}
	if err := s.waitReady(ctx, hp, svc); err != nil {
		s.discard(svc.Name, hp)
		return err
	}
	s.mu.Lock()
	hp.ready = true
	s.setStatusLocked(svc.Name, statusReady)
	s.mu.Unlock()
	s.mux.Note(svc.Name, "ready")
	return nil
}

// spawn starts a host service and records it. A process that could not be
// recorded is stopped again, since no later run could find it.
func (s *session) spawn(svc plan.ResolvedService) (*hostProc, error) {
	hp, err := s.start(svc)
	if err != nil && hp != nil {
		s.discard(svc.Name, hp)
		return nil, err
	}
	return hp, err
}

// start launches the process and writes the run record. It refuses once the
// session is ending, so no process can start after teardown collected the
// running ones. On a record failure it returns the started process with the
// error.
func (s *session) start(svc plan.ResolvedService) (*hostProc, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errShuttingDown
	}
	proc, err := runner.Start(runner.Spec{
		Name: svc.Name, Dir: svc.Dir, Command: svc.Command, Env: environ(s.deps.Environ, svc.Env),
	}, s.mux)
	if err != nil {
		return nil, err
	}
	hp := &hostProc{proc: proc, gone: make(chan struct{})}
	s.procs[svc.Name] = hp
	go s.watch(svc.Name, hp)
	return hp, s.writeRunningLocked()
}

// waitReady waits for the service's probe, giving up early when the process
// exits first.
func (s *session) waitReady(ctx context.Context, hp *hostProc, svc plan.ResolvedService) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-hp.gone:
			cancel()
		case <-ctx.Done():
		}
	}()
	err := runner.WaitReady(ctx, probe(svc), svc.ReadyTimeout)
	if ex, done := hp.proc.Exit(); err != nil && done {
		return exitError(ex)
	}
	return err
}

// discard stops a host process that failed to start and forgets it.
func (s *session) discard(name string, hp *hostProc) {
	s.mu.Lock()
	hp.stopping = true
	s.mu.Unlock()
	hp.proc.Stop(s.opts.StopGrace)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.procs[name] == hp {
		delete(s.procs, name)
	}
	_ = s.writeRunningLocked()
}

// watch reports a ready service's unexpected exit with its last lines.
func (s *session) watch(name string, hp *hostProc) {
	ex := <-hp.proc.Done()
	close(hp.gone)
	s.mu.Lock()
	report := hp.ready && !hp.stopping
	if report {
		s.setStatusLocked(name, fmt.Sprintf("%s (code %d)", statusExitedPrefix, ex.Code))
	}
	s.mu.Unlock()
	if !report {
		return
	}
	fmt.Fprintf(s.out, "%s exited with code %d; last lines:\n%s", name, ex.Code, indent(s.mux.Tail(name, tailLines)))
	s.notifyExit()
}

func (s *session) notifyExit() {
	select {
	case s.exited <- struct{}{}:
	default:
	}
}

// supervise waits for ctx to be cancelled or, unless KeepAlive is set, for
// every started host service to exit.
func (s *session) supervise(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.exited:
			if !s.opts.KeepAlive && s.allExited() {
				return errAllExited
			}
		}
	}
}

// allExited reports whether every host process has exited, and if so ends
// the session, so no queued op can start anything. Services the user stopped
// are no longer among them, so a stop never counts as an exit; and nothing
// has exited for good while an op, such as a restart, is running.
func (s *session) allExited() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy || len(s.procs) == 0 {
		return false
	}
	for _, hp := range s.procs {
		if _, done := hp.proc.Exit(); !done {
			return false
		}
	}
	s.closed = true
	return true
}

func (s *session) setStatus(name, st string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setStatusLocked(name, st)
}

// setStatusLocked records a service's state and publishes it; s.mu is held.
func (s *session) setStatusLocked(name, st string) {
	s.status[name] = st
	s.events.publish(Event{Kind: StateChanged, Component: name, State: st})
}

// setContainersLocked records the state of compose components and publishes
// it; s.mu is held.
func (s *session) setContainersLocked(names []string, st string) {
	for _, name := range names {
		s.containers[name] = st
		s.events.publish(Event{Kind: StateChanged, Component: name, State: st})
	}
}

// notify publishes a notice about component, "" for the whole stack.
func (s *session) notify(component, msg string) {
	s.events.publish(Event{Kind: Notice, Component: component, Message: msg})
}

func (s *session) writeRunning() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeRunningLocked()
}

// writeRunningLocked records this run and its host processes; s.mu is held.
func (s *session) writeRunningLocked() error {
	procs := make(map[string]state.Proc, len(s.procs))
	for name, hp := range s.procs {
		procs[name] = state.Proc{PID: hp.proc.PID(), PGID: hp.proc.PGID()}
	}
	return s.dir.WriteRunning(state.Running{
		PID:         os.Getpid(),
		Args:        s.args,
		ServiceArgs: s.serviceArgs,
		External:    s.opts.External,
		Procs:       procs,
		Started:     s.started,
	})
}

// probe is the readiness check of a service: its ready URL, else its port,
// else none.
func probe(svc plan.ResolvedService) runner.Probe {
	if svc.Ready != "" {
		return runner.Probe{URL: svc.Ready}
	}
	return runner.Probe{Port: svc.Port}
}

func exitError(ex runner.Exit) error {
	if ex.Err != nil {
		return ex.Err
	}
	return fmt.Errorf("exited with code %d", ex.Code)
}
