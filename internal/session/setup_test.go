//go:build unix

package session

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// step renders a [[services.<svc>.setup]] table; inputs may be empty.
func step(svc, name, run string, inputs ...string) string {
	b := fmt.Sprintf("[[services.%s.setup]]\nname = %q\nrun = %q\n", svc, name, run)
	if len(inputs) > 0 {
		b += fmt.Sprintf("inputs = [%q]\n", strings.Join(inputs, `", "`))
	}
	return b + "\n"
}

func read(t *testing.T, f fixture, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, name))
	require.NoError(t, err)
	return string(data)
}

func TestSetupRunsBeforeService(t *testing.T) {
	apiPort, clientPort := freePort(t), freePort(t)
	f := writeStack(t, service("api", apiPort, "echo svc >> order; exec "+listening())+
		step("api", "install", "echo setup >> order")+
		service("client", clientPort, "echo client >> order; exec "+listening(), `needs = ["api"]`))

	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "ready", "client": "ready"})
	require.NoError(t, r.stop(t))

	assert.Equal(t, "setup\nsvc\nclient\n", read(t, f, "order"))
}

func TestSetupStatuses(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening())+
		step("api", "wait", "while [ ! -f go ]; do sleep 0.05; done"))

	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "setting up"})
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "go"), nil, 0o644))
	r.untilStatus(t, map[string]string{"api": "ready"})
	require.NoError(t, r.stop(t))
}

func TestSetupOutputLabelled(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening())+step("api", "install", "echo hello"))

	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "ready"})
	require.NoError(t, r.stop(t))

	log, err := os.ReadFile(filepath.Join(f.state().LogDir(), "api.log"))
	require.NoError(t, err)
	assert.Contains(t, string(log), "setup:install | hello\n")
	assert.Contains(t, r.out.String(), "| setup:install | hello\n")
}

func TestSetupSkipsUnchanged(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening())+
		step("api", "install", "echo ran >> count", "lock"))
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "lock"), []byte("v1"), 0o644))

	for range 2 {
		r := startUp(t, f, UpOptions{}, noDocker(t))
		r.untilStatus(t, map[string]string{"api": "ready"})
		require.NoError(t, r.stop(t))
		if read(t, f, "count") == "ran\n" && strings.Contains(r.out.String(), "setup: install (unchanged)") {
			return
		}
	}
	t.Fatalf("second up did not skip: count=%q", read(t, f, "count"))
}

func TestSetupFailureFailsStart(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), "touch spawned; exec "+listening())+
		step("api", "install", "echo broke; exit 3"))

	r := startUp(t, f, UpOptions{}, noDocker(t))
	err := r.wait(t)

	require.Error(t, err)
	assert.Contains(t, err.Error(), `setup step "install" failed`)
	assert.False(t, f.exists("spawned"), "the service must not start after a failed step")
	assert.Contains(t, r.out.String(), "setup:install | broke")
}

func TestSetupFailureKeepGoing(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening())+
		step("api", "install", "exit 3")+
		service("other", freePort(t), listening()))

	r := startUp(t, f, UpOptions{KeepGoing: true}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "absent", "other": "ready"})
	require.NoError(t, r.stop(t))
}

func TestExternalSkipsSetup(t *testing.T) {
	apiPort := freePort(t)
	listen(t, apiPort)
	f := writeStack(t, service("api", apiPort, listening())+
		step("api", "install", "touch ran")+
		service("client", freePort(t), listening(), `needs = ["api"]`))

	r := startUp(t, f, UpOptions{External: []string{"api"}}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "external", "client": "ready"})
	require.NoError(t, r.stop(t))

	assert.False(t, f.exists("ran"))
}

func TestSetupKilledOnTeardown(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), listening())+
		step("api", "hang", "echo $$ > pid; exec sleep 60"))

	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.until(t, "step started", func() bool { return f.exists("pid") && read(t, f, "pid") != "" })
	rec := running(t, f)
	start := time.Now()
	require.NoError(t, r.stop(t))

	assert.Less(t, time.Since(start), defaultStopGrace+2*time.Second)
	require.Contains(t, rec.Procs, "api", "the step's process group is in the run record")
	var pid int
	_, err := fmt.Sscan(read(t, f, "pid"), &pid)
	require.NoError(t, err)
	assert.Equal(t, pid, rec.Procs["api"].PGID)
	assertTornDown(t, f, pid)
}

