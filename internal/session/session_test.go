//go:build unix

package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oneroar/proteus/internal/docker"
	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/stack"
	"github.com/oneroar/proteus/internal/state"
)

const (
	helperStackEnv   = "PROTEUS_TEST_UP_STACK"
	helperFakesvcEnv = "PROTEUS_TEST_FAKESVC"
	stackName        = "demo"
	waitTimeout      = 20 * time.Second
)

var fakesvc string

func TestMain(m *testing.M) {
	if path := os.Getenv(helperFakesvcEnv); path != "" {
		fakesvc = path
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "fakesvc")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fakesvc = filepath.Join(dir, "fakesvc")
	build := exec.Command("go", "build", "-o", fakesvc, "../runner/testdata/fakesvc")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building fakesvc: %v\n%s", err, out)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// syncBuffer is an io.Writer safe to read while Up writes to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// fakeDocker records Available, Up, Down, PS and Logs in call order, and the
// components it was asked to follow; LogsCommand returns logsCmd, a
// long-running command teardown must stop.
type fakeDocker struct {
	availableErr error
	upErr        error
	downErr      error
	blockDown    bool // Down waits for its ctx to be done
	onUp         func()
	logsCmd      string
	containers   []docker.Container
	psErr        error
	logs         map[string]string

	mu       sync.Mutex
	calls    []string
	followed []string
	projects []string
}

func (f *fakeDocker) factory(project, _ string) Docker {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.projects = append(f.projects, project)
	return f
}

func (f *fakeDocker) Projects() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.projects...)
}

func (f *fakeDocker) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeDocker) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeDocker) Followed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.followed...)
}

func (f *fakeDocker) Available(context.Context) error {
	f.record("Available")
	return f.availableErr
}

func (f *fakeDocker) Up(_ context.Context, services []string, _ time.Duration, recreate bool) error {
	call := "Up "
	if recreate {
		call += "--force-recreate "
	}
	f.record(call + strings.Join(services, ","))
	if f.onUp != nil {
		f.onUp()
	}
	return f.upErr
}

func (f *fakeDocker) Down(ctx context.Context, volumes bool) error {
	f.record(fmt.Sprintf("Down %v", volumes))
	if f.blockDown {
		<-ctx.Done()
		return ctx.Err()
	}
	return f.downErr
}

func (f *fakeDocker) PS(context.Context) ([]docker.Container, error) {
	f.record("PS")
	return f.containers, f.psErr
}

func (f *fakeDocker) Logs(_ context.Context, service string, tail int) (string, error) {
	f.record(fmt.Sprintf("Logs %s %d", service, tail))
	return f.logs[service], nil
}

func (f *fakeDocker) LogsCommand(service string) string {
	f.mu.Lock()
	f.followed = append(f.followed, service)
	f.mu.Unlock()
	if f.logsCmd == "" {
		return "sleep 3600; :"
	}
	return f.logsCmd
}

// fixture is a stack file written to a temp dir.
type fixture struct{ dir, file string }

func writeStack(t *testing.T, body string) fixture {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, stack.FileName)
	content := fmt.Sprintf("[stack]\nname = %q\n\n%s", stackName, body)
	require.NoError(t, os.WriteFile(file, []byte(content), 0o644))
	return fixture{dir: dir, file: file}
}

func (f fixture) state() state.Dir {
	return state.Dir{Root: filepath.Join(f.dir, ".proteus", stackName)}
}

func (f fixture) exists(name string) bool {
	_, err := os.Stat(filepath.Join(f.dir, name))
	return err == nil
}

// service renders a [services.<name>] block running in the stack dir.
func service(name string, port int, run string, extra ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[services.%s]\npath = \".\"\nrun = %q\n", name, run)
	if port > 0 {
		fmt.Fprintf(&b, "port = %d\n", port)
	}
	for _, e := range extra {
		b.WriteString(e + "\n")
	}
	b.WriteString("\n")
	return b.String()
}

func infra(name string, port int) string {
	return fmt.Sprintf("[infra.%s]\nimage = \"postgres:17\"\nport = %d\nurl = \"postgres://127.0.0.1:{{port}}/db\"\n\n", name, port)
}

// listening is a fakesvc command that prints $UPSTREAM and listens on the
// service's port.
func listening() string { return fmt.Sprintf(`'%s' -listen :{{port}} -print "$UPSTREAM"`, fakesvc) }

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func listen(t *testing.T, port int) {
	t.Helper()
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
}

// upRun is an Up running in the background.
type upRun struct {
	f      fixture
	out    *syncBuffer
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

func startUp(t *testing.T, f fixture, o UpOptions, docker func(string, string) Docker) *upRun {
	t.Helper()
	return startUpWith(t, f, o, Deps{Docker: docker})
}

// startUpWith runs Up with d, whose Out and Environ it fills in.
func startUpWith(t *testing.T, f fixture, o UpOptions, d Deps) *upRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &upRun{f: f, out: &syncBuffer{}, cancel: cancel, done: make(chan struct{})}
	d.Out, d.Environ = r.out, os.Environ()
	go func() {
		r.err = Up(ctx, f.file, o, d)
		close(r.done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(waitTimeout):
			t.Error("Up did not return after cancel")
		}
	})
	return r
}

