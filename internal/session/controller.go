//go:build unix

package session

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/oneroar/proteus/internal/plan"
)

// Component kinds in a Snapshot.
const (
	kindService = "service"
	kindInfra   = "infra"
	kindMock    = "mock"
)

// States of infra and mocks, and the transient one teardown reports for
// every component it stops.
const (
	stateStarting = "starting"
	stateHealthy  = "healthy"
	stateFailed   = "failed"
	stateStopping = "stopping"
	stateDown     = "down"
)

// Component is one row of a Snapshot. Port is the configured host port, the
// Proteus engine's for "proteus", and 0 when there is none; PID is 0 unless a
// process of the session is running.
type Component struct {
	Name, Kind, State string // Kind: "service" | "infra" | "mock"
	Port, PID         int
}

// Snapshot is the stack as the session knows it. Components lists every
// service of the stack sorted by name, then the plan's infra, sorted, then,
// when the plan has mocks, the Proteus engine serving them as one "proteus"
// row of kind "mock". Profile is the one the session started with.
type Snapshot struct {
	Stack, Profile string
	Components     []Component
}

// StartResult is the outcome of starting one requested service.
type StartResult struct{ Service, Outcome string }

// EventKind tells the two kinds of Event apart.
type EventKind int

const (
	// StateChanged reports a component's new State.
	StateChanged EventKind = iota
	// Notice is a message for the user about a change to the running stack.
	Notice
)

// Event is published on Deps.Events.
type Event struct {
	Kind      EventKind
	Component string // "" for stack-wide notices
	State     string // StateChanged only
	Message   string // Notice only
}

// Controller changes a running stack. Start, Stop and Restart are serialised
// with each other and with the initial startup: each waits for the changes
// requested before it, and is never refused for being concurrent. Status
// never waits.
type Controller interface {
	Status() Snapshot
	// Start and Restart run setup steps even when unchanged with forceSetup.
	Start(ctx context.Context, names []string, forceSetup bool) ([]StartResult, error)
	Stop(ctx context.Context, name string) error
	Restart(ctx context.Context, name string, forceSetup bool) error
}

// current is the plan the session runs and its resolution. It is replaced
// under session.mu, by resolve before the worker's first op and by the worker
// after; any other goroutine reads it under session.mu.
type current struct {
	plan plan.Plan
	res  plan.Resolution
}

// op is one queued change. ctx is the requester's: an op whose requester gave
// up before it ran is skipped. done is buffered, so the worker never blocks.
type op struct {
	ctx  context.Context
	run  func(context.Context) error
	done chan error
}

// opQueue is how many requests may wait before submitters block; they are
// never refused.
const opQueue = 32

// work runs queued ops one at a time, in order, on ctx, until ctx is
// cancelled or the session is ending; closing workerDone then lets
// submitters still waiting give up. After each op supervision re-checks the
// stack, since an exit during an op is not acted on while it runs.
func (s *session) work(ctx context.Context) {
	defer close(s.workerDone)
	for {
		select {
		case <-ctx.Done():
			return
		case o := <-s.ops:
			if ctx.Err() != nil || !s.claim() {
				o.done <- errShuttingDown
				return
			}
			if err := o.ctx.Err(); err != nil {
				s.unclaim()
				o.done <- err
				continue
			}
			err := o.run(ctx)
			s.unclaim()
			o.done <- err
			s.notifyExit()
		}
	}
}

// claim marks an op as running, unless the session is ending. Deciding both
// under s.mu means no op starts once allExited or a failed startup has ended
// the session.
func (s *session) claim() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.busy = true
	return true
}

func (s *session) unclaim() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.busy = false
}

// end marks the session as ending: no further op runs and no host process
// starts. Teardown follows.
func (s *session) end() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
}

// enqueue queues run behind every earlier op and returns where its result
// arrives.
func (s *session) enqueue(ctx context.Context, run func(context.Context) error) (<-chan error, error) {
	o := op{ctx: ctx, run: run, done: make(chan error, 1)}
	select {
	case s.ops <- o:
		return o.done, nil
	case <-s.workerDone:
		return nil, errShuttingDown
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// submit queues run and waits for its result. A caller that gives up stops
// waiting; an op already running carries on.
func (s *session) submit(ctx context.Context, run func(context.Context) error) error {
	done, err := s.enqueue(ctx, run)
	if err != nil {
		return err
	}
	return s.await(ctx, done)
}

// await waits for a queued op's result. Once the worker has stopped, an op it
// never ran fails with errShuttingDown.
func (s *session) await(ctx context.Context, done <-chan error) error {
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-s.workerDone:
		select {
		case err := <-done:
			return err
		default:
			return errShuttingDown
		}
	}
}

// Status reads the session's own record of each component; it never calls
// Docker.
func (s *session) Status() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.cur.plan
	snap := Snapshot{Stack: p.Stack.Name, Profile: s.profile}
	for _, name := range slices.Sorted(maps.Keys(p.Stack.Services)) {
		c := Component{Name: name, Kind: kindService, State: s.status[name], Port: p.Stack.Services[name].Port}
		if hp := s.procs[name]; hp != nil {
			if _, exited := hp.proc.Exit(); !exited {
				c.PID = hp.proc.PID()
			}
		}
		snap.Components = append(snap.Components, c)
	}
	for _, name := range p.Infra {
		snap.Components = append(snap.Components, Component{
			Name: name, Kind: kindInfra, State: s.containerState(name), Port: p.Stack.Infra[name].Port,
		})
	}
	if p.NeedsProteus() {
		snap.Components = append(snap.Components, Component{
			Name: proteusComponent, Kind: kindMock, State: s.containerState(proteusComponent), Port: p.Stack.Proteus.Port,
		})
	}
	return snap
}

