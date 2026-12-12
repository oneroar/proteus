//go:build docker

package acceptance

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	checkURL    = "http://127.0.0.1:18082/check"
	helloURL    = "http://127.0.0.1:18081/hello"
	engineImage = "proteus-engine:local"
)

// root is the repository root and binary the proteus CLI built from it once
// for the whole package.
var root, binary string

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	var err error
	if root, err = filepath.Abs("../.."); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	dir, err := os.MkdirTemp("", "proteus-acceptance")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	binary = filepath.Join(dir, "proteus")
	build := exec.Command("go", "build", "-o", binary, "./cmd/proteus")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build: %v\n%s", err, out)
		return 1
	}
	return m.Run()
}

// example is a stack under examples/<name>. Both run client -> api -> Postgres
// on the same ports; mocks also serves the Greeter mock from the Proteus engine.
type example struct {
	name string
	mock bool
}

var (
	basic = example{name: "basic"}
	mocks = example{name: "mocks", mock: true}
)

func (e example) stackFile() string {
	return filepath.Join(root, "examples", e.name, "proteus.stack.toml")
}

func (e example) ports() []int {
	ports := []int{18081, 18082, 15432}
	if e.mock {
		ports = append(ports, 18080)
	}
	return ports
}

func (e example) proteus(args ...string) *exec.Cmd {
	return exec.Command(binary, append(args, "--stack", e.stackFile())...)
}

// requireEngine skips the test when the unpublished engine image has not been
// built locally (make -C ../proteus-engine docker-build).
func requireEngine(t *testing.T) {
	t.Helper()
	if err := exec.Command("docker", "image", "inspect", engineImage).Run(); err != nil {
		t.Skipf("%s is not built; mocks are a preview until the engine image is published", engineImage)
	}
}

// upProcess is a foreground `proteus up` running for the length of a test.
type upProcess struct {
	cmd    *exec.Cmd
	logs   bytes.Buffer
	exited chan struct{}
	err    error
}

// startUp runs `proteus up <args>` in the foreground. Cleanup prints its
// output when the test failed, interrupts it if it still runs, and runs down.
func startUp(t *testing.T, e example, args ...string) *upProcess {
	t.Helper()
	p := &upProcess{exited: make(chan struct{})}
	p.cmd = e.proteus(append(append([]string{"up"}, args...), "--no-tui", "--no-color")...)
	p.cmd.Stdout, p.cmd.Stderr = &p.logs, &p.logs
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.err = p.cmd.Wait(); close(p.exited) }()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("proteus up output:\n%s", p.logs.String())
		}
		select {
		case <-p.exited:
		default:
			p.cmd.Process.Signal(syscall.SIGINT)
			select {
			case <-p.exited:
			case <-time.After(60 * time.Second):
				p.cmd.Process.Kill()
			}
		}
		e.proteus("down").Run()
	})
	return p
}