func (r *upRun) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-r.done:
		return r.err
	case <-time.After(waitTimeout):
		t.Fatalf("Up did not return; output:\n%s", r.out)
		return nil
	}
}

func (r *upRun) stop(t *testing.T) error {
	t.Helper()
	r.cancel()
	return r.wait(t)
}

// until polls cond until it holds, failing the test if Up returns first or
// the wait times out.
func (r *upRun) until(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for !cond() {
		select {
		case <-r.done:
			t.Fatalf("Up returned (%v) while waiting for %s; output:\n%s", r.err, what, r.out)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; output:\n%s", what, r.out)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r *upRun) status() map[string]string {
	reply, err := Call(r.f.state().Socket(), Request{Cmd: "status"})
	if err != nil {
		return nil
	}
	return reply.Services
}

func (r *upRun) untilStatus(t *testing.T, want map[string]string) {
	t.Helper()
	r.until(t, fmt.Sprintf("status %v", want), func() bool {
		got := r.status()
		for name, st := range want {
			if got[name] != st {
				return false
			}
		}
		return true
	})
}

func (r *upRun) untilOutput(t *testing.T, pattern string) {
	t.Helper()
	re := regexp.MustCompile(pattern)
	r.until(t, "output "+pattern, func() bool { return re.MatchString(r.out.String()) })
}

func running(t *testing.T, f fixture) state.Running {
	t.Helper()
	rec, ok, err := f.state().ReadRunning()
	require.NoError(t, err)
	require.True(t, ok, "no running record")
	return rec
}

// assertTornDown checks the state a finished Up must leave: none of pids
// alive, no run record, no socket and a free lock.
func assertTornDown(t *testing.T, f fixture, pids ...int) {
	t.Helper()
	for _, pid := range pids {
		assert.False(t, state.Alive(pid), "pid %d still alive", pid)
	}
	_, ok, err := f.state().ReadRunning()
	assert.NoError(t, err)
	assert.False(t, ok, "run record left behind")
	_, err = os.Stat(f.state().Socket())
	assert.True(t, errors.Is(err, os.ErrNotExist), "socket left behind: %v", err)
	release, err := f.state().Lock()
	if assert.NoError(t, err, "lock still held") {
		release()
	}
}

func noDocker(t *testing.T) func(string, string) Docker {
	return func(string, string) Docker {
		t.Error("Docker factory called for a stack without infra or mocks")
		return &fakeDocker{}
	}
}

func TestUpStartsInOrderAndWiresEnv(t *testing.T) {
	apiPort, clientPort := freePort(t), freePort(t)
	f := writeStack(t, service("api", apiPort, listening())+
		service("client", clientPort, listening(), `needs = ["api"]`, `env.UPSTREAM = "{{api.url}}"`))

	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.untilOutput(t, fmt.Sprintf(`client\s+\| http://127\.0\.0\.1:%d\n`, apiPort))
	r.untilStatus(t, map[string]string{"api": "ready", "client": "ready"})
	rec := running(t, f)
	require.NoError(t, r.stop(t))

	out := r.out.String()
	apiReady := regexp.MustCompile(`api\s+\| ready`).FindStringIndex(out)
	clientFirst := regexp.MustCompile(`client\s+\|`).FindStringIndex(out)
	require.NotNil(t, apiReady, out)
	require.NotNil(t, clientFirst, out)
	assert.Less(t, apiReady[0], clientFirst[0], "api ready must precede client output:\n%s", out)
	assertTornDown(t, f, rec.Procs["api"].PID, rec.Procs["client"].PID)
}

func TestUpWithoutInfraNeverCallsDocker(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening()))
	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "ready"})
	require.NoError(t, r.stop(t))
	assert.Contains(t, r.out.String(), "stopping…\n")
}

func TestUpDockerUnavailable(t *testing.T) {
	f := writeStack(t, infra("db", freePort(t))+
		service("api", freePort(t), "touch api-started && "+listening(), `needs = ["db"]`))
	dk := &fakeDocker{availableErr: errors.New("Docker is not running (docker info failed): Cannot connect")}

	err := startUp(t, f, UpOptions{}, dk.factory).wait(t)
	require.EqualError(t, err, "Docker is not running (docker info failed): Cannot connect")
	assert.False(t, f.exists("api-started"), "a host process was started")
	assert.Equal(t, []string{"Available"}, dk.Calls())
	assertTornDown(t, f)
}

