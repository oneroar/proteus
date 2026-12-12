//go:build unix

package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/stack"
	"github.com/oneroar/proteus/internal/state"
)

// startAttached runs Up with d and returns the Controller it attaches once
// the control socket serves.
func startAttached(t *testing.T, f fixture, o UpOptions, d Deps) (*upRun, Controller) {
	t.Helper()
	attached := make(chan Controller, 1)
	d.Attach = func(c Controller) { attached <- c }
	r := startUpWith(t, f, o, d)
	select {
	case c := <-attached:
		return r, c
	case <-r.done:
		t.Fatalf("Up returned (%v) before attaching; output:\n%s", r.err, r.out)
	case <-time.After(waitTimeout):
		t.Fatalf("Up did not attach; output:\n%s", r.out)
	}
	return nil, nil
}

func component(snap Snapshot, name string) Component {
	for _, c := range snap.Components {
		if c.Name == name {
			return c
		}
	}
	return Component{}
}

// untilEvent reads events until one matches want.
func untilEvent(t *testing.T, events <-chan Event, want Event) {
	t.Helper()
	deadline := time.After(waitTimeout)
	for {
		select {
		case e := <-events:
			if e == want {
				return
			}
		case <-deadline:
			t.Fatalf("no event %+v", want)
		}
	}
}

// apiStack has backend, in profile api, needing infra db and mock greeter,
// and web, needing backend and given its url as UPSTREAM.
func apiStack(t *testing.T) (f fixture, backendPort, webPort, dbPort, proteusPort int) {
	backendPort, webPort, dbPort, proteusPort = freePort(t), freePort(t), freePort(t), freePort(t)
	f = writeStack(t, "[profiles]\napi = [\"backend\"]\n\n"+infra("db", dbPort)+
		fmt.Sprintf("[proteus]\nimage = \"proteus-engine:local\"\nport = %d\n\n[mocks.greeter]\nspec = \"greeter.yaml\"\n\n", proteusPort)+
		service("backend", backendPort, listening(), `needs = ["db", "greeter"]`)+
		service("web", webPort, listening(), `needs = ["backend"]`, `env.UPSTREAM = "{{backend.url}}"`))
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "greeter.yaml"), []byte("openapi: 3.0.0\n"), 0o644))
	return f, backendPort, webPort, dbPort, proteusPort
}

func TestStatusSnapshot(t *testing.T) {
	f, backendPort, webPort, dbPort, proteusPort := apiStack(t)
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"api"}}, Deps{Docker: (&fakeDocker{}).factory})
	r.untilStatus(t, map[string]string{"backend": "ready"})

	pid := running(t, f).Procs["backend"].PID
	assert.Equal(t, Snapshot{
		Stack:   stackName,
		Profile: "api",
		Components: []Component{
			{Name: "backend", Kind: "service", State: "ready", Port: backendPort, PID: pid},
			{Name: "web", Kind: "service", State: "absent", Port: webPort},
			{Name: "db", Kind: "infra", State: "healthy", Port: dbPort},
			{Name: "proteus", Kind: "mock", State: "healthy", Port: proteusPort},
		},
	}, ctl.Status())
	require.NoError(t, r.stop(t))
}

func TestStopThenStatus(t *testing.T) {
	backendPort := freePort(t)
	f := writeStack(t, service("backend", backendPort, listening())+service("idle", 0, "sleep 30"))
	events := make(chan Event, 256)
	r, ctl := startAttached(t, f, UpOptions{}, Deps{Docker: noDocker(t), Events: events})
	r.untilStatus(t, map[string]string{"backend": "ready", "idle": "ready"})
	pid := running(t, f).Procs["backend"].PID

	require.NoError(t, ctl.Stop(context.Background(), "backend"))
	assert.False(t, state.Alive(pid), "stopped backend still alive")
	assert.Equal(t, Component{Name: "backend", Kind: "service", State: "stopped", Port: backendPort}, component(ctl.Status(), "backend"))
	assert.Equal(t, "stopped", r.status()["backend"])
	assert.NotContains(t, running(t, f).Procs, "backend")
	assert.Contains(t, running(t, f).Procs, "idle")
	untilEvent(t, events, Event{Kind: StateChanged, Component: "backend", State: "stopped"})
	untilEvent(t, events, Event{Kind: Notice, Component: "backend", Message: "backend stopped"})
	require.NoError(t, r.stop(t))
}

