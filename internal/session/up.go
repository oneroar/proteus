//go:build unix

// Package session runs a stack's lifecycle. Up brings infra, mocks and host
// services up in dependency order and supervises them until interrupted; Down
// stops a running session or cleans up after one that died.
package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oneroar/proteus/internal/docker"
	"github.com/oneroar/proteus/internal/gen"
	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/runner"
	"github.com/oneroar/proteus/internal/secrets"
	"github.com/oneroar/proteus/internal/stack"
	"github.com/oneroar/proteus/internal/state"
)

const (
	defaultStopGrace = 10 * time.Second
	composeWait      = 120 * time.Second
	teardownTimeout  = 30 * time.Second
	tailLines        = 20
	noticeWait       = 100 * time.Millisecond
	proteusComponent = "proteus"
)

// Docker is the part of docker.Compose a session drives.
type Docker interface {
	Available(ctx context.Context) error
	Up(ctx context.Context, services []string, wait time.Duration, recreate bool) error
	Down(ctx context.Context, volumes bool) error
	PS(ctx context.Context) ([]docker.Container, error)
	Logs(ctx context.Context, service string, tail int) (string, error)
	LogsCommand(service string) string
}

// Deps are the session's side-effecting collaborators.
type Deps struct {
	Docker  func(project, file string) Docker // docker.Compose in production
	Out     io.Writer
	Color   bool
	Environ []string
	// Sink, when set, receives every component's log lines in place of the
	// plain "<name> | line" output to Out.
	Sink runner.Sink

	// Events, when set, receives every component state change and every
	// notice, including the per-component progress of teardown. Sends never
	// block the session: a StateChanged that finds the channel full is
	// dropped (Controller.Status has the truth), while notices are queued and
	// delivered in order. When nil, notices print as "! <msg>" lines to Out.
	Events chan<- Event
	// Attach, when set, is given the session's Controller once the control
	// socket serves, before the stack has started.
	Attach func(Controller)
}

// UpOptions are the choices made on the `up` command line.
type UpOptions struct {
	Args, External []string
	KeepGoing      bool
	StopGrace      time.Duration // default 10s
	// KeepAlive keeps Up running when every service has exited, until ctx is
	// cancelled, so services can be started again.
	KeepAlive bool
	// ForceSetup runs the setup steps of the services startup brings up even
	// when their fingerprints are unchanged.
	ForceSetup bool
}

// Up runs the stack until ctx is cancelled, which is a clean stop, or until
// every started host service has exited. Whatever happens once the run lock
// is held, everything started is torn down before Up returns; a cancelled run
// returns nil unless the teardown itself failed.
func Up(ctx context.Context, stackFile string, o UpOptions, d Deps) error {
	if o.StopGrace <= 0 {
		o.StopGrace = defaultStopGrace
	}
	out := &syncWriter{w: d.Out}
	if d.Out == nil {
		out.w = io.Discard
	}

	s, err := stack.Load(stackFile)
	if err != nil {
		return err
	}
	p, err := plan.Select(s, o.Args, o.External)
	if err != nil {
		return err
	}
	for _, w := range p.Warnings {
		fmt.Fprintf(out, "! %s\n", w)
	}

	dir := state.For(s)
	release, err := lock(dir, s.Name)
	if err != nil {
		return err
	}
	return newSession(p, dir, o, d, out, release).run(ctx)
}