func TestUpComposeOrderAndTeardown(t *testing.T) {
	marker := fmt.Sprintf("proteus-logs-%d", time.Now().UnixNano())
	f := writeStack(t, infra("db", freePort(t))+
		fmt.Sprintf("[proteus]\nimage = \"proteus-engine:local\"\nport = %d\n\n[mocks.greeter]\nspec = \"greeter.yaml\"\n\n", freePort(t))+
		service("api", freePort(t), listening(), `needs = ["db", "greeter"]`))
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "greeter.yaml"), []byte("openapi: 3.0.0\n"), 0o644))

	var composeAtUp, configAtUp bool
	dk := &fakeDocker{logsCmd: "sleep 3600; echo " + marker}
	dk.onUp = func() {
		_, err := os.Stat(f.state().ComposeFile())
		composeAtUp = err == nil
		_, err = os.Stat(f.state().ProteusConfig())
		configAtUp = err == nil
	}

	r := startUp(t, f, UpOptions{}, dk.factory)
	r.untilStatus(t, map[string]string{"api": "ready"})
	assert.True(t, followersRunning(t, marker), "logs followers not running")
	require.NoError(t, r.stop(t))

	assert.Equal(t, []string{"Available", "Up db,proteus", "Down false"}, dk.Calls())
	assert.Contains(t, r.out.String(), "starting infra: db, proteus\n")
	for _, project := range dk.Projects() {
		assert.Equal(t, "proteus-"+stackName, project, "compose project must be namespaced so --remove-orphans never touches another project")
	}
	assert.NotEmpty(t, dk.Projects())
	assert.True(t, composeAtUp, "compose file missing when Up was called")
	assert.True(t, configAtUp, "proteus config missing when Up was called")
	assert.False(t, followersRunning(t, marker), "logs followers left running")
	assertTornDown(t, f)

	assert.False(t, f.exists(".proteus/demo/compose.yaml"), "compose file left behind")
	assert.False(t, f.exists(".proteus/demo/proteus/proteus.toml"), "proteus config left behind")
	var out syncBuffer
	require.NoError(t, Down(context.Background(), f.file, false, Deps{Docker: noDocker(t), Out: &out}))
	assert.Equal(t, "stack \"demo\" is not running\n", out.String())
}

// mockStack has infra db, the Proteus engine for mock greeter, and an api
// that needs both.
func mockStack(t *testing.T) fixture {
	f := writeStack(t, infra("db", freePort(t))+
		fmt.Sprintf("[proteus]\nimage = \"proteus-engine:local\"\nport = %d\n\n[mocks.greeter]\nspec = \"greeter.yaml\"\n\n", freePort(t))+
		service("api", freePort(t), "touch api-started && "+listening(), `needs = ["db", "greeter"]`))
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "greeter.yaml"), []byte("openapi: 3.0.0\n"), 0o644))
	return f
}

// proteusUnhealthy is a fakeDocker whose compose Up fails with db healthy and
// the Proteus engine exited.
func proteusUnhealthy() *fakeDocker {
	return &fakeDocker{
		upErr: errors.New("container proteus exited (1)"),
		containers: []docker.Container{
			{Service: "db", State: "running", Health: "healthy"},
			{Service: "proteus", State: "exited"},
		},
		logs: map[string]string{"db": "db is fine\n", "proteus": "loading config\nbad spec\n"},
	}
}

func TestUpComposeFailurePrintsFailedComponentLogs(t *testing.T) {
	f := mockStack(t)
	dk := proteusUnhealthy()

	r := startUp(t, f, UpOptions{}, dk.factory)
	err := r.wait(t)
	require.EqualError(t, err, "proteus failed to start: container proteus exited (1)")
	out := r.out.String()
	assert.Contains(t, out, "starting infra: db, proteus\nlast lines of proteus:\n  loading config\n  bad spec\n")
	assert.NotContains(t, out, "last lines of db")
	assert.Equal(t, []string{"Available", "Up db,proteus", "PS", "Logs proteus 20", "Down false"}, dk.Calls())
	assert.False(t, f.exists("api-started"), "a host process was started")
	assertTornDown(t, f)
}

func TestUpComposeFailureWithoutPSBlamesEveryComponent(t *testing.T) {
	f := mockStack(t)
	dk := proteusUnhealthy()
	dk.psErr = errors.New("ps failed")

	r := startUp(t, f, UpOptions{}, dk.factory)
	require.EqualError(t, r.wait(t), "db, proteus failed to start: container proteus exited (1)")
	out := r.out.String()
	assert.Contains(t, out, "last lines of db:\n  db is fine\nlast lines of proteus:\n  loading config\n  bad spec\n")
}

func TestUpComposeFailureKeepGoing(t *testing.T) {
	f := mockStack(t)
	dk := proteusUnhealthy()

	r := startUp(t, f, UpOptions{KeepGoing: true}, dk.factory)
	r.untilStatus(t, map[string]string{"api": "ready"})
	out := r.out.String()
	assert.Contains(t, out, "! proteus failed to start; continuing (--keep-going)\n! api needs greeter, which failed to start\n")
	assert.Equal(t, []string{"db"}, dk.Followed(), "only running containers are followed")
	reply, err := Call(f.state().Socket(), Request{Cmd: "status"})
	require.NoError(t, err)
	assert.Equal(t, []string{"proteus"}, reply.Failed)
	require.NoError(t, r.stop(t))
	assertTornDown(t, f)
}