func TestStopNotRunning(t *testing.T) {
	f := writeStack(t, service("backend", freePort(t), listening())+service("web", freePort(t), listening()))
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend"}}, Deps{Docker: noDocker(t)})
	r.untilStatus(t, map[string]string{"backend": "ready"})
	require.EqualError(t, ctl.Stop(context.Background(), "web"), "web is not running")
	require.NoError(t, r.stop(t))
}

func TestRestartReResolvesAgainstCurrentPlan(t *testing.T) {
	webPort := freePort(t)
	f := writeStack(t, service("backend", freePort(t), fmt.Sprintf(`'%s' -listen :{{port}} -print "upstream=$UPSTREAM"`, fakesvc),
		`env.UPSTREAM = "{{web.url}}"`)+service("web", webPort, listening()))
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend"}}, Deps{Docker: noDocker(t)})
	r.untilOutput(t, `backend\s+\| upstream=\n`)
	r.untilStatus(t, map[string]string{"backend": "ready"})

	st, err := stack.Load(f.file)
	require.NoError(t, err)
	grown, err := plan.Select(st, []string{"backend", "web"}, nil)
	require.NoError(t, err)
	s := ctl.(*session)
	require.NoError(t, s.submit(context.Background(), func(context.Context) error { return s.replacePlan(grown) }))

	require.NoError(t, ctl.Restart(context.Background(), "backend", false))
	r.untilOutput(t, fmt.Sprintf(`backend\s+\| upstream=http://127\.0\.0\.1:%d\n`, webPort))
	require.NoError(t, r.stop(t))
}

func TestStartQueuesBehindStartup(t *testing.T) {
	f := writeStack(t, service("slow", freePort(t), fmt.Sprintf(`'%s' -listen :{{port}} -ready-after 1s`, fakesvc)))
	r, ctl := startAttached(t, f, UpOptions{}, Deps{Docker: noDocker(t)})
	r.untilStatus(t, map[string]string{"slow": "starting"})

	type outcome struct {
		results []StartResult
		err     error
		state   string
	}
	done := make(chan outcome, 1)
	go func() {
		results, err := ctl.Start(context.Background(), []string{"slow"}, false)
		done <- outcome{results, err, component(ctl.Status(), "slow").State}
	}()
	select {
	case got := <-done:
		require.NoError(t, got.err, "a start during startup is queued, never refused")
		assert.Equal(t, []StartResult{{"slow", "already running"}}, got.results)
		assert.Equal(t, "ready", got.state, "Start returned before startup finished")
	case <-time.After(waitTimeout):
		t.Fatal("Start did not return")
	}
	require.NoError(t, r.stop(t))
}

func TestUserStopsDontCountAsExits(t *testing.T) {
	f := writeStack(t, service("backend", freePort(t), listening()))
	r, ctl := startAttached(t, f, UpOptions{}, Deps{Docker: noDocker(t)})
	r.untilStatus(t, map[string]string{"backend": "ready"})

	require.NoError(t, ctl.Stop(context.Background(), "backend"))
	select {
	case <-r.done:
		t.Fatalf("Up returned (%v) after a user stop; output:\n%s", r.err, r.out)
	case <-time.After(500 * time.Millisecond):
	}
	assert.Contains(t, r.out.String(), "! backend stopped\n")
	require.NoError(t, r.stop(t))
	assertTornDown(t, f)
}

func TestKeepAliveDoesNotTearDown(t *testing.T) {
	f := writeStack(t, service("flaky", 0, "sleep 0.3; exit 3"))
	r := startUp(t, f, UpOptions{KeepAlive: true}, noDocker(t))
	r.untilStatus(t, map[string]string{"flaky": "exited (code 3)"})
	select {
	case <-r.done:
		t.Fatalf("Up returned (%v) with KeepAlive; output:\n%s", r.err, r.out)
	case <-time.After(500 * time.Millisecond):
	}
	require.NoError(t, r.stop(t))
	assertTornDown(t, f)
}