// containerState is a compose component's state; s.mu is held.
func (s *session) containerState(name string) string {
	if st, ok := s.containers[name]; ok {
		return st
	}
	return stateStarting
}

// Stop stops a running host service with the stop grace and marks it
// stopped. It stays selected, so its URL still resolves for the services
// that reference it.
func (s *session) Stop(ctx context.Context, name string) error {
	return s.submit(ctx, func(context.Context) error { return s.stop(name) })
}

// Restart stops a host service, if it still runs, and starts it again,
// returning once it is ready. Its env is resolved against the current plan,
// so it picks up the URLs of services started since it last started.
func (s *session) Restart(ctx context.Context, name string, forceSetup bool) error {
	return s.submit(ctx, func(ctx context.Context) error { return s.restart(ctx, name, forceSetup) })
}

func (s *session) stop(name string) error {
	s.mu.Lock()
	hp := s.procs[name]
	if hp == nil {
		s.mu.Unlock()
		return fmt.Errorf("%s is not running", name)
	}
	if _, exited := hp.proc.Exit(); exited {
		s.mu.Unlock()
		return fmt.Errorf("%s is not running", name)
	}
	hp.stopping = true
	s.mu.Unlock()

	stopProc(hp, s.opts.StopGrace)

	s.mu.Lock()
	delete(s.procs, name)
	s.setStatusLocked(name, statusStopped)
	err := s.writeRunningLocked()
	s.mu.Unlock()
	s.notify(name, name+" stopped")
	return err
}

func (s *session) restart(ctx context.Context, name string, forceSetup bool) error {
	if err := s.refreshSecrets(ctx, s.cur.plan); err != nil {
		return fmt.Errorf("%s failed to start: %w", name, err)
	}
	if err := s.replacePlan(s.cur.plan); err != nil {
		return err
	}
	svc, ok := s.resolved(name)
	if !ok {
		return fmt.Errorf("%s is not running", name)
	}
	if svc.External {
		return fmt.Errorf("%s is external; restart it yourself", name)
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errShuttingDown
	}
	hp := s.procs[name]
	if hp != nil {
		hp.stopping = true
	}
	s.setStatusLocked(name, statusStarting)
	s.mu.Unlock()

	if hp != nil {
		stopProc(hp, s.opts.StopGrace)
	}
	if err := s.bringUp(ctx, svc, forceSetup); err != nil {
		s.setStatus(name, statusAbsent)
		return fmt.Errorf("%s failed to start: %w", name, err)
	}
	return nil
}

// resolved is a service of the current plan as it would start now.
func (s *session) resolved(name string) (plan.ResolvedService, bool) {
	i := slices.IndexFunc(s.cur.res.Services, func(svc plan.ResolvedService) bool { return svc.Name == name })
	if i < 0 {
		return plan.ResolvedService{}, false
	}
	return s.cur.res.Services[i], true
}

// replacePlan resolves p with the session's inputs and makes it current.
func (s *session) replacePlan(p plan.Plan) error {
	res, err := plan.Resolve(p, s.inputs)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cur = current{plan: p, res: res}
	return nil
}

// publisher delivers events without ever blocking the session. A
// StateChanged that finds the channel full is dropped, since Status can
// always be re-read; a Notice is queued and delivered in order by a single
// goroutine. With no channel, notices print as "! <msg>" lines.
type publisher struct {
	ch   chan<- Event
	line func(string)

	mu       sync.Mutex
	pending  []Event
	flushing bool
}

func (p *publisher) publish(e Event) {
	if p.ch == nil {
		if e.Kind == Notice {
			p.line("! " + e.Message)
		}
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.pending) == 0 {
		select {
		case p.ch <- e:
			return
		default:
		}
	}
	if e.Kind != Notice {
		return
	}
	p.pending = append(p.pending, e)
	if !p.flushing {
		p.flushing = true
		go p.flush()
	}
}

func (p *publisher) flush() {
	for {
		p.mu.Lock()
		if len(p.pending) == 0 {
			p.flushing = false
			p.mu.Unlock()
			return
		}
		e := p.pending[0]
		p.mu.Unlock()
		p.ch <- e
		p.mu.Lock()
		p.pending = p.pending[1:]
		p.mu.Unlock()
	}
}