func TestUpInfraWithoutPort(t *testing.T) {
	f := writeStack(t, "[infra.worker]\nimage = \"busybox:1\"\n\n"+
		service("api", freePort(t), listening(), `needs = ["worker"]`))
	dk := &fakeDocker{}
	r := startUp(t, f, UpOptions{}, dk.factory)
	r.untilStatus(t, map[string]string{"api": "ready"})
	require.NoError(t, r.stop(t))
	assert.Equal(t, []string{"Available", "Up worker", "Down false"}, dk.Calls())
}

func TestPortConflictsSkipsInfraWithoutPort(t *testing.T) {
	p := plan.Plan{Stack: stack.Stack{Infra: map[string]stack.Infra{"worker": {Name: "worker"}}}, Infra: []string{"worker"}}
	assert.NoError(t, portConflicts(p))
}

func TestUpStopsServiceWhenRunRecordCannotBeWritten(t *testing.T) {
	marker := fmt.Sprintf("31.%d", time.Now().UnixNano()%1000000)
	f := writeStack(t, infra("db", freePort(t))+service("worker", 0, "sleep "+marker, `needs = ["db"]`))
	dk := &fakeDocker{}
	dk.onUp = func() {
		record := filepath.Join(f.state().Root, "running.json")
		_ = os.Remove(record)
		_ = os.Mkdir(record, 0o755)
	}

	r := startUp(t, f, UpOptions{KeepGoing: true}, dk.factory)
	r.untilOutput(t, "worker failed to start; continuing")
	assert.False(t, followersRunning(t, "sleep "+marker), "service left running")
}

func followersRunning(t *testing.T, marker string) bool {
	t.Helper()
	out, _ := exec.Command("pgrep", "-f", marker).Output()
	return len(bytes.TrimSpace(out)) > 0
}

// failingStack has an api that never listens within 300ms and a client that
// needs it.
func failingStack(t *testing.T) (fixture, int) {
	apiPort := freePort(t)
	return writeStack(t, infra("db", freePort(t))+
		service("api", apiPort, "sleep 30", `needs = ["db"]`, `ready_timeout = "300ms"`)+
		service("client", freePort(t), "touch client-started && "+listening(), `needs = ["api"]`)), apiPort
}

func TestUpFailFastOnReadyTimeout(t *testing.T) {
	f, apiPort := failingStack(t)
	dk := &fakeDocker{}

	err := startUp(t, f, UpOptions{}, dk.factory).wait(t)
	require.EqualError(t, err, fmt.Sprintf("api failed to start: 127.0.0.1:%d not ready after 300ms", apiPort))
	assert.False(t, f.exists("client-started"), "dependant was started")
	assert.Equal(t, []string{"Available", "Up db", "Down false"}, dk.Calls())
	assertTornDown(t, f)
}

func TestUpKeepGoing(t *testing.T) {
	f, _ := failingStack(t)
	r := startUp(t, f, UpOptions{KeepGoing: true}, (&fakeDocker{}).factory)
	r.untilStatus(t, map[string]string{"api": "absent", "client": "ready"})
	assert.Contains(t, r.out.String(), "! api failed to start; continuing (--keep-going)\n! client needs api, which failed to start\n")
	assert.True(t, f.exists("client-started"))

	reply, err := Call(f.state().Socket(), Request{Cmd: "restart", Service: "api"})
	require.NoError(t, err)
	assert.Contains(t, reply.Error, "api failed to start: ", "a service that failed to start can be restarted")
	require.NoError(t, r.stop(t))
	assertTornDown(t, f)
}

func TestUpExitedServiceReported(t *testing.T) {
	f := writeStack(t, service("api", 0, "sleep 1; echo last-words; exit 3")+
		service("client", freePort(t), listening(), `needs = ["api"]`))
	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.untilOutput(t, `api exited with code 3; last lines:\n(.*\n)*.*last-words`)
	r.untilStatus(t, map[string]string{"api": "exited (code 3)", "client": "ready"})
	select {
	case <-r.done:
		t.Fatal("Up returned while client was still running")
	case <-time.After(300 * time.Millisecond):
	}
	require.NoError(t, r.stop(t))
	assertTornDown(t, f)
}

func TestUpExternalNotStarted(t *testing.T) {
	apiPort := freePort(t)
	listen(t, apiPort)
	f := writeStack(t, service("api", apiPort, "touch api-started && "+listening())+
		service("client", freePort(t), listening(), `needs = ["api"]`, `env.UPSTREAM = "{{api.url}}"`))

	r := startUp(t, f, UpOptions{External: []string{"api"}}, noDocker(t))
	r.untilOutput(t, fmt.Sprintf(`client\s+\| http://127\.0\.0\.1:%d\n`, apiPort))
	r.untilStatus(t, map[string]string{"api": "external", "client": "ready"})
	assert.NotContains(t, running(t, f).Procs, "api")
	assert.False(t, f.exists("api-started"), "external service was spawned")

	reply, err := Call(f.state().Socket(), Request{Cmd: "restart", Service: "api"})
	require.NoError(t, err)
	assert.Equal(t, "api is external; restart it yourself", reply.Error)
	require.NoError(t, r.stop(t))
}