// assertUpReturns runs Up on ctx and checks it returns promptly and frees the
// lock.
func assertUpReturns(t *testing.T, ctx context.Context, f fixture, d Deps, while func()) {
	t.Helper()
	done := make(chan error, 1)
	d.Out, d.Environ = &syncBuffer{}, os.Environ()
	go func() { done <- Up(ctx, f.file, UpOptions{}, d) }()
	if while != nil {
		while()
	}
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(waitTimeout):
		t.Fatal("Up did not return after cancel")
	}
	release, err := f.state().Lock()
	require.NoError(t, err, "lock still held")
	release()
}

func TestUpWithCancelledContextReturns(t *testing.T) {
	f := writeStack(t, service("backend", freePort(t), listening()))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 20 {
		assertUpReturns(t, ctx, f, Deps{Docker: noDocker(t)}, nil)
		assertTornDown(t, f)
	}
}

func TestUpCancelledDuringReclaimReturns(t *testing.T) {
	f := writeStack(t, service("backend", freePort(t), listening()))
	dead := exec.Command("true")
	require.NoError(t, dead.Run())
	for range 20 {
		require.NoError(t, f.state().WriteRunning(state.Running{PID: dead.Process.Pid}))
		require.NoError(t, os.WriteFile(f.state().ComposeFile(), []byte("services: {}\n"), 0o644))
		dk := &fakeDocker{blockDown: true}
		ctx, cancel := context.WithCancel(context.Background())
		assertUpReturns(t, ctx, f, Deps{Docker: dk.factory}, func() {
			require.Eventually(t, func() bool { return slices.Contains(dk.Calls(), "Down false") }, waitTimeout, time.Millisecond)
			cancel()
		})
		cancel()
	}
}

// starts counts the lines a service appended to its starts file, one per
// start.
func starts(t *testing.T, f fixture) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, "starts"))
	require.NoError(t, err)
	return strings.Count(string(data), "\n")
}

func TestOpQueuedBehindFailedStartupShutsDown(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), "echo x >> starts; sleep 30", `ready_timeout = "1s"`))
	r, ctl := startAttached(t, f, UpOptions{}, Deps{Docker: noDocker(t)})
	r.until(t, "api starting", func() bool { return f.exists("starts") })

	restarted := make(chan error, 1)
	go func() { restarted <- ctl.Restart(context.Background(), "api", false) }()
	require.ErrorContains(t, r.wait(t), "api failed to start")
	select {
	case err := <-restarted:
		require.ErrorIs(t, err, errShuttingDown)
	case <-time.After(waitTimeout):
		t.Fatal("Restart did not return")
	}
	assert.Equal(t, 1, starts(t, f), "a queued op ran after startup failed")
	assertTornDown(t, f)
}

func TestOpDuringTeardownShutsDown(t *testing.T) {
	f := writeStack(t, service("backend", freePort(t), fmt.Sprintf(`echo x >> starts; exec '%s' -listen :{{port}} -term-delay 1s`, fakesvc)))
	events := make(chan Event, 1024)
	r, ctl := startAttached(t, f, UpOptions{}, Deps{Docker: noDocker(t), Events: events})
	r.untilStatus(t, map[string]string{"backend": "ready"})

	r.cancel()
	untilEvent(t, events, Event{Kind: StateChanged, Component: "backend", State: "stopping"})
	require.ErrorIs(t, ctl.Restart(context.Background(), "backend", false), errShuttingDown)
	require.NoError(t, r.wait(t))
	require.ErrorIs(t, ctl.Restart(context.Background(), "backend", false), errShuttingDown)
	assert.Equal(t, 1, starts(t, f), "an op ran during teardown")
	assertTornDown(t, f)
}