// run is Up's sequence once the lock is held. The control socket serves from
// right after resolving, so `status` works while starting; startup is the
// worker's first op, so changes requested meanwhile wait for it. Once the
// run is over (startup failed, every service exited or ctx was cancelled)
// the session ends, so no queued op runs, and the worker is stopped, which
// cancels the op in flight, before teardown.
func (s *session) run(ctx context.Context) (err error) {
	opsCtx, stopOps := context.WithCancel(ctx)
	go s.work(opsCtx)
	defer func() {
		s.end()
		if ctx.Err() != nil {
			s.stopping()
			err = nil
		}
		stopOps()
		<-s.workerDone
		err = errors.Join(err, s.teardown())
	}()

	rec, stale := staleRecord(s.dir)
	if stale {
		if err := reclaim(ctx, s.dir, s.cur.plan.Stack.ComposeProject(), rec, false, s.opts.StopGrace, s.deps); err != nil {
			fmt.Fprintf(s.out, "! could not stop the previous run's containers: %v\n", err)
		} else {
			fmt.Fprintln(s.out, "cleaned up a previous run that did not exit cleanly")
		}
	}
	if err := s.writeRunning(); err != nil {
		return err
	}
	if err := s.resolve(ctx); err != nil {
		return err
	}
	startup, err := s.enqueue(ctx, func(ctx context.Context) error {
		err := s.startup(ctx)
		if err != nil {
			s.end()
		}
		return err
	})
	if err != nil {
		return err
	}
	if err := s.serve(ctx); err != nil {
		return err
	}
	if s.deps.Attach != nil {
		s.deps.Attach(s)
	}

	err = s.await(ctx, startup)
	if err == nil {
		err = s.supervise(ctx)
	}
	stopOps()
	return err
}

// lock takes the run lock, naming the holder when another `up` has it.
func lock(dir state.Dir, name string) (func(), error) {
	release, err := dir.Lock()
	if errors.Is(err, state.ErrLocked) {
		holder := ""
		if rec, ok, rerr := dir.ReadRunning(); rerr == nil && ok {
			holder = fmt.Sprintf(" (pid %d)", rec.PID)
		}
		return nil, fmt.Errorf("stack %q is already up%s; use 'proteus status' or 'proteus down'", name, holder)
	}
	return release, err
}

// resolve moves secrets an older proteus generated into .proteus.env, loads
// the plan's secrets and renders every template of the plan.
func (s *session) resolve(ctx context.Context) error {
	st := s.cur.plan.Stack
	conflicts, err := secrets.MigrateLegacy(s.dir.LegacySecretsFile(), secrets.ForStack(st, s.deps.Environ).File)
	if err != nil {
		return err
	}
	for _, name := range conflicts {
		fmt.Fprintf(s.out, "! %s already has %s; ignored the value in .proteus/%s/secrets.json\n", secrets.FileName, name, st.Name)
	}
	s.inputs = plan.Inputs{Secrets: map[string]string{}, Environ: envMap(s.deps.Environ)}
	if err := s.refreshSecrets(ctx, s.cur.plan); err != nil {
		return err
	}
	if secrets.Unignored(secrets.ForStack(st, s.deps.Environ).File) {
		fmt.Fprintf(s.out, "! %s %s\n", secrets.FileName, secrets.UnignoredWarning)
	}
	return s.replacePlan(s.cur.plan)
}

// refreshSecrets reads the secrets p references again, fetching any that
// are missing, so an edit to .proteus.env reaches the next service started.
// It replaces s.inputs rather than changing it; only the worker, or resolve
// before it starts, calls it.
func (s *session) refreshSecrets(ctx context.Context, p plan.Plan) error {
	res, err := secrets.ForStack(p.Stack, s.deps.Environ).Resolve(ctx, p.Stack.Secrets, plan.SecretRefs(p))
	if err != nil {
		return err
	}
	if err := res.Err(); err != nil {
		return err
	}
	values := maps.Clone(s.inputs.Secrets)
	maps.Copy(values, res.Values)
	s.inputs = plan.Inputs{Secrets: values, Environ: s.inputs.Environ}
	return nil
}

// startup checks the plan's ports, then brings up its containers and its
// services.
func (s *session) startup(ctx context.Context) error {
	if err := portConflicts(s.cur.plan); err != nil {
		return err
	}
	if err := s.startDocker(ctx); err != nil {
		return err
	}
	return s.startServices(ctx)
}

// portConflicts checks the host ports of everything Up will start: Selected
// services, needed infra and the Proteus engine. External services are the
// user's to start, so their ports are expected to be taken.
func portConflicts(p plan.Plan) error {
	ports := map[string]int{}
	for _, name := range p.Order {
		if port := p.Stack.Services[name].Port; p.States[name] == plan.Selected && port > 0 {
			ports[name] = port
		}
	}
	for _, name := range p.Infra {
		if port := p.Stack.Infra[name].Port; port > 0 {
			ports[name] = port
		}
	}
	if p.NeedsProteus() {
		ports[proteusComponent] = p.Stack.Proteus.Port
	}
	var errs []error
	for _, b := range runner.CheckPorts(ports) {
		errs = append(errs, errors.New(portInUse(b)))
	}
	return errors.Join(errs...)
}