func TestUpPortInUse(t *testing.T) {
	apiPort := freePort(t)
	listen(t, apiPort)
	f := writeStack(t, service("api", apiPort, "touch api-started && "+listening()))

	err := startUp(t, f, UpOptions{}, noDocker(t)).wait(t)
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), fmt.Sprintf("port %d for api is in use", apiPort)), err.Error())
	assert.False(t, f.exists("api-started"), "a host process was started")
	assertTornDown(t, f)
}

func TestUpAlreadyRunning(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening()))
	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "ready"})

	err := Up(context.Background(), f.file, UpOptions{}, Deps{Docker: noDocker(t), Out: &syncBuffer{}, Environ: os.Environ()})
	want := fmt.Sprintf(`stack "demo" is already up (pid %d); use 'proteus status' or 'proteus down'`, os.Getpid())
	require.EqualError(t, err, want)
	require.NoError(t, r.stop(t))
}

func TestUpCleansStaleRun(t *testing.T) {
	apiPort := freePort(t)
	f := writeStack(t, service("api", apiPort, listening()))

	leftover := exec.Command(fakesvc, "-listen", fmt.Sprintf(":%d", apiPort))
	leftover.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, leftover.Start())
	reaped := make(chan struct{})
	go func() { _ = leftover.Wait(); close(reaped) }()
	t.Cleanup(func() { _ = syscall.Kill(-leftover.Process.Pid, syscall.SIGKILL) })
	require.Eventually(t, func() bool {
		conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", apiPort))
		if err == nil {
			conn.Close()
		}
		return err == nil
	}, waitTimeout, 20*time.Millisecond)

	dead := exec.Command("true")
	require.NoError(t, dead.Run())
	pid := leftover.Process.Pid
	require.NoError(t, f.state().WriteRunning(state.Running{
		PID:   dead.Process.Pid,
		Procs: map[string]state.Proc{"api": {PID: pid, PGID: pid}},
	}))
	require.NoError(t, os.WriteFile(f.state().ComposeFile(), []byte("services: {}\n"), 0o644))

	dk := &fakeDocker{}
	r := startUp(t, f, UpOptions{}, dk.factory)
	r.untilStatus(t, map[string]string{"api": "ready"})
	assert.Contains(t, r.out.String(), "cleaned up a previous run that did not exit cleanly")
	assert.Equal(t, []string{"Down false"}, dk.Calls())
	select {
	case <-reaped:
	case <-time.After(waitTimeout):
		t.Fatal("leftover process group was not killed")
	}
	assert.NotEqual(t, pid, running(t, f).Procs["api"].PID)
	require.NoError(t, r.stop(t))
	assertTornDown(t, f)
}

func TestUpStaleCleanupFailureOnlyWarns(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening()))
	dead := exec.Command("true")
	require.NoError(t, dead.Run())
	require.NoError(t, f.state().WriteRunning(state.Running{PID: dead.Process.Pid}))
	require.NoError(t, os.WriteFile(f.state().ComposeFile(), []byte("services: {}\n"), 0o644))

	dk := &fakeDocker{downErr: errors.New("daemon gone")}
	r := startUp(t, f, UpOptions{}, dk.factory)
	r.untilStatus(t, map[string]string{"api": "ready"})
	out := r.out.String()
	assert.Contains(t, out, "! could not stop the previous run's containers: daemon gone\n")
	assert.NotContains(t, out, "cleaned up a previous run")
	require.NoError(t, r.stop(t))
}

func TestKillsStaleGroups(t *testing.T) {
	boot := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	booted := func() (time.Time, error) { return boot, nil }
	unknown := func() (time.Time, error) { return time.Time{}, errors.New("no boot time") }
	tests := []struct {
		name    string
		started time.Time
		boot    func() (time.Time, error)
		want    bool
	}{
		{"started since boot", boot.Add(time.Hour), booted, true},
		{"started before a reboot", boot.Add(-time.Hour), booted, false},
		{"boot time unknown", boot.Add(-time.Hour), unknown, true},
		{"start time unrecorded", time.Time{}, booted, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, killsStaleGroups(state.Running{Started: tt.started}, tt.boot))
		})
	}
}

func TestRestartWhileStartingWaitsForStartup(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), fmt.Sprintf(`'%s' -listen :{{port}} -ready-after 1s`, fakesvc)))
	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "starting"})
	first := running(t, f).Procs["api"].PID

	reply, err := Call(f.state().Socket(), Request{Cmd: "restart", Service: "api"})
	require.NoError(t, err)
	assert.Empty(t, reply.Error, "a restart during startup queues behind it")
	assert.Equal(t, "ready", r.status()["api"])
	after := running(t, f).Procs["api"].PID
	assert.NotEqual(t, first, after)
	assert.False(t, state.Alive(first), "first api process still alive")
	require.NoError(t, r.stop(t))
	assertTornDown(t, f, after)
}