func TestTeardownEvents(t *testing.T) {
	f, _, _, _, _ := apiStack(t)
	require.NoError(t, os.WriteFile(f.file, append(must(os.ReadFile(f.file)), service("flaky", 0, "sleep 0.3; exit 3")...), 0o644))
	events := make(chan Event, 1024)
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend", "flaky"}}, Deps{Docker: (&fakeDocker{}).factory, Events: events})
	r.untilStatus(t, map[string]string{"backend": "ready", "flaky": "exited (code 3)"})
	require.NoError(t, r.stop(t))

	got := map[string][]string{}
	tearing := false
	for len(events) > 0 {
		e := <-events
		if e == (Event{Kind: Notice, Message: "stopping…"}) {
			tearing = true
		}
		if tearing && e.Kind == StateChanged {
			got[e.Component] = append(got[e.Component], e.State)
		}
	}
	assert.Equal(t, map[string][]string{
		"backend": {"stopping", "stopped"},
		"db":      {"stopping", "down"},
		"proteus": {"stopping", "down"},
	}, got)
	assert.Equal(t, "exited (code 3)", component(ctl.Status(), "flaky").State)
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// start calls ctl.Start and fails the test on an error.
func start(t *testing.T, ctl Controller, names ...string) []StartResult {
	t.Helper()
	results, err := ctl.Start(context.Background(), names, false)
	require.NoError(t, err)
	return results
}

// assertStillUp checks Up has not returned.
func (r *upRun) assertStillUp(t *testing.T) {
	t.Helper()
	select {
	case <-r.done:
		t.Fatalf("Up returned (%v); output:\n%s", r.err, r.out)
	default:
	}
}

// notices drains events and returns the messages of its notices.
func notices(events <-chan Event) []string {
	var out []string
	for len(events) > 0 {
		if e := <-events; e.Kind == Notice {
			out = append(out, e.Message)
		}
	}
	return out
}

func TestStartAbsentServiceWithNeeds(t *testing.T) {
	f, backendPort, _, _, _ := apiStack(t)
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"api"}}, Deps{Docker: (&fakeDocker{}).factory})
	r.untilStatus(t, map[string]string{"backend": "ready"})

	assert.Equal(t, []StartResult{{"web", "started"}}, start(t, ctl, "web"))
	r.untilOutput(t, fmt.Sprintf(`web\s+\| http://127\.0\.0\.1:%d\n`, backendPort))
	assert.Equal(t, "ready", component(ctl.Status(), "web").State)
	assert.Equal(t, "ready", r.status()["web"])
	rec := running(t, f)
	assert.Equal(t, []string{"backend", "web"}, rec.Args, "the run record keeps the grown selection")
	assert.Contains(t, rec.Procs, "web")
	r.assertStillUp(t)
	require.NoError(t, r.stop(t))
	assertTornDown(t, f, rec.Procs["backend"].PID, rec.Procs["web"].PID)
}

func TestStartBringsUpStoppedNeed(t *testing.T) {
	f, _, _, _, _ := apiStack(t)
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"api"}}, Deps{Docker: (&fakeDocker{}).factory})
	r.untilStatus(t, map[string]string{"backend": "ready"})
	require.NoError(t, ctl.Stop(context.Background(), "backend"))

	assert.Equal(t, []StartResult{
		{"backend", "started as a dependency of web"},
		{"web", "started"},
	}, start(t, ctl, "web"))
	assert.Equal(t, "ready", component(ctl.Status(), "backend").State)
	assert.Equal(t, "ready", component(ctl.Status(), "web").State)
	require.NoError(t, r.stop(t))
}

// growingStack has backend, needing nothing, and web, needing extra and
// listening on webPort.
func growingStack(t *testing.T, extra string, webPort int, blocks string, webRun string) fixture {
	return writeStack(t, blocks+
		service("backend", freePort(t), listening())+
		service("web", webPort, webRun, fmt.Sprintf(`needs = ["backend", %q]`, extra)))
}