// startDocker brings up the compose project and follows each container's
// logs into the mux. A stack without infra or mocks never touches Docker.
// When compose fails, the components whose containers did not come up are
// blamed and their last lines printed before teardown removes them; with
// KeepGoing only the containers that came up are followed.
func (s *session) startDocker(ctx context.Context) error {
	p := s.cur.plan
	if !p.NeedsDocker() {
		return nil
	}
	dk, err := s.compose(ctx)
	if err != nil {
		return err
	}
	components := composeComponents(p)
	fmt.Fprintf(s.out, "starting infra: %s\n", strings.Join(components, ", "))
	failed, up, err := s.composeUp(ctx, dk, components, false)
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		for _, name := range failed {
			s.printTail(name, s.containerTail(ctx, dk, name))
		}
		if err := s.startFailed(failed, err); err != nil {
			return err
		}
	}
	return s.follow(dk, up)
}

// composeComponents lists the plan's compose services: its infra, then the
// Proteus engine when it has mocks.
func composeComponents(p plan.Plan) []string {
	components := slices.Clone(p.Infra)
	if p.NeedsProteus() {
		components = append(components, proteusComponent)
	}
	return components
}

// compose returns the session's compose project, first checking Docker is
// available and writing the generated files. Teardown downs the project once
// it is set.
func (s *session) compose(ctx context.Context) (Docker, error) {
	if s.docker != nil {
		return s.docker, s.writeGenerated()
	}
	p := s.cur.plan
	dk := s.deps.Docker(p.Stack.ComposeProject(), s.dir.ComposeFile())
	if err := dk.Available(ctx); err != nil {
		return nil, err
	}
	if err := s.writeGenerated(); err != nil {
		return nil, err
	}
	s.docker = dk
	return dk, nil
}

// composeUp brings up compose components, force-recreating them when
// recreate is set, recording each one's state. When
// compose fails, it lists the components whose containers did not come up,
// which are recorded as failed, with the error; the others are up. A
// component that comes up is no longer failed. The Proteus engine coming up
// records the mocks it now serves.
func (s *session) composeUp(ctx context.Context, dk Docker, components []string, recreate bool) (failed, up []string, err error) {
	s.mu.Lock()
	s.setContainersLocked(components, stateStarting)
	s.mu.Unlock()
	up = components
	if err = dk.Up(ctx, components, composeWait, recreate); err != nil {
		if ctx.Err() != nil {
			return nil, nil, err
		}
		containers, psErr := dk.PS(ctx)
		failed, up = composeFailures(components, containers, psErr)
	}
	if slices.Contains(up, proteusComponent) {
		s.engineMocks = slices.Clone(s.cur.plan.Mocks)
	}
	s.markFailed(failed)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setContainersLocked(up, stateHealthy)
	s.failed = slices.DeleteFunc(s.failed, func(name string) bool { return slices.Contains(up, name) })
	return failed, up, err
}

// markFailed records compose components as failed, in their state and in
// the failed list the control socket reports.
func (s *session) markFailed(components []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setContainersLocked(components, stateFailed)
	for _, name := range components {
		if !slices.Contains(s.failed, name) {
			s.failed = append(s.failed, name)
		}
	}
}

// follow streams the logs of each component not followed yet into the mux.
func (s *session) follow(dk Docker, components []string) error {
	for _, name := range components {
		if _, ok := s.followers[name]; ok {
			continue
		}
		proc, err := runner.Start(runner.Spec{
			Name: name, Dir: s.cur.plan.Stack.Dir, Command: dk.LogsCommand(name), Env: s.deps.Environ,
		}, s.mux)
		if err != nil {
			return err
		}
		s.followers[name] = proc
	}
	return nil
}