func TestControlRestartExitedService(t *testing.T) {
	f := writeStack(t, service("flaky", 0, "if [ -f again ]; then sleep 30; else touch again; sleep 0.3; exit 3; fi")+
		service("idle", 0, "sleep 30"))
	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.untilStatus(t, map[string]string{"flaky": "exited (code 3)", "idle": "ready"})

	reply, err := Call(f.state().Socket(), Request{Cmd: "restart", Service: "flaky"})
	require.NoError(t, err)
	assert.Empty(t, reply.Error)
	assert.Equal(t, "ready", r.status()["flaky"])
	pid := running(t, f).Procs["flaky"].PID
	assert.True(t, state.Alive(pid), "restarted flaky not running")
	require.NoError(t, r.stop(t))
	assertTornDown(t, f, pid)
}

func TestControlRestartAndStatus(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening())+service("idle", 0, "sleep 30"))
	r := startUp(t, f, UpOptions{Args: []string{"api"}}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "ready", "idle": "absent"})
	before := running(t, f).Procs["api"].PID

	reply, err := Call(f.state().Socket(), Request{Cmd: "restart", Service: "api"})
	require.NoError(t, err)
	assert.Empty(t, reply.Error)
	after := running(t, f).Procs["api"].PID
	assert.NotEqual(t, before, after)
	assert.False(t, state.Alive(before), "old api process still alive")
	assert.Equal(t, "ready", r.status()["api"])

	reply, err = Call(f.state().Socket(), Request{Cmd: "restart", Service: "idle"})
	require.NoError(t, err)
	assert.Equal(t, "idle is not running", reply.Error)
	reply, err = Call(f.state().Socket(), Request{Cmd: "bogus"})
	require.NoError(t, err)
	assert.Equal(t, `unknown command "bogus"`, reply.Error)

	require.NoError(t, r.stop(t))
	assertTornDown(t, f, after)
}

func TestSocketStartAndStop(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening())+service("late", 0, "sleep 30"))
	r := startUp(t, f, UpOptions{Args: []string{"api"}}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "ready", "late": "absent"})

	reply, err := Call(f.state().Socket(), Request{Cmd: "start", Services: []string{"api", "late"}})
	require.NoError(t, err)
	assert.Empty(t, reply.Error)
	assert.ElementsMatch(t, []StartResult{{"api", "already running"}, {"late", "started"}}, reply.Results)
	assert.Equal(t, "ready", r.status()["late"])

	reply, err = Call(f.state().Socket(), Request{Cmd: "stop", Service: "late"})
	require.NoError(t, err)
	assert.Empty(t, reply.Error)
	assert.Equal(t, "stopped", r.status()["late"])

	reply, err = Call(f.state().Socket(), Request{Cmd: "stop", Service: "late"})
	require.NoError(t, err)
	assert.Equal(t, "late is not running", reply.Error)
	require.NoError(t, r.stop(t))
}

// TestHelperUp runs Up in a subprocess for TestDownSignalsLiveUp, stopping on
// SIGINT like the CLI does.
func TestHelperUp(t *testing.T) {
	file := os.Getenv(helperStackEnv)
	if file == "" {
		t.Skip("helper process only")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	d := Deps{Docker: (&fakeDocker{}).factory, Out: os.Stdout, Environ: os.Environ()}
	if err := Up(ctx, file, UpOptions{}, d); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestDownSignalsLiveUp(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening()))
	var out syncBuffer
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperUp$")
	cmd.Env = append(os.Environ(), helperStackEnv+"="+f.file, helperFakesvcEnv+"="+fakesvc)
	cmd.Stdout, cmd.Stderr = &out, &out
	require.NoError(t, cmd.Start())
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	r := &upRun{f: f, out: &out, done: make(chan struct{})}
	r.untilStatus(t, map[string]string{"api": "ready"})
	rec := running(t, f)
	require.Equal(t, cmd.Process.Pid, rec.PID)

	require.NoError(t, Down(context.Background(), f.file, false, Deps{Docker: noDocker(t), Out: &out, Environ: os.Environ()}))
	select {
	case err := <-exited:
		require.NoError(t, err, out.String())
	case <-time.After(waitTimeout):
		t.Fatalf("up did not exit; output:\n%s", out.String())
	}
	assertTornDown(t, f, rec.Procs["api"].PID)
}

func TestDownNotRunning(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening()))
	var out syncBuffer
	require.NoError(t, Down(context.Background(), f.file, false, Deps{Docker: noDocker(t), Out: &out}))
	assert.Equal(t, "stack \"demo\" is not running\n", out.String())
}