func TestStartNewInfra(t *testing.T) {
	f := growingStack(t, "redis", freePort(t), infra("redis", freePort(t)), listening())
	dk := &fakeDocker{}
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend"}}, Deps{Docker: dk.factory})
	r.untilStatus(t, map[string]string{"backend": "ready"})

	assert.Equal(t, []StartResult{{"web", "started"}}, start(t, ctl, "web"))
	assert.Equal(t, []string{"Available", "Up redis"}, dk.Calls())
	assert.Equal(t, []string{"redis"}, dk.Followed())
	compose, err := os.ReadFile(f.state().ComposeFile())
	require.NoError(t, err)
	assert.Contains(t, string(compose), "redis:")
	assert.Equal(t, Component{Name: "redis", Kind: "infra", State: "healthy", Port: f.port(t, "redis")}, component(ctl.Status(), "redis"))
	require.NoError(t, r.stop(t))
	assert.Equal(t, []string{"Available", "Up redis", "Down false"}, dk.Calls())
}

// port reads an infra entry's port back from the stack file.
func (f fixture) port(t *testing.T, infra string) int {
	t.Helper()
	st, err := stack.Load(f.file)
	require.NoError(t, err)
	return st.Infra[infra].Port
}

func TestStartNewMockRecreatesProteus(t *testing.T) {
	proteusPort := freePort(t)
	mocks := fmt.Sprintf("[proteus]\nimage = \"proteus-engine:local\"\nport = %d\n\n[mocks.greeter]\nspec = \"greeter.yaml\"\n\n[mocks.weather]\nspec = \"weather.yaml\"\n\n", proteusPort)
	f := writeStack(t, mocks+
		service("backend", freePort(t), listening(), `needs = ["greeter"]`)+
		service("web", freePort(t), listening(), `needs = ["weather"]`))
	for _, name := range []string{"greeter.yaml", "weather.yaml"} {
		require.NoError(t, os.WriteFile(filepath.Join(f.dir, name), []byte("openapi: 3.0.0\n"), 0o644))
	}
	marker := fmt.Sprintf("proteus-logs-%d", time.Now().UnixNano())
	dk := &fakeDocker{logsCmd: "sleep 3600; echo " + marker}
	events := make(chan Event, 1024)
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend"}}, Deps{Docker: dk.factory, Events: events})
	r.untilStatus(t, map[string]string{"backend": "ready"})

	assert.Equal(t, []StartResult{{"web", "started"}}, start(t, ctl, "web"))
	assert.Equal(t, []string{"Available", "Up proteus", "Up --force-recreate proteus"}, dk.Calls())
	assert.Equal(t, []string{"proteus", "proteus"}, dk.Followed(), "the recreated engine is followed afresh")
	assert.Equal(t, 1, processes(t, marker), "the old engine's follower is still running")
	config, err := os.ReadFile(f.state().ProteusConfig())
	require.NoError(t, err)
	assert.Contains(t, string(config), "weather")
	assert.Contains(t, notices(events), "proteus restarted to add mock weather; mock state was reset")
	assert.Equal(t, Component{Name: "proteus", Kind: "mock", State: "healthy", Port: proteusPort}, component(ctl.Status(), "proteus"))
	require.NoError(t, r.stop(t))
}

func TestStartAlreadyRunning(t *testing.T) {
	f, _, _, _, _ := apiStack(t)
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"api"}}, Deps{Docker: (&fakeDocker{}).factory})
	r.untilStatus(t, map[string]string{"backend": "ready"})
	pid := running(t, f).Procs["backend"].PID

	assert.Equal(t, []StartResult{{"backend", "already running"}}, start(t, ctl, "backend"))
	assert.Equal(t, pid, running(t, f).Procs["backend"].PID, "a running service was restarted")
	require.NoError(t, r.stop(t))
}

func TestStartUnknownAndExternal(t *testing.T) {
	extPort := freePort(t)
	listen(t, extPort)
	f := writeStack(t, service("backend", freePort(t), listening())+service("ext", extPort, "false"))
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend"}, External: []string{"ext"}}, Deps{Docker: noDocker(t)})
	r.untilStatus(t, map[string]string{"backend": "ready", "ext": "external"})

	assert.Equal(t, []StartResult{
		{"nope", `failed: unknown service "nope"`},
		{"ext", "failed: ext is external"},
	}, start(t, ctl, "nope", "ext"))
	require.NoError(t, r.stop(t))
}