func (s *session) writeGenerated() error {
	compose, err := gen.Compose(s.cur.plan, s.cur.res, s.dir.ProteusConfig())
	if err != nil {
		return err
	}
	if err := writeFile(s.dir.ComposeFile(), compose); err != nil {
		return err
	}
	if !s.cur.plan.NeedsProteus() {
		return nil
	}
	config, err := gen.ProteusConfig(s.cur.plan)
	if err != nil {
		return err
	}
	return writeFile(s.dir.ProteusConfig(), config)
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// composeFailures splits the components of a failed compose Up into those
// whose containers did not come up and those running, and healthy when they
// have a healthcheck. When the containers cannot be listed, all are blamed.
func composeFailures(components []string, containers []docker.Container, psErr error) (failed, up []string) {
	if psErr != nil {
		return components, nil
	}
	for _, name := range components {
		i := slices.IndexFunc(containers, func(c docker.Container) bool { return c.Service == name })
		if i >= 0 && containers[i].State == "running" && (containers[i].Health == "" || containers[i].Health == "healthy") {
			up = append(up, name)
		} else {
			failed = append(failed, name)
		}
	}
	return failed, up
}

// containerTail reads a component's last lines from its containers, which
// teardown is about to remove.
func (s *session) containerTail(ctx context.Context, dk Docker, name string) []string {
	logs, err := dk.Logs(ctx, name, tailLines)
	if err != nil {
		fmt.Fprintf(s.out, "! could not read the logs of %s: %v\n", name, err)
		return nil
	}
	logs = strings.TrimRight(logs, "\n")
	if logs == "" {
		return nil
	}
	return strings.Split(logs, "\n")
}

// startFailed handles components that did not come up, whose last lines have
// been printed. Without KeepGoing it returns the error that ends Up; with it,
// each component is reported along with the services that need it, whose
// environment still points at it, and Up carries on, nil being returned.
func (s *session) startFailed(components []string, cause error) error {
	if !s.opts.KeepGoing {
		return fmt.Errorf("%s failed to start: %w", strings.Join(components, ", "), cause)
	}
	for _, name := range components {
		fmt.Fprintf(s.out, "! %s failed to start; continuing (--keep-going)\n", name)
		for _, w := range dependantWarnings(s.cur.plan, name) {
			fmt.Fprintf(s.out, "! %s\n", w)
		}
	}
	return nil
}

// dependantWarnings names each Selected or External service of the plan that
// needs the failed component; a failed Proteus engine fails every mock.
func dependantWarnings(p plan.Plan, failed string) []string {
	var out []string
	for _, name := range p.Order {
		for _, need := range p.Stack.Services[name].Needs {
			_, mock := p.Stack.Mocks[need]
			if need == failed || (failed == proteusComponent && mock) {
				out = append(out, fmt.Sprintf("%s needs %s, which failed to start", name, need))
			}
		}
	}
	return out
}

func (s *session) printTail(component string, lines []string) {
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(s.out, "last lines of %s:\n%s", component, indent(lines))
}

// stopping announces teardown: a notice, or in plain mode today's bare line.
func (s *session) stopping() {
	const msg = "stopping…"
	if s.deps.Events != nil {
		s.notify("", msg)
		return
	}
	s.line(msg)
}

// line writes one line without letting a stuck terminal hold the caller up
// for longer than noticeWait.
func (s *session) line(msg string) {
	done := make(chan struct{})
	go func() {
		fmt.Fprintln(s.out, msg)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(noticeWait):
	}
}

func indent(lines []string) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("  " + l + "\n")
	}
	return b.String()
}

// envMap turns KEY=VALUE pairs into a map; later pairs win.
func envMap(environ []string) map[string]string {
	m := make(map[string]string, len(environ))
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

// environ overlays env on base, env winning, as KEY=VALUE pairs.
func environ(base []string, env map[string]string) []string {
	merged := envMap(base)
	for k, v := range env {
		merged[k] = v
	}
	out := make([]string, 0, len(merged))
	for k, v := range merged {
		out = append(out, k+"="+v)
	}
	return out
}

// syncWriter serialises writes so the session's own messages and the mux's
// lines never interleave mid-line.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}