func TestDownCleansStaleRun(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening()))
	dead := exec.Command("true")
	require.NoError(t, dead.Run())
	require.NoError(t, f.state().WriteRunning(state.Running{PID: dead.Process.Pid}))
	require.NoError(t, os.WriteFile(f.state().ComposeFile(), []byte("services: {}\n"), 0o644))

	dk := &fakeDocker{}
	var out syncBuffer
	require.NoError(t, Down(context.Background(), f.file, true, Deps{Docker: dk.factory, Out: &out}))
	assert.Equal(t, []string{"Down true"}, dk.Calls())
	assert.Contains(t, out.String(), "cleaned up a previous run that did not exit cleanly")
	assertTornDown(t, f)
	assert.False(t, f.exists(".proteus/demo/compose.yaml"), "compose file left behind")
}

func TestDownVolumesWithoutComposeFileStillDownsProject(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening()))
	dead := exec.Command("true")
	require.NoError(t, dead.Run())
	require.NoError(t, f.state().WriteRunning(state.Running{PID: dead.Process.Pid}))

	dk := &fakeDocker{}
	require.NoError(t, Down(context.Background(), f.file, true, Deps{Docker: dk.factory, Out: &syncBuffer{}}))
	assert.Equal(t, []string{"Down true"}, dk.Calls())
}

func TestDownWaitsForLockWhenRecordedPIDIsDead(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening()))
	dead := exec.Command("true")
	require.NoError(t, dead.Run())
	require.NoError(t, f.state().WriteRunning(state.Running{PID: dead.Process.Pid}))
	release, err := f.state().Lock()
	require.NoError(t, err)
	time.AfterFunc(300*time.Millisecond, release)

	var out syncBuffer
	require.NoError(t, Down(context.Background(), f.file, false, Deps{Docker: noDocker(t), Out: &out}))
}

func TestStopLevels(t *testing.T) {
	s := stack.Stack{Services: map[string]stack.Service{
		"db-migrate": {},
		"api":        {Needs: []string{"db-migrate", "pg"}},
		"worker":     {Needs: []string{"api"}},
		"web":        {Needs: []string{"api"}},
		"docs":       {},
	}}
	p := plan.Plan{Stack: s, Order: []string{"db-migrate", "api", "docs", "web", "worker"}}
	assert.Equal(t, [][]string{{"web", "worker"}, {"api"}, {"db-migrate", "docs"}}, stopLevels(p))
}

func TestEnviron(t *testing.T) {
	got := environ([]string{"PATH=/bin", "HOME=/h", "UPSTREAM=old", "BROKEN"}, map[string]string{"UPSTREAM": "new", "X": "1"})
	assert.ElementsMatch(t, []string{"PATH=/bin", "HOME=/h", "UPSTREAM=new", "X=1"}, got)
}

// lineSink collects the lines a Sink receives.
type lineSink struct {
	mu    sync.Mutex
	lines []string
}

func (s *lineSink) Line(component, line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines = append(s.lines, component+": "+line)
}

func (s *lineSink) has(line string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.lines, line)
}

func TestUpSinkReplacesPlainOutput(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening()))
	sink := &lineSink{}
	r := startUpWith(t, f, UpOptions{}, Deps{Docker: noDocker(t), Sink: sink})
	r.until(t, "api ready in the sink", func() bool { return sink.has("api: ready") })
	require.NoError(t, r.stop(t))
	assert.NotContains(t, r.out.String(), "| ready")
}

func TestUpMigratesLegacySecrets(t *testing.T) {
	port := freePort(t)
	f := writeStack(t, "[secrets]\ntok = { generate = \"hex32\" }\n\n"+
		service("api", port, listening(), `env.UPSTREAM = "{{secrets.tok}}"`))
	require.NoError(t, os.MkdirAll(f.state().Root, 0o755))
	legacy := filepath.Join(f.state().Root, "secrets.json")
	require.NoError(t, os.WriteFile(legacy, []byte(`{"tok": "legacy-value"}`), 0o600))

	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.untilOutput(t, `api\s+\| legacy-value\n`)
	require.NoError(t, r.stop(t))

	envFile := filepath.Join(f.dir, ".proteus.env")
	data, err := os.ReadFile(envFile)
	require.NoError(t, err)
	assert.Equal(t, "tok=legacy-value\n", string(data))
	info, err := os.Stat(envFile)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	assert.NoFileExists(t, legacy)
}