func TestStartFailureKeepsStackRunning(t *testing.T) {
	f := writeStack(t, service("backend", freePort(t), listening())+
		service("web", freePort(t), "sleep 30", `needs = ["backend"]`, `ready_timeout = "1s"`))
	events := make(chan Event, 1024)
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend"}}, Deps{Docker: noDocker(t), Events: events})
	r.untilStatus(t, map[string]string{"backend": "ready"})

	results := start(t, ctl, "web")
	require.Len(t, results, 1)
	assert.Equal(t, "web", results[0].Service)
	assert.True(t, strings.HasPrefix(results[0].Outcome, "failed: "), results[0].Outcome)
	assert.Equal(t, "ready", component(ctl.Status(), "backend").State)
	assert.Equal(t, "absent", component(ctl.Status(), "web").State)
	assert.NotContains(t, running(t, f).Procs, "web")
	assert.Contains(t, notices(events), "web failed to start: "+strings.TrimPrefix(results[0].Outcome, "failed: "))
	r.assertStillUp(t)
	require.NoError(t, r.stop(t))
}

func TestStartPortConflict(t *testing.T) {
	webPort := freePort(t)
	f := writeStack(t, service("backend", freePort(t), listening())+service("web", webPort, "touch web-started; "+listening()))
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend"}}, Deps{Docker: noDocker(t)})
	r.untilStatus(t, map[string]string{"backend": "ready"})
	listen(t, webPort)

	results := start(t, ctl, "web")
	require.Len(t, results, 1)
	assert.True(t, strings.HasPrefix(results[0].Outcome, fmt.Sprintf("failed: port %d for web is in use", webPort)), results[0].Outcome)
	assert.False(t, f.exists("web-started"), "web was started on a taken port")
	r.assertStillUp(t)
	require.NoError(t, r.stop(t))
}

func TestStartComposeFailure(t *testing.T) {
	f := growingStack(t, "redis", freePort(t), infra("redis", freePort(t)), "touch web-started; "+listening())
	dk := &fakeDocker{upErr: errors.New("redis exited (1)"), logs: map[string]string{"redis": "bad config\n"}}
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend"}}, Deps{Docker: dk.factory})
	r.untilStatus(t, map[string]string{"backend": "ready"})

	assert.Equal(t, []StartResult{{"web", "failed: redis failed to start: redis exited (1)"}}, start(t, ctl, "web"))
	assert.False(t, f.exists("web-started"), "web was started without redis")
	assert.Equal(t, "failed", component(ctl.Status(), "redis").State)
	assert.Equal(t, "ready", component(ctl.Status(), "backend").State)
	r.untilOutput(t, `redis\s+\| bad config\n`)
	reply, err := Call(f.state().Socket(), Request{Cmd: "status"})
	require.NoError(t, err)
	assert.Equal(t, []string{"redis"}, reply.Failed)
	assert.Empty(t, dk.Followed())
	r.assertStillUp(t)
	require.NoError(t, r.stop(t))
}

func TestStartInfraPortTaken(t *testing.T) {
	redisPort := freePort(t)
	f := growingStack(t, "redis", freePort(t), infra("redis", redisPort), "touch web-started; "+listening())
	dk := &fakeDocker{}
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend"}}, Deps{Docker: dk.factory})
	r.untilStatus(t, map[string]string{"backend": "ready"})
	listen(t, redisPort)

	results := start(t, ctl, "web")
	require.Len(t, results, 1)
	assert.True(t, strings.HasPrefix(results[0].Outcome, fmt.Sprintf("failed: port %d for redis is in use", redisPort)), results[0].Outcome)
	assert.False(t, f.exists("web-started"))
	assert.Equal(t, "failed", component(ctl.Status(), "redis").State)
	reply, err := Call(f.state().Socket(), Request{Cmd: "status"})
	require.NoError(t, err)
	assert.Equal(t, []string{"redis"}, reply.Failed)
	assert.NotContains(t, dk.Calls(), "Up redis")
	r.assertStillUp(t)
	require.NoError(t, r.stop(t))
}