// interrupt sends SIGINT, as Ctrl-C would, and requires a clean exit.
func (p *upProcess) interrupt(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.exited:
		if p.err != nil {
			t.Fatalf("up exited with an error after SIGINT: %v", p.err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("up did not exit within 60s of SIGINT")
	}
}

// TestStackEndToEnd brings each example up with real Docker, exercises
// client -> api -> Postgres (and the mock, for the mocks example), and verifies
// that an interrupt leaves no processes or containers behind.
func TestStackEndToEnd(t *testing.T) {
	for _, e := range []example{basic, mocks} {
		t.Run(e.name, func(t *testing.T) {
			if e.mock {
				requireEngine(t)
			}
			up := startUp(t, e)

			body, err := pollURL(checkURL, up.exited, 180*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				DB       string `json:"db"`
				Greeting *struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"greeting"`
			}
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("response is not JSON: %v\n%s", err, body)
			}
			if got.DB != "ok" {
				t.Fatalf("database not reached: %s", body)
			}
			switch {
			case e.mock && (got.Greeting == nil || got.Greeting.Name != "demo" || got.Greeting.ID == ""):
				t.Fatalf("mock not reached: %s", body)
			case !e.mock && got.Greeting != nil:
				t.Fatalf("greeting without a mock: %s", body)
			}

			up.interrupt(t)
			assertNothingLeft(t, e)
		})
	}
}

// TestStackGrows brings up only the API, then starts the client from a second
// `proteus up` and checks the chain works and that an interrupt of the first
// process still cleans everything up.
func TestStackGrows(t *testing.T) {
	up := startUp(t, basic, "api")

	if _, err := pollURL(helloURL, up.exited, 180*time.Second); err != nil {
		t.Fatal(err)
	}
	if resp, err := http.Get(checkURL); err == nil {
		resp.Body.Close()
		t.Fatalf("client answered before it was started (status %d)", resp.StatusCode)
	}

	more, err := basic.proteus("up", "client", "--no-tui", "--no-color").CombinedOutput()
	if err != nil {
		t.Fatalf("second up: %v\n%s", err, more)
	}
	if got := strings.TrimSpace(string(more)); got != "started client" {
		t.Fatalf("second up printed %q, want %q", got, "started client")
	}

	body, err := pollURL(checkURL, up.exited, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte(`"db":"ok"`)) {
		t.Fatalf("unexpected chain body: %s", body)
	}

	up.interrupt(t)
	assertNothingLeft(t, basic)
}

// TestStackDetached starts the basic stack with `up -d`, which must return
// once it is ready, checks the chain and `status`, and stops it with `down`.
func TestStackDetached(t *testing.T) {
	t.Cleanup(func() {
		if out, err := basic.proteus("down").CombinedOutput(); err != nil {
			t.Errorf("down: %v\n%s", err, out)
		}
		assertNothingLeft(t, basic)
		assertNoSupervisor(t, basic.stackFile())
	})
	upLog := filepath.Join(root, "examples", "basic", ".proteus", "basic", "logs", "up.log")
	var offset int64
	if info, err := os.Stat(upLog); err == nil {
		offset = info.Size()
	}
	t.Cleanup(func() {
		if t.Failed() {
			if log, err := os.ReadFile(upLog); err == nil && int64(len(log)) >= offset {
				t.Logf("up.log (this run):\n%s", log[offset:])
			}
		}
	})

	var upOut bytes.Buffer
	up := basic.proteus("up", "-d")
	up.Stdout, up.Stderr = &upOut, &upOut
	if err := up.Start(); err != nil {
		t.Fatal(err)
	}
	upDone := make(chan error, 1)
	go func() { upDone <- up.Wait() }()
	select {
	case err := <-upDone:
		if err != nil {
			t.Fatalf("up -d: %v\n%s", err, upOut.String())
		}
	case <-time.After(180 * time.Second):
		up.Process.Kill()
		t.Fatalf("up -d did not return within 180s\n%s", upOut.String())
	}

	if _, err := pollURL(checkURL, nil, 10*time.Second); err != nil {
		t.Fatal(err)
	}

	status, err := basic.proteus("status").Output()
	if err != nil {
		t.Fatalf("status: %v\n%s", err, status)
	}
	for _, want := range []string{"api", "client", "postgres"} {
		if !readyRow(string(status), want) {
			t.Errorf("status does not show %s ready:\n%s", want, status)
		}
	}

	if out, err := basic.proteus("down").CombinedOutput(); err != nil {
		t.Fatalf("down: %v\n%s", err, out)
	}
	assertNothingLeft(t, basic)
	assertNoSupervisor(t, basic.stackFile())
}

// assertNoSupervisor fails the test when a detached supervisor of stackFile
// is still running.
func assertNoSupervisor(t *testing.T, stackFile string) {
	t.Helper()
	out, err := exec.Command("pgrep", "-fl", "up --supervise .*--stack "+stackFile).Output()
	var exit *exec.ExitError
	switch {
	case err == nil:
		t.Errorf("supervisor left running:\n%s", out)
	case !errors.As(err, &exit) || exit.ExitCode() != 1:
		t.Errorf("pgrep: %v", err)
	}
}

// readyRow reports whether the status table has a row for name whose state
// is ready, or running and healthy for a container.
func readyRow(table, name string) bool {
	for _, line := range strings.Split(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[0] == name {
			return fields[2] == "ready" || strings.Contains(line, "running (healthy)")
		}
	}
	return false
}

// assertNothingLeft fails the test when the example left containers behind
// or any of its ports still accepts connections.
func assertNothingLeft(t *testing.T, e example) {
	t.Helper()
	ps, err := exec.Command("docker", "compose", "-p", "proteus-"+e.name, "ps", "-a", "-q").Output()
	if err != nil {
		t.Fatalf("docker compose ps: %v", err)
	}
	if len(bytes.TrimSpace(ps)) != 0 {
		t.Errorf("containers left behind:\n%s", ps)
	}
	for _, port := range e.ports() {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
		if err == nil {
			conn.Close()
			t.Errorf("port %d still accepts connections", port)
		}
	}
}

// pollURL waits for url to answer 200 and returns its body, giving up early
// when `up` exits, since the stack can then never come up.
func pollURL(url string, exited <-chan struct{}, timeout time.Duration) ([]byte, error) {
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 5 * time.Second}
	var last string
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			return nil, fmt.Errorf("up exited before the stack was ready")
		default:
		}
		resp, err := client.Get(url)
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return body, nil
			}
			last = fmt.Sprintf("status %d: %s", resp.StatusCode, body)
		} else {
			last = err.Error()
		}
		time.Sleep(time.Second)
	}
	return nil, fmt.Errorf("stack not ready after %s; last result: %s", timeout, last)
}

// TestSetupStepsEndToEnd checks the basic example's setup steps: migrate has
// no inputs, so it runs on every start once Postgres is healthy; build is
// fingerprinted, so a second up skips it.
func TestSetupStepsEndToEnd(t *testing.T) {
	if out, err := basic.proteus("down", "--volumes").CombinedOutput(); err != nil {
		t.Fatalf("down --volumes: %v\n%s", err, out)
	}
	for i, wantSkip := range []bool{false, true} {
		up := startUp(t, basic, "api")
		if _, err := pollURL(helloURL, up.exited, 180*time.Second); err != nil {
			t.Fatal(err)
		}
		up.interrupt(t)
		logs := up.logs.String()
		if !strings.Contains(logs, "setup:migrate | migrated") {
			t.Fatalf("run %d: migrate did not reach Postgres:\n%s", i+1, logs)
		}
		if skipped := strings.Contains(logs, "setup: build (unchanged)"); skipped != wantSkip {
			t.Fatalf("run %d: build skipped = %v, want %v:\n%s", i+1, skipped, wantSkip, logs)
		}
		assertNothingLeft(t, basic)
	}
}
