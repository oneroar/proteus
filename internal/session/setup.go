//go:build unix

package session

import (
	"context"

	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/runner"
	"github.com/oneroar/proteus/internal/setup"
	"github.com/oneroar/proteus/internal/stack"
)

// runSetup runs svc's setup steps through setup.Run, which decides what to
// skip. Each step runs as the service's process while it lasts, so the run
// record, teardown and stale-run cleanup cover it like the service itself.
func (s *session) runSetup(ctx context.Context, svc plan.ResolvedService, force bool) error {
	spec := setup.Spec{Service: svc.Name, Dir: svc.Dir, Env: svc.Env, Steps: svc.Setup}
	store := setup.Store{Dir: s.dir.SetupDir()}
	note := func(msg string) { s.mux.Note(svc.Name, msg) }
	return setup.Run(ctx, spec, store, force, s.stepExec(svc), note)
}

// stepExec runs one step to completion. Cancelling ctx stops the step's
// process group.
func (s *session) stepExec(svc plan.ResolvedService) setup.Exec {
	return func(ctx context.Context, step stack.SetupStep) error {
		hp, err := s.startStep(svc, step)
		if err != nil {
			return err
		}
		defer s.forgetStep(svc.Name, hp)
		select {
		case ex := <-hp.proc.Done():
			close(hp.gone)
			if ex.Code != 0 || ex.Err != nil {
				return exitError(ex)
			}
			return nil
		case <-ctx.Done():
			s.mu.Lock()
			hp.stopping = true
			s.mu.Unlock()
			stopProc(hp, s.opts.StopGrace)
			return ctx.Err()
		}
	}
}

// startStep launches a step and records it, refusing once the session is
// ending, as start does for services.
func (s *session) startStep(svc plan.ResolvedService, step stack.SetupStep) (*hostProc, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errShuttingDown
	}
	proc, err := runner.Start(runner.Spec{
		Name: svc.Name, Dir: svc.Dir, Command: step.Run,
		Env: environ(s.deps.Environ, svc.Env), Prefix: "setup:" + step.Name + " | ",
	}, s.mux)
	if err != nil {
		return nil, err
	}
	hp := &hostProc{proc: proc, gone: make(chan struct{}), setup: true}
	s.procs[svc.Name] = hp
	if err := s.writeRunningLocked(); err != nil {
		hp.proc.Stop(s.opts.StopGrace)
		delete(s.procs, svc.Name)
		return nil, err
	}
	return hp, nil
}

func (s *session) forgetStep(name string, hp *hostProc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.procs[name] == hp {
		delete(s.procs, name)
		_ = s.writeRunningLocked()
	}
}