func TestStartInfraDockerUnavailable(t *testing.T) {
	f := growingStack(t, "redis", freePort(t), infra("redis", freePort(t)), "touch web-started; "+listening())
	dk := &fakeDocker{availableErr: errors.New("docker is not running")}
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend"}}, Deps{Docker: dk.factory})
	r.untilStatus(t, map[string]string{"backend": "ready"})

	assert.Equal(t, []StartResult{{"web", "failed: docker is not running"}}, start(t, ctl, "web"))
	assert.Equal(t, "failed", component(ctl.Status(), "redis").State)
	reply, err := Call(f.state().Socket(), Request{Cmd: "status"})
	require.NoError(t, err)
	assert.Equal(t, []string{"redis"}, reply.Failed)
	r.assertStillUp(t)
	require.NoError(t, r.stop(t))
}

func TestStartBringsUpExitedNeed(t *testing.T) {
	f := writeStack(t, service("backend", 0, "echo x >> starts; sleep 0.3; exit 3")+
		service("web", freePort(t), listening(), `needs = ["backend"]`))
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend"}, KeepAlive: true}, Deps{Docker: noDocker(t)})
	r.untilStatus(t, map[string]string{"backend": "exited (code 3)"})

	assert.Equal(t, []StartResult{
		{"backend", "started as a dependency of web"},
		{"web", "started"},
	}, start(t, ctl, "web"))
	assert.Equal(t, 2, starts(t, f))
	require.NoError(t, r.stop(t))
}

func TestStaleReferenceNotice(t *testing.T) {
	f := writeStack(t, service("backend", freePort(t), listening(), `env.UPSTREAM = "{{web.url}}"`)+
		service("other", freePort(t), listening())+
		service("web", freePort(t), listening()))
	events := make(chan Event, 1024)
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend", "other"}}, Deps{Docker: noDocker(t), Events: events})
	r.untilStatus(t, map[string]string{"backend": "ready", "other": "ready"})

	assert.Equal(t, []StartResult{{"web", "started"}}, start(t, ctl, "web"))
	assert.Equal(t, []string{"backend references web; restart it to pick up web's URL"}, staleNotices(events))
	require.NoError(t, r.stop(t))
}

func TestTeardownDuringRuntimeStart(t *testing.T) {
	f := growingStack(t, "db", freePort(t), infra("db", freePort(t)),
		fmt.Sprintf(`'%s' -listen :{{port}} -ready-after 30s`, fakesvc))
	dk := &fakeDocker{}
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend"}}, Deps{Docker: dk.factory})
	r.untilStatus(t, map[string]string{"backend": "ready"})
	backend := running(t, f).Procs["backend"].PID

	started := make(chan error, 1)
	go func() {
		_, err := ctl.Start(context.Background(), []string{"web"}, false)
		started <- err
	}()
	r.untilStatus(t, map[string]string{"web": "starting"})
	var web int
	r.until(t, "web spawned", func() bool {
		web = running(t, f).Procs["web"].PID
		return web > 0
	})

	require.NoError(t, r.stop(t))
	select {
	case <-started:
	case <-time.After(waitTimeout):
		t.Fatal("Start did not return after teardown")
	}
	assert.Contains(t, dk.Calls(), "Down false")
	assertTornDown(t, f, backend, web)
}

func TestStartExitedService(t *testing.T) {
	f := writeStack(t, service("backend", freePort(t), listening())+service("flaky", 0, "echo x >> starts; sleep 0.3; exit 3"))
	r, ctl := startAttached(t, f, UpOptions{}, Deps{Docker: noDocker(t)})
	r.untilStatus(t, map[string]string{"backend": "ready", "flaky": "exited (code 3)"})

	assert.Equal(t, []StartResult{{"flaky", "started"}}, start(t, ctl, "flaky"))
	r.until(t, "flaky started again", func() bool { return starts(t, f) == 2 })
	require.NoError(t, r.stop(t))
}