func TestUpLegacyConflictNotice(t *testing.T) {
	port := freePort(t)
	f := writeStack(t, "[secrets]\ntok = { generate = \"hex32\" }\n\n"+
		service("api", port, listening(), `env.UPSTREAM = "{{secrets.tok}}"`))
	require.NoError(t, os.MkdirAll(f.state().Root, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(f.state().Root, "secrets.json"), []byte(`{"tok": "old"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, ".proteus.env"), []byte("tok=kept\n"), 0o600))

	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.untilOutput(t, `api\s+\| kept\n`)
	require.NoError(t, r.stop(t))

	assert.Equal(t, 1, strings.Count(r.out.String(),
		"! .proteus.env already has tok; ignored the value in .proteus/"+stackName+"/secrets.json\n"), r.out.String())
}

func TestUpSecretCommandFailureFailsStartup(t *testing.T) {
	port := freePort(t)
	f := writeStack(t, "[secrets]\ntok = { command = \"echo nope >&2; exit 1\" }\n\n"+
		service("api", port, listening(), `env.UPSTREAM = "{{secrets.tok}}"`))

	r := startUp(t, f, UpOptions{}, noDocker(t))
	err := r.wait(t)

	require.Error(t, err)
	assert.Contains(t, err.Error(), `secrets.tok: command "echo nope >&2; exit 1" failed: nope`)
	assert.NotContains(t, r.out.String(), "api ")
}

func TestUpFetchesOnlyPlannedSecrets(t *testing.T) {
	webPort := freePort(t)
	f := writeStack(t, `[secrets]
backend_tok = { command = "touch backend-ran; echo b" }
db_pw = { command = "echo pg-secret" }

[profiles]
web = ["web"]

[infra.db]
image = "postgres:17"
port = `+fmt.Sprint(freePort(t))+`
env.POSTGRES_PASSWORD = "{{secrets.db_pw}}"
url = "postgres://127.0.0.1:{{port}}/db"

`+service("backend", freePort(t), listening(), `env.UPSTREAM = "{{secrets.backend_tok}}"`)+
		service("web", webPort, listening(), `needs = ["db"]`))

	var compose []byte
	dk := &fakeDocker{}
	dk.onUp = func() { compose, _ = os.ReadFile(f.state().ComposeFile()) }
	r := startUp(t, f, UpOptions{Args: []string{"web"}}, dk.factory)
	r.untilStatus(t, map[string]string{"web": "ready"})
	require.NoError(t, r.stop(t))

	assert.False(t, f.exists("backend-ran"), "a secret only an absent service uses must not be fetched")
	assert.Contains(t, string(compose), "pg-secret", "an infra secret is fetched before compose runs")
}

func TestRestartRereadsSecrets(t *testing.T) {
	f := writeStack(t, "[secrets]\ntok = {}\n\n"+service("api", freePort(t), listening(), `env.UPSTREAM = "{{secrets.tok}}"`))
	envFile := filepath.Join(f.dir, ".proteus.env")
	require.NoError(t, os.WriteFile(envFile, []byte("tok=first\n"), 0o600))

	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.untilOutput(t, `api\s+\| first\n`)
	require.NoError(t, os.WriteFile(envFile, []byte("tok=second\n"), 0o600))
	reply, err := Call(f.state().Socket(), Request{Cmd: "restart", Service: "api"})
	require.NoError(t, err)
	require.Empty(t, reply.Error)
	r.untilOutput(t, `api\s+\| second\n`)
	require.NoError(t, r.stop(t))
}

func TestGrowFetchesNewSecrets(t *testing.T) {
	f := writeStack(t, "[secrets]\nlate_tok = { command = \"echo run >> runs; echo late-value\" }\n\n"+
		service("api", freePort(t), listening())+
		service("late", freePort(t), listening(), `env.UPSTREAM = "{{secrets.late_tok}}"`))

	r := startUp(t, f, UpOptions{Args: []string{"api"}}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "ready"})
	assert.False(t, f.exists("runs"), "late's secret is not fetched before late is started")
	reply, err := Call(f.state().Socket(), Request{Cmd: "start", Services: []string{"late"}})
	require.NoError(t, err)
	assert.Equal(t, []StartResult{{"late", "started"}}, reply.Results)
	r.untilOutput(t, `late\s+\| late-value\n`)
	require.NoError(t, r.stop(t))

	assert.Equal(t, "run\n", read(t, f, "runs"))
	assert.Contains(t, read(t, f, ".proteus.env"), "late_tok=late-value\n")
}

func TestSecretFailureFailsGrow(t *testing.T) {
	f := writeStack(t, "[secrets]\nlate_tok = { command = \"echo nope >&2; exit 1\" }\n\n"+
		service("api", freePort(t), listening())+
		service("late", freePort(t), listening(), `env.UPSTREAM = "{{secrets.late_tok}}"`))

	r := startUp(t, f, UpOptions{Args: []string{"api"}}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "ready"})
	reply, err := Call(f.state().Socket(), Request{Cmd: "start", Services: []string{"late"}})
	require.NoError(t, err)

	assert.Equal(t, []StartResult{{"late", `failed: secrets.late_tok: command "echo nope >&2; exit 1" failed: nope`}}, reply.Results)
	assert.Equal(t, "ready", r.status()["api"])
	require.NoError(t, r.stop(t))
}

func TestUpWarnsWhenSecretsFileNotIgnored(t *testing.T) {
	f := writeStack(t, "[secrets]\ntok = { generate = \"hex32\" }\n\n"+
		service("api", freePort(t), listening(), `env.UPSTREAM = "{{secrets.tok}}"`))
	require.NoError(t, exec.Command("git", "-C", f.dir, "init", "-q").Run())

	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "ready"})
	require.NoError(t, r.stop(t))

	assert.Contains(t, r.out.String(), "! .proteus.env holds your secrets but git does not ignore it; add it to .gitignore\n")
}