func TestRestartQueuedBehindSetup(t *testing.T) {
	f := writeStack(t, service("api", freePort(t), "echo svc >> order; exec "+listening())+
		step("api", "wait", "echo setup >> order; while [ ! -f go ]; do sleep 0.05; done"))

	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "setting up"})
	done := make(chan Reply, 1)
	go func() {
		reply, _ := Call(f.state().Socket(), Request{Cmd: "restart", Service: "api"})
		done <- reply
	}()
	time.Sleep(200 * time.Millisecond)
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "go"), nil, 0o644))
	select {
	case reply := <-done:
		assert.Empty(t, reply.Error)
	case <-time.After(20 * time.Second):
		t.Fatal("restart never returned")
	}
	require.NoError(t, r.stop(t))

	assert.Equal(t, "setup\nsvc\nsetup\nsvc\n", read(t, f, "order"))
}

// countingStack has api with one fingerprinted step that appends to count.
func countingStack(t *testing.T, extra string) fixture {
	t.Helper()
	f := writeStack(t, service("api", freePort(t), listening())+
		step("api", "install", "echo ran >> count", "lock")+extra)
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "lock"), []byte("v1"), 0o644))
	return f
}

// upOnce runs Up until api and every named service are ready, then stops it.
func upOnce(t *testing.T, f fixture, o UpOptions) {
	t.Helper()
	r := startUp(t, f, o, noDocker(t))
	want := map[string]string{"api": "ready"}
	for _, name := range o.Args {
		want[name] = "ready"
	}
	r.untilStatus(t, want)
	require.NoError(t, r.stop(t))
}

func TestUpForceSetup(t *testing.T) {
	f := countingStack(t, "")
	upOnce(t, f, UpOptions{})

	upOnce(t, f, UpOptions{ForceSetup: true})

	assert.Equal(t, "ran\nran\n", read(t, f, "count"))
}

func TestRestartForceSetup(t *testing.T) {
	f := countingStack(t, "")
	r := startUp(t, f, UpOptions{}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "ready"})

	reply, err := Call(f.state().Socket(), Request{Cmd: "restart", Service: "api"})
	require.NoError(t, err)
	require.Empty(t, reply.Error)
	assert.Equal(t, "ran\n", read(t, f, "count"), "a plain restart skips unchanged steps")

	reply, err = Call(f.state().Socket(), Request{Cmd: "restart", Service: "api", Setup: true})
	require.NoError(t, err)
	require.Empty(t, reply.Error)
	require.NoError(t, r.stop(t))

	assert.Equal(t, "ran\nran\n", read(t, f, "count"))
}

func TestStartForceSetup(t *testing.T) {
	f := countingStack(t, service("late", freePort(t), listening(), `needs = ["api"]`)+
		step("late", "install", "echo late >> late-count", "lock"))
	upOnce(t, f, UpOptions{Args: []string{"api", "late"}})
	r := startUp(t, f, UpOptions{Args: []string{"api"}}, noDocker(t))
	r.untilStatus(t, map[string]string{"api": "ready"})

	reply, err := Call(f.state().Socket(), Request{Cmd: "start", Services: []string{"late"}, Setup: true})
	require.NoError(t, err)
	assert.Equal(t, []StartResult{{"late", "started"}}, reply.Results)
	require.NoError(t, r.stop(t))

	assert.Equal(t, "late\nlate\n", read(t, f, "late-count"), "the started service's steps are forced")
	assert.Equal(t, "ran\n", read(t, f, "count"), "an already running service is not set up again")
}

func TestDownVolumesClearsFingerprints(t *testing.T) {
	f := countingStack(t, "")
	upOnce(t, f, UpOptions{})
	require.DirExists(t, f.state().SetupDir())

	require.NoError(t, Down(context.Background(), f.file, true, Deps{Docker: noDocker(t)}))

	assert.NoDirExists(t, f.state().SetupDir())
	upOnce(t, f, UpOptions{})
	assert.Equal(t, "ran\nran\n", read(t, f, "count"))
}

func TestDownKeepsFingerprints(t *testing.T) {
	f := countingStack(t, "")
	upOnce(t, f, UpOptions{})

	require.NoError(t, Down(context.Background(), f.file, false, Deps{Docker: noDocker(t)}))

	assert.DirExists(t, f.state().SetupDir())
}