// processes counts the processes whose command line contains marker.
func processes(t *testing.T, marker string) int {
	t.Helper()
	out, _ := exec.Command("pgrep", "-f", marker).Output()
	return len(strings.Fields(string(out)))
}

func staleNotices(events <-chan Event) []string {
	var stale []string
	for _, n := range notices(events) {
		if strings.Contains(n, "references") {
			stale = append(stale, n)
		}
	}
	return stale
}

func TestNoStaleNoticeForServiceAlreadySelected(t *testing.T) {
	f := writeStack(t, service("backend", freePort(t), listening())+
		service("web", freePort(t), listening(), `env.UPSTREAM = "{{backend.url}}"`))
	events := make(chan Event, 1024)
	r, ctl := startAttached(t, f, UpOptions{}, Deps{Docker: noDocker(t), Events: events})
	r.untilStatus(t, map[string]string{"backend": "ready", "web": "ready"})
	require.NoError(t, ctl.Stop(context.Background(), "backend"))

	assert.Equal(t, []StartResult{{"backend", "started"}}, start(t, ctl, "backend"))
	assert.Empty(t, staleNotices(events), "web saw backend's URL when it started")
	require.NoError(t, r.stop(t))
}

func TestStaleNoticeBeforeEarlyFailure(t *testing.T) {
	f := writeStack(t, service("backend", freePort(t), listening(), `env.UPSTREAM = "{{web.url}}"`)+
		service("web", freePort(t), listening())+
		service("zbroken", freePort(t), "sleep 30", `ready_timeout = "300ms"`))
	events := make(chan Event, 1024)
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend"}}, Deps{Docker: noDocker(t), Events: events})
	r.untilStatus(t, map[string]string{"backend": "ready"})

	results := start(t, ctl, "web", "zbroken")
	require.Len(t, results, 2)
	assert.Equal(t, StartResult{"web", "started"}, results[0])
	assert.True(t, strings.HasPrefix(results[1].Outcome, "failed: "), results[1].Outcome)
	assert.Equal(t, []string{"backend references web; restart it to pick up web's URL"}, staleNotices(events))
	require.NoError(t, r.stop(t))
}

func TestStartRecordsServicesNotAProfile(t *testing.T) {
	f := writeStack(t, "[profiles]\napi = [\"backend\"]\nbackend = [\"web\"]\n\n"+
		service("backend", freePort(t), listening())+service("web", freePort(t), listening()))
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"api"}}, Deps{Docker: noDocker(t)})
	r.untilStatus(t, map[string]string{"backend": "ready"})
	require.NoError(t, ctl.Stop(context.Background(), "backend"))

	assert.Equal(t, []StartResult{{"backend", "started"}}, start(t, ctl, "backend"))
	assert.Equal(t, "absent", component(ctl.Status(), "web").State, "the grown selection was read as profile backend")
	rec := running(t, f)
	assert.Equal(t, []string{"backend"}, rec.Args)
	assert.True(t, rec.ServiceArgs)
	require.NoError(t, r.stop(t))
}

func TestStartRestoresPlanWhenRunRecordFails(t *testing.T) {
	f := writeStack(t, service("backend", freePort(t), listening())+service("web", freePort(t), "touch web-started; "+listening()))
	r, ctl := startAttached(t, f, UpOptions{Args: []string{"backend"}}, Deps{Docker: noDocker(t)})
	r.untilStatus(t, map[string]string{"backend": "ready"})
	record := filepath.Join(f.state().Root, "running.json")
	require.NoError(t, os.Remove(record))
	require.NoError(t, os.Mkdir(record, 0o755))

	results := start(t, ctl, "web")
	require.Len(t, results, 1)
	assert.True(t, strings.HasPrefix(results[0].Outcome, "failed: "), results[0].Outcome)
	assert.False(t, f.exists("web-started"))
	s := ctl.(*session)
	s.mu.Lock()
	assert.Equal(t, plan.Absent, s.cur.plan.States["web"], "the grown plan stayed current")
	assert.Equal(t, []string{"backend"}, s.args)
	s.mu.Unlock()
	require.NoError(t, os.Remove(record))
	require.NoError(t, r.stop(t))
}
