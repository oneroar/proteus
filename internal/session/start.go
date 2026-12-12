//go:build unix

package session

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/runner"
	"github.com/oneroar/proteus/internal/stack"
	"github.com/oneroar/proteus/internal/tmpl"
)

// Start outcomes.
const (
	outcomeStarted        = "started"
	outcomeAlreadyRunning = "already running"
	outcomeDependency     = "started as a dependency of "
	outcomeFailed         = "failed: "
)

// Start grows the running stack by the named services and the needs of
// theirs that are absent or stopped, bringing up the infra and mocks they
// need first. It returns one result per requested name, in the order they
// were settled, plus one per need it started; a failure fails alone and the
// stack keeps running.
func (s *session) Start(ctx context.Context, names []string, forceSetup bool) ([]StartResult, error) {
	var results []StartResult
	err := s.submit(ctx, func(ctx context.Context) error {
		var err error
		results, err = s.grow(ctx, names, forceSetup)
		return err
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

// grow is Start's op. The grown plan becomes current before anything starts,
// so teardown collects whatever it starts even when cancelled midway. A
// service that fails to start stays selected, with status absent, so a later
// start retries it.
func (s *session) grow(ctx context.Context, names []string, forceSetup bool) ([]StartResult, error) {
	s.mu.Lock()
	old := s.cur.plan
	status := maps.Clone(s.status)
	s.mu.Unlock()

	results, wanted := settle(old, status, names)
	if len(wanted) == 0 {
		return results, nil
	}
	launch := launchSet(old.Stack, status, wanted)
	p, res, err := s.growPlan(ctx, old, launch)
	if err != nil {
		for _, name := range wanted {
			results = append(results, StartResult{name, outcomeFailed + err.Error()})
		}
		return results, nil
	}

	for name := range launch {
		s.collect(name)
	}
	blocked := s.growContainers(ctx, p, launch)
	if ctx.Err() != nil {
		return nil, errShuttingDown
	}
	var started []string
	for _, svc := range res.Services {
		requester, ok := launch[svc.Name]
		if !ok {
			continue
		}
		if cause := blockedBy(p.Stack, svc.Name, blocked); cause != "" {
			s.notify(svc.Name, svc.Name+" failed to start: "+cause)
			if requester == "" {
				results = append(results, StartResult{svc.Name, outcomeFailed + cause})
			}
			continue
		}
		if err := s.bringUp(ctx, svc, forceSetup); err != nil {
			if ctx.Err() != nil {
				return nil, errShuttingDown
			}
			s.setStatus(svc.Name, statusAbsent)
			s.notify(svc.Name, fmt.Sprintf("%s failed to start: %v", svc.Name, err))
			results = append(results, StartResult{svc.Name, outcomeFailed + err.Error()})
			s.noticeStale(old, p, started)
			return append(results, notStarted(res, launch, svc.Name, results)...), nil
		}
		outcome := outcomeStarted
		if requester != "" {
			outcome = outcomeDependency + requester
		}
		s.notify(svc.Name, svc.Name+" "+outcome)
		results = append(results, StartResult{svc.Name, outcome})
		started = append(started, svc.Name)
	}

	s.noticeStale(old, p, started)
	return results, nil
}

// noticeStale names each ready service, not among started, that references
// a service of started the old plan did not select. Only those rendered as
// "" when it started: a stopped or failed service stays selected, so its URL
// already resolved.
func (s *session) noticeStale(old, p plan.Plan, started []string) {
	added := slices.DeleteFunc(slices.Clone(started), func(name string) bool { return old.States[name] != plan.Absent })
	if len(added) == 0 {
		return
	}
	s.mu.Lock()
	ready := slices.DeleteFunc(slices.Clone(p.Order), func(name string) bool {
		return s.status[name] != statusReady || slices.Contains(started, name)
	})
	s.mu.Unlock()
	for _, n := range staleReferences(p.Stack, ready, added) {
		s.notify(n.service, fmt.Sprintf("%s references %s; restart it to pick up %s's URL", n.service, n.target, n.target))
	}
}

// collect stops what is left of a service's exited process, whose group may
// still hold children and its port, before it starts again.
func (s *session) collect(name string) {
	s.mu.Lock()
	hp := s.procs[name]
	if hp != nil {
		hp.stopping = true
	}
	s.mu.Unlock()
	if hp != nil {
		stopProc(hp, s.opts.StopGrace)
	}
}

// settle decides the requested names that need no starting: unknown and
// external ones fail, and running ones are already running. It returns
// their results in request order, and the names left to start.
func settle(p plan.Plan, status map[string]string, names []string) (results []StartResult, wanted []string) {
	for _, name := range names {
		if slices.Contains(wanted, name) || slices.ContainsFunc(results, func(r StartResult) bool { return r.Service == name }) {
			continue
		}
		_, known := p.Stack.Services[name]
		switch {
		case !known:
			results = append(results, StartResult{name, fmt.Sprintf("%sunknown service %q", outcomeFailed, name)})
		case p.States[name] == plan.External:
			results = append(results, StartResult{name, outcomeFailed + name + " is external"})
		case status[name] == statusReady:
			results = append(results, StartResult{name, outcomeAlreadyRunning})
		default:
			wanted = append(wanted, name)
		}
	}
	return results, wanted
}

// launchSet maps every service Start brings up to the requester it is
// started for: "" for the wanted names themselves, otherwise the first
// wanted name, in order, whose transitive service needs reach it. Only needs
// that are absent, stopped or exited are started; walking carries on through
// running ones, but not through external ones, whose needs are the user's to
// run.
func launchSet(st stack.Stack, status map[string]string, wanted []string) map[string]string {
	launch := make(map[string]string, len(wanted))
	for _, name := range wanted {
		launch[name] = ""
	}
	for _, requester := range wanted {
		seen := map[string]bool{}
		var walk func(string)
		walk = func(name string) {
			for _, need := range st.Services[name].Needs {
				if _, isService := st.Services[need]; !isService || seen[need] {
					continue
				}
				seen[need] = true
				if status[need] == statusExternal {
					continue
				}
				if _, ok := launch[need]; !ok && startable(status[need]) {
					launch[need] = requester
				}
				walk(need)
			}
		}
		walk(requester)
	}
	return launch
}

// startable reports whether a need in this status is started for the
// service that needs it.
func startable(status string) bool {
	return status == statusAbsent || status == statusStopped || strings.HasPrefix(status, statusExitedPrefix)
}

// growPlan selects and resolves the current selection grown by launch,
// makes it current, and records it in the run record as a service list. When
// the record cannot be written, the plan and record stay as they were.
func (s *session) growPlan(ctx context.Context, old plan.Plan, launch map[string]string) (plan.Plan, plan.Resolution, error) {
	selection := slices.Collect(maps.Keys(launch))
	for name, st := range old.States {
		if st == plan.Selected && !slices.Contains(selection, name) {
			selection = append(selection, name)
		}
	}
	slices.Sort(selection)
	p, err := plan.SelectServices(old.Stack, selection, old.External)
	if err != nil {
		return plan.Plan{}, plan.Resolution{}, err
	}
	if err := s.refreshSecrets(ctx, p); err != nil {
		return plan.Plan{}, plan.Resolution{}, err
	}
	res, err := plan.Resolve(p, s.inputs)
	if err != nil {
		return plan.Plan{}, plan.Resolution{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, prevArgs, prevServiceArgs := s.cur, s.args, s.serviceArgs
	s.cur, s.args, s.serviceArgs = current{plan: p, res: res}, selection, true
	if err := s.writeRunningLocked(); err != nil {
		s.cur, s.args, s.serviceArgs = prev, prevArgs, prevServiceArgs
		return plan.Plan{}, plan.Resolution{}, err
	}
	return p, res, nil
}

// growContainers checks the ports of what Start brings up, then brings up
// the plan's compose components that are not healthy, and force-recreates
// the Proteus engine when it lacks a mock of the plan, which resets every
// mock's state.
// It returns why each component that is not up cannot be used: its port is
// taken, or compose failed. A component that never reaches compose for
// either reason is recorded as failed, unless it is already healthy, as the
// engine is when only its recreate is blocked.
func (s *session) growContainers(ctx context.Context, p plan.Plan, launch map[string]string) map[string]string {
	s.mu.Lock()
	containers := maps.Clone(s.containers)
	s.mu.Unlock()
	healthy := func(name string) bool { return containers[name] == stateHealthy }

	newMocks := slices.DeleteFunc(slices.Clone(p.Mocks), func(m string) bool { return slices.Contains(s.engineMocks, m) })
	ports := map[string]int{}
	for name := range launch {
		ports[name] = p.Stack.Services[name].Port
	}
	var components []string
	for _, name := range p.Infra {
		if !healthy(name) {
			components = append(components, name)
			ports[name] = p.Stack.Infra[name].Port
		}
	}
	recreate := healthy(proteusComponent) && len(newMocks) > 0
	if p.NeedsProteus() && !healthy(proteusComponent) {
		ports[proteusComponent] = p.Stack.Proteus.Port
	}
	if p.NeedsProteus() && (!healthy(proteusComponent) || recreate) {
		components = append(components, proteusComponent)
	}

	blocked := map[string]string{}
	for _, b := range runner.CheckPorts(ports) {
		blocked[b.Component] = portInUse(b)
	}
	var taken []string
	components = slices.DeleteFunc(components, func(name string) bool {
		if blocked[name] == "" {
			return false
		}
		taken = append(taken, name)
		return true
	})
	s.markFailed(taken)
	if len(components) == 0 {
		return blocked
	}

	dk, err := s.compose(ctx)
	if err != nil {
		for _, name := range components {
			blocked[name] = err.Error()
		}
		s.markFailed(slices.DeleteFunc(components, healthy))
		return blocked
	}
	fresh := slices.DeleteFunc(slices.Clone(components), func(name string) bool { return recreate && name == proteusComponent })
	up, ok := s.growCompose(ctx, dk, fresh, false, blocked)
	if ok && recreate {
		var engine []string
		engine, ok = s.growCompose(ctx, dk, []string{proteusComponent}, true, blocked)
		if len(engine) > 0 {
			s.unfollow(proteusComponent)
			for _, m := range newMocks {
				s.notify(proteusComponent, fmt.Sprintf("proteus restarted to add mock %s; mock state was reset", m))
			}
			up = append(up, engine...)
		}
	}
	if !ok {
		return blocked
	}
	if err := s.follow(dk, up); err != nil {
		s.notify("", "could not follow container logs: "+err.Error())
	}
	return blocked
}

// growCompose brings up components for growContainers, force-recreating them
// when recreate is set, and records in blocked why each that failed did.
// It returns the components that came up, and false when ctx was cancelled.
func (s *session) growCompose(ctx context.Context, dk Docker, components []string, recreate bool, blocked map[string]string) ([]string, bool) {
	if len(components) == 0 {
		return nil, true
	}
	failed, up, err := s.composeUp(ctx, dk, components, recreate)
	if ctx.Err() != nil {
		return nil, false
	}
	for _, name := range failed {
		blocked[name] = fmt.Sprintf("%s failed to start: %v", name, err)
		if tail := s.containerTail(ctx, dk, name); len(tail) > 0 {
			s.mux.Note(name, strings.Join(tail, "\n"))
		}
	}
	return up, true
}

// unfollow stops following a component's logs, so a recreated container is
// followed afresh.
func (s *session) unfollow(name string) {
	if f, ok := s.followers[name]; ok {
		f.Stop(s.opts.StopGrace)
		delete(s.followers, name)
	}
}

// blockedBy is why name cannot start: the cause recorded for it or for one of
// its transitive needs, a mock standing for the Proteus engine; "" when
// nothing blocks it.
func blockedBy(st stack.Stack, name string, blocked map[string]string) string {
	if cause := blocked[name]; cause != "" {
		return cause
	}
	for _, need := range st.Services[name].Needs {
		if _, mock := st.Mocks[need]; mock {
			need = proteusComponent
		}
		if _, isService := st.Services[need]; isService {
			if cause := blockedBy(st, need, blocked); cause != "" {
				return cause
			}
		} else if cause := blocked[need]; cause != "" {
			return cause
		}
	}
	return ""
}

// notStarted fails the requested services left unsettled after failed.
func notStarted(res plan.Resolution, launch map[string]string, failed string, settled []StartResult) []StartResult {
	var out []StartResult
	for _, svc := range res.Services {
		requester, ok := launch[svc.Name]
		if !ok || requester != "" || slices.ContainsFunc(settled, func(r StartResult) bool { return r.Service == svc.Name }) {
			continue
		}
		out = append(out, StartResult{svc.Name, fmt.Sprintf("%snot started because %s failed", outcomeFailed, failed)})
	}
	return out
}

// staleRef is a running service whose spec references a service started
// after it.
type staleRef struct{ service, target string }

// staleReferences finds, for each of running in order, every service of
// started whose url or port its run, ready or env templates reference. Those
// rendered as "" when it started, and still do until it restarts.
func staleReferences(st stack.Stack, running, started []string) []staleRef {
	var out []staleRef
	for _, name := range running {
		svc := st.Services[name]
		templates := append([]string{svc.Run, svc.Ready}, slices.Collect(maps.Values(svc.Env))...)
		refs := map[string]bool{}
		for _, t := range templates {
			parsed, _ := tmpl.Refs(t)
			for _, ref := range parsed {
				if ref.Field == "url" || ref.Field == "port" {
					refs[ref.Scope] = true
				}
			}
		}
		for _, target := range started {
			if refs[target] {
				out = append(out, staleRef{name, target})
			}
		}
	}
	return out
}

func portInUse(b runner.Busy) string {
	msg := fmt.Sprintf("port %d for %s is in use", b.Port, b.Component)
	if b.PID > 0 {
		msg += fmt.Sprintf(" by pid %d", b.PID)
	}
	return msg
}
