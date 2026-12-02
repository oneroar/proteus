//go:build unix

package session

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/runner"
)

// teardown stops everything the session started and gives up the stack:
// host services by level, dependants first; then the logs followers and the
// compose project; then the run record, the socket and the lock. Each
// component it stops goes "stopping", then "stopped" for a service or "down"
// for infra and mocks. It writes nothing to the output, so a stuck terminal
// cannot hold it up, and runs on its own context because the run's own is
// usually cancelled by now. The worker has stopped, so the plan is settled.
func (s *session) teardown() error {
	s.mu.Lock()
	s.closed = true
	procs := make(map[string]*hostProc, len(s.procs))
	for name, hp := range s.procs {
		hp.stopping = true
		procs[name] = hp
	}
	s.mu.Unlock()

	if s.ln != nil {
		_ = s.ln.Close()
	}
	p := s.cur.plan
	for _, level := range stopLevels(p) {
		s.stopAll(level, procs)
	}
	var wg sync.WaitGroup
	for _, f := range s.followers {
		wg.Go(func() { f.Stop(s.opts.StopGrace) })
	}
	wg.Wait()

	var err error
	if s.docker != nil {
		components := composeComponents(p)
		s.mu.Lock()
		s.setContainersLocked(components, stateStopping)
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), teardownTimeout)
		err = s.docker.Down(ctx, false)
		cancel()
		if err == nil {
			s.mu.Lock()
			s.setContainersLocked(components, stateDown)
			s.mu.Unlock()
			err = removeGenerated(s.dir)
		}
	}
	s.handlers.Wait()
	err = errors.Join(err, s.dir.ClearRunning())
	if s.ln != nil {
		if rerr := os.Remove(s.dir.Socket()); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			err = errors.Join(err, rerr)
		}
	}
	s.release()
	return err
}

// stopAll stops the named services of procs concurrently. Only those still
// running are reported stopping and stopped; an exited one keeps its status.
func (s *session) stopAll(names []string, procs map[string]*hostProc) {
	var wg sync.WaitGroup
	for _, name := range names {
		hp, ok := procs[name]
		if !ok {
			continue
		}
		_, exited := hp.proc.Exit()
		if !exited {
			s.setStatus(name, stateStopping)
		}
		wg.Go(func() {
			stopProc(hp, s.opts.StopGrace)
			if !exited {
				s.setStatus(name, statusStopped)
			}
		})
	}
	wg.Wait()
}

// stopProc stops a host process. One that had already exited may have left
// children in its group, so its group is killed too.
func stopProc(hp *hostProc, grace time.Duration) {
	if _, exited := hp.proc.Exit(); exited {
		runner.KillGroup(hp.proc.PGID(), grace)
		return
	}
	hp.proc.Stop(grace)
}

// stopLevels groups the plan's services for stopping: a service's level is
// the length of its longest chain of needs within the plan, and the deepest
// level comes first, so dependants stop before what they need while
// unrelated services stop together. Names within a level are sorted.
func stopLevels(p plan.Plan) [][]string {
	depth := make(map[string]int, len(p.Order))
	deepest := 0
	for _, name := range p.Order {
		d := 0
		for _, need := range p.Stack.Services[name].Needs {
			if nd, ok := depth[need]; ok {
				d = max(d, nd+1)
			}
		}
		depth[name] = d
		deepest = max(deepest, d)
	}
	if len(p.Order) == 0 {
		return nil
	}
	levels := make([][]string, deepest+1)
	for _, name := range p.Order {
		i := deepest - depth[name]
		levels[i] = append(levels[i], name)
	}
	for _, l := range levels {
		slices.Sort(l)
	}
	return levels
}
