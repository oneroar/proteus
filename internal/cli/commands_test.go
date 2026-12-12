package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oneroar/proteus/internal/docker"
	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/schema"
	"github.com/oneroar/proteus/internal/session"
	"github.com/oneroar/proteus/internal/setup"
	"github.com/oneroar/proteus/internal/stack"
	"github.com/oneroar/proteus/internal/state"
	"github.com/oneroar/proteus/internal/tui"
)

// run executes the CLI in dir and returns what it printed and its error.
func run(t *testing.T, dir string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	t.Chdir(dir)
	var out, errOut bytes.Buffer
	root := NewRoot(&out, &errOut)
	root.SetArgs(args)
	err = root.Execute()
	return out.String(), errOut.String(), err
}

const demoStack = `[stack]
name = "demo"

[secrets]
token = { generate = "hex32" }

[infra.postgres]
image = "postgres:17"
port = 5432
url = "postgres://u:p@127.0.0.1:{{port}}/db"

[services.backend]
path = "."
run = "serve --token {{secrets.token}}"
port = 8000
needs = ["postgres"]
env.DATABASE_URL = "{{postgres.url}}"
env.TOKEN = "{{secrets.token}}"
env.QUOTED = "it's"

[services.web]
path = "."
run = "web"
port = 3000
needs = ["backend"]
env.API = "{{backend.url}}"
`

func writeDemo(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, stack.FileName), []byte(body), 0o644))
	return dir
}

func TestCheckOK(t *testing.T) {
	dir := writeDemo(t, demoStack)
	out, _, err := run(t, dir, "check")
	require.NoError(t, err)
	resolved, _ := filepath.EvalSymlinks(dir)
	assert.Equal(t, "ok: "+filepath.Join(resolved, stack.FileName)+"\n", strings.Replace(out, dir, resolved, 1))
}

func TestCheckErrors(t *testing.T) {
	dir := writeDemo(t, "[stack]\nname = \"demo\"\n\n[services.a]\npath = \"nope\"\nrun = \"x\"\nneeds = [\"ghost\"]\n")
	out, errOut, err := run(t, dir, "check")
	var exit exitError
	require.True(t, errors.As(err, &exit))
	assert.Equal(t, 1, exit.code)
	assert.Empty(t, out)
	lines := strings.Split(strings.TrimSpace(errOut), "\n")
	require.Len(t, lines, 2)
	assert.Equal(t, `services.a.needs: unknown component "ghost"`, lines[0])
	assert.Contains(t, lines[1], "services.a.path: directory not found")
}

func TestEnvQuotesValues(t *testing.T) {
	dir := writeDemo(t, demoStack)
	out, _, err := run(t, dir, "env", "backend")
	require.NoError(t, err)
	assert.Contains(t, out, `export QUOTED='it'\''s'`+"\n")
}

func TestEnvDefaultsToExternal(t *testing.T) {
	dir := writeDemo(t, demoStack)
	out, _, err := run(t, dir, "env", "backend")
	require.NoError(t, err)
	assert.Contains(t, out, "export DATABASE_URL='postgres://u:p@127.0.0.1:5432/db'\n")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	assert.True(t, sortedStrings(lines), "lines are sorted by key: %v", lines)

	secrets, err := os.ReadFile(filepath.Join(dir, ".proteus.env"))
	require.NoError(t, err)
	assert.Contains(t, string(secrets), "token=")
}

func TestEnvRunsSecretCommandOnce(t *testing.T) {
	dir := writeDemo(t, `[stack]
name = "demo"

[secrets]
tok = { command = "echo run >> runs; echo tok-value" }

[services.api]
path = "."
run = "serve"
env.TOKEN = "{{secrets.tok}}"
`)

	first, _, err := run(t, dir, "env", "api")
	require.NoError(t, err)
	second, _, err := run(t, dir, "env", "api")
	require.NoError(t, err)

	assert.Equal(t, "export TOKEN='tok-value'\n", first)
	assert.Equal(t, first, second)
	runs, err := os.ReadFile(filepath.Join(dir, "runs"))
	require.NoError(t, err)
	assert.Equal(t, "run\n", string(runs))
}

func sortedStrings(s []string) bool {
	for i := 1; i < len(s); i++ {
		if s[i-1] > s[i] {
			return false
		}
	}
	return true
}

func TestEnvUnknownService(t *testing.T) {
	_, _, err := run(t, writeDemo(t, demoStack), "env", "ghost")
	assert.EqualError(t, err, `unknown service "ghost"`)
}

func TestPlanMasksSecrets(t *testing.T) {
	dir := writeDemo(t, demoStack)
	out, _, err := run(t, dir, "plan")
	require.NoError(t, err)
	assert.Contains(t, out, "Start order: backend, web\n")
	assert.Contains(t, out, "External: none\n")
	assert.Contains(t, out, "Infra: postgres\n")
	assert.Contains(t, out, "backend: serve --token ***\n")
	assert.Contains(t, out, "  TOKEN=***\n")
	assert.NoFileExists(t, filepath.Join(dir, ".proteus.env"))
}

func TestPlanShowsExternalAndAbsent(t *testing.T) {
	out, _, err := run(t, writeDemo(t, demoStack), "plan", "web", "--external", "backend")
	require.NoError(t, err)
	assert.Contains(t, out, "Start order: web\n")
	assert.Contains(t, out, "External: backend\n")
	assert.NotContains(t, out, "backend: serve")
}

func TestInitWritesStarterAndGitignore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "My Project!")
	require.NoError(t, os.Mkdir(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("node_modules"), 0o644))

	_, _, err := run(t, dir, "init")
	require.NoError(t, err)
	written, err := os.ReadFile(filepath.Join(dir, stack.FileName))
	require.NoError(t, err)
	assert.Contains(t, string(written), `name = "my-project"`)
	ignore, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	require.NoError(t, err)
	assert.Equal(t, "node_modules\n.proteus/\n.proteus.env\n", string(ignore))

	_, errOut, err := run(t, dir, "check")
	require.Error(t, err)
	problems := strings.Split(strings.TrimSpace(errOut), "\n")
	require.Len(t, problems, 1, errOut)
	assert.Contains(t, problems[0], "services.app.path: directory not found")

	_, _, err = run(t, dir, "init")
	require.Error(t, err)
	ignore, _ = os.ReadFile(filepath.Join(dir, ".gitignore"))
	assert.Equal(t, "node_modules\n.proteus/\n.proteus.env\n", string(ignore), "each entry is added once")
}

func TestInitWritesSchemaDirective(t *testing.T) {
	dir := t.TempDir()
	_, _, err := run(t, dir, "init")
	require.NoError(t, err)
	written, err := os.ReadFile(filepath.Join(dir, stack.FileName))
	require.NoError(t, err)
	first, _, _ := strings.Cut(string(written), "\n")
	assert.Equal(t, "#:schema "+schema.URL, first)

	_, errOut, err := run(t, dir, "check")
	require.Error(t, err)
	assert.Contains(t, errOut, "services.app.path: directory not found")
	assert.Len(t, strings.Split(strings.TrimSpace(errOut), "\n"), 1, errOut)
}

func TestAgentGuideCommand(t *testing.T) {
	out, _, err := run(t, t.TempDir(), "agent-guide")
	require.NoError(t, err)
	assert.Equal(t, agentGuide, out)
	assert.Contains(t, out, "proteus check --json")
}

// skillFrontmatter heads skills/proteus-stack/SKILL.md; the guide follows.
const skillFrontmatter = `---
name: proteus-stack
description: Use when asked to set up, write, fix or extend a proteus.stack.toml (a Proteus local stack) for a codebase — drafting services, infra, mocks and their env wiring, then validating with proteus check/plan --json.
---

`

func TestGuideCopiesInSync(t *testing.T) {
	docs, err := os.ReadFile("../../docs/agents.md")
	require.NoError(t, err)
	assert.Equal(t, agentGuide, string(docs), "docs/agents.md differs; run `make guide`")

	skill, err := os.ReadFile("../../skills/proteus-stack/SKILL.md")
	require.NoError(t, err)
	assert.Equal(t, skillFrontmatter+agentGuide, string(skill), "SKILL.md differs; run `make guide`")
}

func TestInitNameFlag(t *testing.T) {
	dir := t.TempDir()
	_, _, err := run(t, dir, "init", "--name", "Acme_Dev")
	require.NoError(t, err)
	written, _ := os.ReadFile(filepath.Join(dir, stack.FileName))
	assert.Contains(t, string(written), `name = "acme_dev"`)
	assert.NoFileExists(t, filepath.Join(dir, ".gitignore"))
}

func TestInitRefusesOverwrite(t *testing.T) {
	dir := writeDemo(t, demoStack)
	_, _, err := run(t, dir, "init")
	assert.EqualError(t, err, "proteus.stack.toml already exists")
	written, _ := os.ReadFile(filepath.Join(dir, stack.FileName))
	assert.Equal(t, demoStack, string(written))
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"My Project!": "my-project", "--a--b--": "a--b", "ok_name-1": "ok_name-1", "!!!": "stack", "_x": "x",
	} {
		assert.Equal(t, want, slug(in), in)
	}
}

func TestUpPassesFlags(t *testing.T) {
	var gotFile string
	var gotOpts session.UpOptions
	var gotDeps session.Deps
	t.Cleanup(swap(&upFunc, func(_ context.Context, file string, o session.UpOptions, d session.Deps) error {
		gotFile, gotOpts, gotDeps = file, o, d
		return nil
	}))
	dir := writeDemo(t, demoStack)
	_, _, err := run(t, dir, "up", "web", "--external", "backend", "--keep-going")
	require.NoError(t, err)
	assert.Equal(t, filepath.Base(gotFile), stack.FileName)
	assert.Equal(t, []string{"web"}, gotOpts.Args)
	assert.Equal(t, []string{"backend"}, gotOpts.External)
	assert.True(t, gotOpts.KeepGoing)
	assert.False(t, gotDeps.Color, "a buffer is not a terminal")
	assert.NotNil(t, gotDeps.Docker)
}

// noTUI fails the test if the UI is run.
func noTUI(t *testing.T) func(*tea.Program) error {
	return func(*tea.Program) error {
		t.Error("the UI ran")
		return nil
	}
}

func TestUpChoosesPlainWhenNotATerminal(t *testing.T) {
	t.Cleanup(swap(&runTUI, noTUI(t)))
	var gotOpts session.UpOptions
	var gotDeps session.Deps
	t.Cleanup(swap(&upFunc, func(_ context.Context, _ string, o session.UpOptions, d session.Deps) error {
		gotOpts, gotDeps = o, d
		return nil
	}))
	_, _, err := run(t, writeDemo(t, demoStack), "up")
	require.NoError(t, err)
	assert.Nil(t, gotDeps.Sink)
	assert.Nil(t, gotDeps.Events)
	assert.False(t, gotOpts.KeepAlive)
}

func TestUpNoTUIFlag(t *testing.T) {
	t.Cleanup(swap(&runTUI, noTUI(t)))
	t.Cleanup(swap(&interactive, func(io.Reader, io.Writer) bool { return true }))
	var gotDeps session.Deps
	t.Cleanup(swap(&upFunc, func(_ context.Context, _ string, _ session.UpOptions, d session.Deps) error {
		gotDeps = d
		return nil
	}))
	_, _, err := run(t, writeDemo(t, demoStack), "up", "--no-tui")
	require.NoError(t, err)
	assert.Nil(t, gotDeps.Sink)
}

func TestUpTUIPassesSinkEventsAndKeepAlive(t *testing.T) {
	t.Cleanup(swap(&interactive, func(io.Reader, io.Writer) bool { return true }))
	ran := false
	t.Cleanup(swap(&runTUI, func(*tea.Program) error {
		ran = true
		return nil
	}))
	var gotOpts session.UpOptions
	var gotDeps session.Deps
	t.Cleanup(swap(&upFunc, func(_ context.Context, _ string, o session.UpOptions, d session.Deps) error {
		gotOpts, gotDeps = o, d
		d.Attach(fakeController{})
		fmt.Fprintln(d.Out, "starting infra: postgres")
		return nil
	}))
	out, _, err := run(t, writeDemo(t, demoStack), "up", "web")
	require.NoError(t, err)
	assert.True(t, ran)
	assert.Equal(t, []string{"web"}, gotOpts.Args)
	assert.True(t, gotOpts.KeepAlive)
	assert.NotNil(t, gotDeps.Sink)
	assert.NotNil(t, gotDeps.Events)
	assert.NotNil(t, gotDeps.Attach)
	assert.NotNil(t, gotDeps.Docker)
	assert.Equal(t, "stack \"demo\" stopped\n", out)
}

func TestUpHonoursStackFlag(t *testing.T) {
	var gotFile string
	t.Cleanup(swap(&upFunc, func(_ context.Context, file string, _ session.UpOptions, _ session.Deps) error {
		gotFile = file
		return nil
	}))
	dir := writeDemo(t, demoStack)
	_, _, err := run(t, t.TempDir(), "up", "--stack", filepath.Join(dir, stack.FileName))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, stack.FileName), gotFile)
}

func TestDownPassesVolumes(t *testing.T) {
	var gotVolumes bool
	t.Cleanup(swap(&downFunc, func(_ context.Context, _ string, volumes bool, _ session.Deps) error {
		gotVolumes = volumes
		return nil
	}))
	_, _, err := run(t, writeDemo(t, demoStack), "down", "--volumes")
	require.NoError(t, err)
	assert.True(t, gotVolumes)
}

func TestStatusNotRunning(t *testing.T) {
	t.Cleanup(swap(&callFunc, func(string, session.Request) (session.Reply, error) {
		return session.Reply{}, errors.New("dial unix: no such file")
	}))
	out, _, err := run(t, writeDemo(t, demoStack), "status")
	require.NoError(t, err)
	assert.Equal(t, "stack \"demo\" is not running\n", out)
}

type fakePS struct {
	containers []docker.Container
	err        error
}

func (f fakePS) PS(context.Context) ([]docker.Container, error) { return f.containers, f.err }

func TestStatusTable(t *testing.T) {
	dir := writeDemo(t, demoStack+"\n[proteus]\nport = 8081\n\n[mocks.resend]\nspec = \"spec.yaml\"\n")
	t.Cleanup(swap(&callFunc, func(_ string, req session.Request) (session.Reply, error) {
		assert.Equal(t, "status", req.Cmd)
		return session.Reply{Services: map[string]string{"backend": "ready", "web": "starting"}}, nil
	}))
	t.Cleanup(swap(&newPS, func(string, string) containerLister {
		return fakePS{containers: []docker.Container{{Service: "postgres", State: "running", Health: "healthy"}}}
	}))
	out, _, err := run(t, dir, "status")
	require.NoError(t, err)
	assert.Equal(t, strings.Join([]string{
		"NAME      KIND     STATE              PORT  PID",
		"backend   service  ready              8000  -",
		"web       service  starting           3000  -",
		"postgres  infra    running (healthy)  5432  -",
		"proteus   mock     absent             8081  -",
		"",
	}, "\n"), out)
}

func TestStatusDockerFailureIsUnknown(t *testing.T) {
	t.Cleanup(swap(&callFunc, func(string, session.Request) (session.Reply, error) {
		return session.Reply{Services: map[string]string{"backend": "ready"}}, nil
	}))
	t.Cleanup(swap(&newPS, func(string, string) containerLister { return fakePS{err: errors.New("boom")} }))
	out, errOut, err := run(t, writeDemo(t, demoStack), "status")
	require.NoError(t, err)
	assert.Contains(t, out, "postgres  infra    unknown")
	assert.Equal(t, "! boom\n", errOut)
}

func TestRestart(t *testing.T) {
	var got session.Request
	t.Cleanup(swap(&callFunc, func(_ string, req session.Request) (session.Reply, error) {
		got = req
		return session.Reply{}, nil
	}))
	dir := writeDemo(t, demoStack)
	_, _, err := run(t, dir, "restart", "web")
	require.NoError(t, err)
	assert.Equal(t, session.Request{Cmd: "restart", Service: "web"}, got)

	callFunc = func(string, session.Request) (session.Reply, error) {
		return session.Reply{Error: "web is not running"}, nil
	}
	_, _, err = run(t, dir, "restart", "web")
	assert.EqualError(t, err, "web is not running")

	callFunc = func(string, session.Request) (session.Reply, error) { return session.Reply{}, errors.New("dial") }
	_, _, err = run(t, dir, "restart", "web")
	assert.EqualError(t, err, `stack "demo" is not running`)
}

func writeLog(t *testing.T, dir, name string, lines ...string) {
	t.Helper()
	logs := filepath.Join(dir, ".proteus", "demo", "logs")
	require.NoError(t, os.MkdirAll(logs, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(logs, name+".log"), []byte(strings.Join(lines, "\n")+"\n"), 0o644))
}

func TestLogsTail(t *testing.T) {
	dir := writeDemo(t, demoStack)
	writeLog(t, dir, "backend", "1", "2", "3", "4", "5")
	out, _, err := run(t, dir, "logs", "backend", "-n", "2")
	require.NoError(t, err)
	assert.Equal(t, "4\n5\n", out)
}

func TestLogsAllPrefixed(t *testing.T) {
	dir := writeDemo(t, demoStack)
	writeLog(t, dir, "backend", "a", "b")
	writeLog(t, dir, "web", "c")
	out, _, err := run(t, dir, "logs", "-n", "1")
	require.NoError(t, err)
	assert.Equal(t, "backend | b\nweb     | c\n", out)
}

func TestLogsMissing(t *testing.T) {
	dir := writeDemo(t, demoStack)
	_, _, err := run(t, dir, "logs", "web")
	assert.EqualError(t, err, `no logs for "web"`)
	_, _, err = run(t, dir, "logs")
	assert.EqualError(t, err, `no logs for "demo"`)
}

func TestFollowLogsPrintsAppendedLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "web.log")
	require.NoError(t, os.WriteFile(path, []byte("old\n"), 0o644))
	ctx, cancel := context.WithCancel(context.Background())
	var out syncBuffer
	done := make(chan error, 1)
	go func() { done <- showLogs(ctx, &out, dir, "demo", []string{"web"}, 10, true) }()

	require.Eventually(t, func() bool { return out.String() == "old\n" }, 5*time.Second, 10*time.Millisecond)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString("new\npart")
	require.NoError(t, err)
	require.Eventually(t, func() bool { return out.String() == "old\nnew\n" }, 5*time.Second, 10*time.Millisecond)
	_, err = f.WriteString("ial\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	require.Eventually(t, func() bool { return out.String() == "old\nnew\npartial\n" }, 5*time.Second, 10*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
}

func TestKillGroups(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, cmd.Start())
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	killGroups(state.Running{Procs: map[string]state.Proc{"x": {PID: cmd.Process.Pid, PGID: cmd.Process.Pid}}})
	select {
	case err := <-exited:
		assert.Error(t, err, "killed by signal")
	case <-time.After(5 * time.Second):
		t.Fatal("process group survived")
	}
}

func TestExecuteExitCode(t *testing.T) {
	assert.Equal(t, "exit status 1", exitError{code: 1}.Error())
}

func swap[T any](target *T, v T) func() {
	old := *target
	*target = v
	return func() { *target = old }
}

func TestEnvPlanMakesServiceExternalWhenStackIsDown(t *testing.T) {
	dir := writeDemo(t, demoStack)
	s, err := stack.Load(filepath.Join(dir, stack.FileName))
	require.NoError(t, err)

	p, err := envPlan(s, state.For(s), "backend")
	require.NoError(t, err)
	assert.Equal(t, plan.External, p.States["backend"], "backend is in the default selection yet external")
	assert.Equal(t, plan.Selected, p.States["web"])
}

func TestEnvPlanKeepsLiveSelection(t *testing.T) {
	dir := writeDemo(t, demoStack)
	s, err := stack.Load(filepath.Join(dir, stack.FileName))
	require.NoError(t, err)
	sd := state.For(s)
	require.NoError(t, sd.WriteRunning(state.Running{PID: os.Getpid(), Args: []string{"backend"}}))
	p, err := envPlan(s, sd, "backend")
	require.NoError(t, err)
	assert.Equal(t, plan.Selected, p.States["backend"], "a service the live run started stays selected")

	require.NoError(t, sd.WriteRunning(state.Running{PID: os.Getpid(), Args: []string{"web"}}))
	p, err = envPlan(s, sd, "backend")
	require.NoError(t, err)
	assert.Equal(t, plan.External, p.States["backend"], "a service the live run lacks is added as external")
}

func TestEnvPlanReadsRecordedServicesAsServices(t *testing.T) {
	dir := writeDemo(t, demoStack)
	s, err := stack.Load(filepath.Join(dir, stack.FileName))
	require.NoError(t, err)
	s.Profiles = map[string][]string{"web": {"backend"}}
	sd := state.For(s)
	require.NoError(t, sd.WriteRunning(state.Running{PID: os.Getpid(), Args: []string{"web"}, ServiceArgs: true}))

	p, err := envPlan(s, sd, "web")
	require.NoError(t, err)
	assert.Equal(t, plan.Selected, p.States["web"], "a recorded service list never names a profile")
	assert.Equal(t, plan.Absent, p.States["backend"])
}

func TestInterruptOnSecondSignalForces(t *testing.T) {
	sigs := make(chan os.Signal, 2)
	forced := make(chan struct{})
	ctx, stop := interruptOn(context.Background(), sigs, func() { close(forced) })
	defer stop()

	sigs <- syscall.SIGINT
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("first signal did not cancel the context")
	}
	select {
	case <-forced:
		t.Fatal("forced on the first signal")
	case <-time.After(50 * time.Millisecond):
	}
	sigs <- syscall.SIGINT
	select {
	case <-forced:
	case <-time.After(5 * time.Second):
		t.Fatal("second signal did not force")
	}
}

func TestInterruptOnStopEndsWatcherWithoutForcing(t *testing.T) {
	sigs := make(chan os.Signal, 2)
	forced := make(chan struct{}, 1)
	_, stop := interruptOn(context.Background(), sigs, func() { forced <- struct{}{} })
	stop()
	stop()
	sigs <- syscall.SIGINT
	sigs <- syscall.SIGINT
	select {
	case <-forced:
		t.Fatal("forced after stop")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestInterruptContextHandlesSIGHUP(t *testing.T) {
	ctx, _, stop := interruptContext(context.Background(), func() { t.Error("forced on the first signal") })
	defer stop()
	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGHUP))
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("SIGHUP did not cancel the context")
	}
}

func TestInterruptCountsAsASignal(t *testing.T) {
	forced := make(chan struct{})
	ctx, interrupt, stop := interruptContext(context.Background(), func() { close(forced) })
	defer stop()
	interrupt()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("interrupt did not cancel the context")
	}
	interrupt()
	select {
	case <-forced:
	case <-time.After(5 * time.Second):
		t.Fatal("a second interrupt did not force")
	}
}

func TestStatusFailedComponentIsAbsent(t *testing.T) {
	t.Cleanup(swap(&callFunc, func(string, session.Request) (session.Reply, error) {
		return session.Reply{Services: map[string]string{"backend": "ready"}, Failed: []string{"postgres"}}, nil
	}))
	t.Cleanup(swap(&newPS, func(string, string) containerLister {
		return fakePS{containers: []docker.Container{{Service: "postgres", State: "exited"}}}
	}))
	out, _, err := run(t, writeDemo(t, demoStack), "status")
	require.NoError(t, err)
	assert.Contains(t, out, "postgres  infra    absent")
}

const profiledStack = demoStack + `
[profiles]
full = ["backend", "web"]
api = ["backend"]
default = "full"
`

func TestPlanShowsDefaultProfileAndAllProfiles(t *testing.T) {
	out, _, err := run(t, writeDemo(t, profiledStack), "plan")
	require.NoError(t, err)
	assert.Contains(t, out, "Profile: full (default)\n")
	assert.Contains(t, out, "Profiles:\n  api   backend\n  full  backend, web  (default)\n")
}

func TestPlanShowsNamedProfile(t *testing.T) {
	out, _, err := run(t, writeDemo(t, profiledStack), "plan", "api")
	require.NoError(t, err)
	assert.Contains(t, out, "Profile: api\n")
	assert.Contains(t, out, "Start order: backend\n")
}

func TestPlanShowsWhenNoProfileIsUsed(t *testing.T) {
	out, _, err := run(t, writeDemo(t, profiledStack), "plan", "web")
	require.NoError(t, err)
	assert.Contains(t, out, "Profile: none (services named on the command line)\n")

	out, _, err = run(t, writeDemo(t, demoStack), "plan")
	require.NoError(t, err)
	assert.Contains(t, out, "Profile: none (every service; no default profile)\n")
	assert.Contains(t, out, "Profiles: none\n")
}

// holdLock takes the run lock of the stack in dir, as a live `up` would.
func holdLock(t *testing.T, dir string) {
	t.Helper()
	s, err := stack.Load(filepath.Join(dir, stack.FileName))
	require.NoError(t, err)
	release, err := state.For(s).Lock()
	require.NoError(t, err)
	t.Cleanup(release)
}

// fakeLiveSession fakes a session answering status and, for start, results.
func fakeLiveSession(t *testing.T, results []session.StartResult, got *session.Request) {
	t.Helper()
	t.Cleanup(swap(&upFunc, func(context.Context, string, session.UpOptions, session.Deps) error {
		t.Fatal("up must not start a second session")
		return nil
	}))
	t.Cleanup(swap(&callFunc, func(_ string, req session.Request) (session.Reply, error) {
		if req.Cmd == "start" {
			*got = req
			return session.Reply{Results: results}, nil
		}
		return session.Reply{Services: map[string]string{"backend": "ready", "web": "absent"}}, nil
	}))
}

func TestUpAgainstRunningStackStarts(t *testing.T) {
	dir := writeDemo(t, demoStack)
	holdLock(t, dir)
	var got session.Request
	fakeLiveSession(t, []session.StartResult{
		{Service: "web", Outcome: "started"},
		{Service: "backend", Outcome: "already running"},
		{Service: "postgres", Outcome: "started as a dependency of backend"},
	}, &got)
	out, _, err := run(t, dir, "up", "web")
	require.NoError(t, err)
	assert.Equal(t, "started web\nbackend was already running\npostgres started as a dependency of backend\n", out)
	assert.Equal(t, session.Request{Cmd: "start", Services: []string{"web"}}, got)
}

func TestUpAgainstRunningStackFailure(t *testing.T) {
	dir := writeDemo(t, demoStack)
	holdLock(t, dir)
	var got session.Request
	fakeLiveSession(t, []session.StartResult{{Service: "web", Outcome: "failed: port 3000 is busy"}}, &got)
	out, errOut, err := run(t, dir, "up", "web")
	assert.Equal(t, exitError{code: 1}, err)
	assert.Equal(t, "failed to start web: port 3000 is busy\n", out)
	assert.Empty(t, errOut)
}

func TestUpAgainstRunningStackSendsDefaultSelection(t *testing.T) {
	dir := writeDemo(t, demoStack)
	holdLock(t, dir)
	var got session.Request
	fakeLiveSession(t, nil, &got)
	_, _, err := run(t, dir, "up")
	require.NoError(t, err)
	assert.Equal(t, []string{"backend", "web"}, got.Services)
}

func TestUpAgainstRunningStackSkipsExternal(t *testing.T) {
	dir := writeDemo(t, demoStack)
	holdLock(t, dir)
	var sent [][]string
	t.Cleanup(swap(&callFunc, func(_ string, req session.Request) (session.Reply, error) {
		if req.Cmd == "start" {
			sent = append(sent, req.Services)
			return session.Reply{Results: []session.StartResult{{Service: "web", Outcome: "started"}}}, nil
		}
		return session.Reply{Services: map[string]string{"backend": "external", "web": "absent"}}, nil
	}))

	out, _, err := run(t, dir, "up")
	require.NoError(t, err)
	assert.Equal(t, "started web\n", out)
	assert.Equal(t, [][]string{{"web"}}, sent, "an external service is the user's to run")

	out, _, err = run(t, dir, "up", "backend")
	require.NoError(t, err)
	assert.Empty(t, out)
	assert.Len(t, sent, 1, "nothing is left to start")
}

func TestUpExternalWithRunningStackErrors(t *testing.T) {
	dir := writeDemo(t, demoStack)
	holdLock(t, dir)
	var got session.Request
	fakeLiveSession(t, nil, &got)
	for _, flag := range []string{"--external=backend", "--keep-going"} {
		_, _, err := run(t, dir, "up", "web", flag)
		assert.EqualError(t, err, `stack "demo" is already up; --external and --keep-going apply at startup`, flag)
	}
}

func TestUpWithLockHeldAndNoSocketReportsAlreadyUp(t *testing.T) {
	dir := writeDemo(t, demoStack)
	holdLock(t, dir)
	t.Cleanup(swap(&callFunc, func(string, session.Request) (session.Reply, error) { return session.Reply{}, errors.New("dial") }))
	var called bool
	t.Cleanup(swap(&upFunc, func(context.Context, string, session.UpOptions, session.Deps) error {
		called = true
		return nil
	}))
	_, _, err := run(t, dir, "up", "web")
	require.NoError(t, err)
	assert.True(t, called, "up reports the lock conflict itself")
}

func TestUpWithDeadSocketStartsFresh(t *testing.T) {
	dir := writeDemo(t, demoStack)
	s, err := stack.Load(filepath.Join(dir, stack.FileName))
	require.NoError(t, err)
	sock := state.For(s).Socket()
	require.NoError(t, os.WriteFile(sock, nil, 0o600))
	t.Cleanup(func() { _ = os.Remove(sock) })
	t.Cleanup(swap(&callFunc, func(string, session.Request) (session.Reply, error) {
		t.Fatal("no live session to call: the lock is free")
		return session.Reply{}, nil
	}))
	var called bool
	t.Cleanup(swap(&upFunc, func(context.Context, string, session.UpOptions, session.Deps) error {
		called = true
		return nil
	}))
	_, _, err = run(t, dir, "up", "web")
	require.NoError(t, err)
	assert.True(t, called)
}

func TestStatusShowsStopped(t *testing.T) {
	t.Cleanup(swap(&callFunc, func(string, session.Request) (session.Reply, error) {
		return session.Reply{Services: map[string]string{"backend": "ready", "web": "stopped"}}, nil
	}))
	t.Cleanup(swap(&newPS, func(string, string) containerLister { return fakePS{} }))
	out, _, err := run(t, writeDemo(t, demoStack), "status")
	require.NoError(t, err)
	assert.Regexp(t, `web\s+service\s+stopped\s+3000`, out)
}

// fakeController runs one service, api, which is ready until stopped is set.
type fakeController struct{ stopped *atomic.Bool }

func (f fakeController) Status() session.Snapshot {
	state := "ready"
	if f.stopped != nil && f.stopped.Load() {
		state = "stopped"
	}
	return session.Snapshot{Stack: "demo", Components: []session.Component{{Name: "api", Kind: "service", State: state}}}
}
func (fakeController) Start(context.Context, []string, bool) ([]session.StartResult, error) {
	return nil, nil
}
func (fakeController) Stop(context.Context, string) error          { return nil }
func (fakeController) Restart(context.Context, string, bool) error { return nil }

func press(s tea.Model, key string) (tea.Model, tea.Cmd) {
	return s.Update(tea.KeyPressMsg{Code: rune(key[0]), Text: key})
}

func TestUpTUIFailureBeforeStartPrintsOutputAndNoSummary(t *testing.T) {
	t.Cleanup(swap(&interactive, func(io.Reader, io.Writer) bool { return true }))
	t.Cleanup(swap(&runTUI, func(*tea.Program) error { return nil }))
	t.Cleanup(swap(&upFunc, func(_ context.Context, _ string, _ session.UpOptions, d session.Deps) error {
		fmt.Fprintln(d.Out, "! a warning")
		return errors.New("boom")
	}))
	out, _, err := run(t, writeDemo(t, demoStack), "up")
	require.EqualError(t, err, "boom")
	assert.Equal(t, "! a warning\n", out)
}

func TestScreenReplaysHeldMessagesOnAttach(t *testing.T) {
	var s tea.Model = newScreen("demo")
	assert.Contains(t, s.View().Content, "starting demo")
	s, _ = s.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	s, _ = s.Update(tui.LogLine{Component: "api", Line: "hello"})
	s, _ = s.Update(attached{tui.New("demo", fakeController{})})
	s, _ = s.Update(tui.LogLine{Component: "api", Line: "world"})
	view := s.View().Content
	assert.Contains(t, view, "api")
	assert.NotContains(t, view, "starting demo")
	assert.Equal(t, 20, strings.Count(view, "\n")+1, "the held WindowSizeMsg was replayed")
}

func TestScreenQuitBeforeAttach(t *testing.T) {
	var s tea.Model = newScreen("demo")
	s, cmd := press(s, "q")
	require.NotNil(t, cmd)
	assert.Equal(t, tui.QuitRequested{}, cmd())
	_, cmd = press(s, "q")
	assert.Nil(t, cmd, "a second q is not a force")
	s, _ = s.Update(attached{tui.New("demo", fakeController{})})
	_, cmd = press(s, "s")
	assert.Nil(t, cmd, "the attached model is stopping and ignores keys")
	_, cmd = s.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	require.NotNil(t, cmd)
	assert.Equal(t, tui.QuitRequested{}, cmd(), "Ctrl-C while stopping asks again")
}

func TestScreenDoneBeforeAttachQuits(t *testing.T) {
	_, cmd := newScreen("demo").Update(tui.Done{})
	require.NotNil(t, cmd)
	assert.Equal(t, tea.QuitMsg{}, cmd())
}

func TestQuitFilterInterrupts(t *testing.T) {
	n := 0
	filter := quitFilter(func() { n++ })
	assert.Nil(t, filter(nil, tui.QuitRequested{}))
	assert.Nil(t, filter(nil, tea.InterruptMsg{}))
	assert.Equal(t, 2, n)
	assert.Equal(t, tui.LogLine{}, filter(nil, tui.LogLine{}))
	assert.Equal(t, 2, n)
}

func TestForwardEventsAsStoppingOnceStopping(t *testing.T) {
	events := make(chan session.Event, 3)
	got := make(chan tea.Msg, 3)
	stopping := false
	events <- session.Event{Kind: session.StateChanged, Component: "api", State: "stopped"}
	go forwardEvents(func(m tea.Msg) { got <- m }, events, func() bool { return stopping })
	assert.Equal(t, tui.SessionEvent{Kind: session.StateChanged, Component: "api", State: "stopped"}, <-got)
	stopping = true
	events <- session.Event{Kind: session.StateChanged, Component: "api", State: "stopping"}
	assert.Equal(t, tui.Stopping{Component: "api", State: "stopping"}, <-got)
	events <- session.Event{Kind: session.Notice, Message: "stopping…"}
	assert.Equal(t, tui.SessionEvent{Kind: session.Notice, Message: "stopping…"}, <-got)
}

func TestSessionOutputSendsWholeLines(t *testing.T) {
	var sent []tea.Msg
	w := &sessionOutput{send: func(m tea.Msg) { sent = append(sent, m) }}
	fmt.Fprint(w, "starting infra: postgres\nlast lines of ")
	fmt.Fprint(w, "api:\n  boom\n")
	assert.Equal(t, []tea.Msg{
		tui.LogLine{Component: "up", Line: "starting infra: postgres"},
		tui.LogLine{Component: "up", Line: "last lines of api:"},
		tui.LogLine{Component: "up", Line: "  boom"},
	}, sent)
	var out bytes.Buffer
	w.printTo(&out)
	assert.Equal(t, "starting infra: postgres\nlast lines of api:\n  boom\n", out.String())
}

// fakeSupervisor replaces the re-exec of `proteus up --supervise`. It records
// the command, runs spawned on it (with the command's stdout, up.log) and
// returns exited, which the test closes to make the child exit.
func fakeSupervisor(t *testing.T, spawned func(c *exec.Cmd)) (got **exec.Cmd, exited chan struct{}) {
	t.Helper()
	exited = make(chan struct{})
	var cmd *exec.Cmd
	t.Cleanup(swap(&detachPoll, time.Millisecond))
	t.Cleanup(swap(&startDetached, func(c *exec.Cmd) (<-chan struct{}, error) {
		cmd = c
		if spawned != nil {
			spawned(c)
		}
		return exited, nil
	}))
	t.Cleanup(swap(&newPS, func(string, string) containerLister {
		return fakePS{containers: []docker.Container{{Service: "postgres", State: "running", Health: "healthy"}}}
	}))
	return &cmd, exited
}

// statusSequence fakes the socket answering each reply in turn, repeating the
// last; a nil reply is a socket that does not answer yet.
func statusSequence(t *testing.T, replies ...map[string]string) {
	t.Helper()
	i := 0
	t.Cleanup(swap(&callFunc, func(_ string, req session.Request) (session.Reply, error) {
		assert.Equal(t, "status", req.Cmd)
		r := replies[min(i, len(replies)-1)]
		i++
		if r == nil {
			return session.Reply{}, errors.New("dial unix: connection refused")
		}
		return session.Reply{Services: r}, nil
	}))
}

func TestUpDetachSpawnsSupervisor(t *testing.T) {
	dir := writeDemo(t, demoStack)
	cmd, _ := fakeSupervisor(t, nil)
	statusSequence(t, map[string]string{"backend": "ready", "web": "absent"})
	_, _, err := run(t, dir, "up", "-d", "backend", "--external", "web", "--keep-going")
	require.NoError(t, err)

	c := *cmd
	require.NotNil(t, c)
	exe, err := os.Executable()
	require.NoError(t, err)
	assert.Equal(t, exe, c.Path)
	assert.Equal(t, []string{"up", "--supervise", "--no-tui", "--no-color"}, c.Args[1:5])
	assert.Subset(t, c.Args, []string{"backend", "--keep-going"})
	assert.Contains(t, strings.Join(c.Args, " "), "--external web")
	assert.Contains(t, strings.Join(c.Args, " "), "--stack "+filepath.Join(dir, stack.FileName))
	require.NotNil(t, c.SysProcAttr)
	assert.True(t, c.SysProcAttr.Setsid)
	assert.Nil(t, c.Stdin, "a nil stdin is the null device")
	assert.Equal(t, os.Environ(), c.Env)
	logFile, ok := c.Stdout.(*os.File)
	require.True(t, ok)
	assert.Equal(t, filepath.Join(dir, ".proteus", "demo", "logs", "up.log"), logFile.Name())
	assert.Same(t, c.Stdout, c.Stderr)
}

func TestUpDetachWaitsForReady(t *testing.T) {
	dir := writeDemo(t, demoStack)
	fakeSupervisor(t, nil)
	statusSequence(t,
		nil,
		map[string]string{"backend": "starting", "web": "starting"},
		map[string]string{"backend": "ready", "web": "starting"},
		map[string]string{"backend": "ready", "web": "ready"},
	)
	out, _, err := run(t, dir, "up", "-d")
	require.NoError(t, err)
	assert.Equal(t, strings.Join([]string{
		"NAME      KIND     STATE              PORT  PID",
		"backend   service  ready              8000  -",
		"web       service  ready              3000  -",
		"postgres  infra    running (healthy)  5432  -",
		"",
	}, "\n"), out)
}

func TestUpDetachReportsFailure(t *testing.T) {
	dir := writeDemo(t, demoStack)
	logs := filepath.Join(dir, ".proteus", "demo", "logs")
	require.NoError(t, os.MkdirAll(logs, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(logs, "up.log"), []byte("an earlier run\n"), 0o644))
	var want []string
	_, exited := fakeSupervisor(t, func(c *exec.Cmd) {
		for i := 1; i <= 30; i++ {
			fmt.Fprintf(c.Stdout, "line %d\n", i)
			if i > 10 {
				want = append(want, fmt.Sprintf("  line %d", i))
			}
		}
	})
	close(exited)
	statusSequence(t, nil)
	out, _, err := run(t, dir, "up", "-d")
	assert.Equal(t, exitError{code: 1}, err)
	assert.Equal(t, "up failed; last lines:\n"+strings.Join(want, "\n")+"\n", out)
}

func TestUpDetachShowsOnlyThisRunsLines(t *testing.T) {
	dir := writeDemo(t, demoStack)
	logs := filepath.Join(dir, ".proteus", "demo", "logs")
	require.NoError(t, os.MkdirAll(logs, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(logs, "up.log"), []byte("an earlier run\n"), 0o644))
	_, exited := fakeSupervisor(t, func(c *exec.Cmd) { fmt.Fprintln(c.Stdout, "port 8000 is busy") })
	close(exited)
	statusSequence(t, nil)
	out, _, err := run(t, dir, "up", "-d")
	assert.Equal(t, exitError{code: 1}, err)
	assert.Equal(t, "up failed; last lines:\n  port 8000 is busy\n", out)
}

func TestUpDetachFailsWhenTheChildExitsAfterAnswering(t *testing.T) {
	dir := writeDemo(t, demoStack)
	_, exited := fakeSupervisor(t, nil)
	calls := 0
	t.Cleanup(swap(&callFunc, func(string, session.Request) (session.Reply, error) {
		if calls++; calls == 2 {
			close(exited)
		}
		return session.Reply{Services: map[string]string{"backend": "starting", "web": "starting"}}, nil
	}))
	out, _, err := run(t, dir, "up", "-d")
	assert.Equal(t, exitError{code: 1}, err)
	assert.Equal(t, "up failed; last lines:\n", out)
}

// A fail-fast startup marks the failed service absent before it tears down,
// so the socket briefly reports nothing starting; that is not success.
func TestUpDetachSelectedAbsentWaitsForTheChild(t *testing.T) {
	dir := writeDemo(t, demoStack)
	_, exited := fakeSupervisor(t, nil)
	calls := 0
	t.Cleanup(swap(&callFunc, func(string, session.Request) (session.Reply, error) {
		if calls++; calls == 3 {
			close(exited)
		}
		return session.Reply{Services: map[string]string{"backend": "ready", "web": "absent"}}, nil
	}))
	_, _, err := run(t, dir, "up", "-d")
	assert.Equal(t, exitError{code: 1}, err)
}

func TestUpDetachKeepGoingAcceptsAbsent(t *testing.T) {
	dir := writeDemo(t, demoStack)
	fakeSupervisor(t, nil)
	statusSequence(t, map[string]string{"backend": "ready", "web": "absent"})
	out, _, err := run(t, dir, "up", "-d", "--keep-going")
	require.NoError(t, err)
	assert.Contains(t, out, "web       service  absent")
}

func TestUpDetachGivesUpAfterTheTimeout(t *testing.T) {
	dir := writeDemo(t, "[stack]\nname = \"demo\"\n\n[services.a]\npath = \".\"\nrun = \"a\"\nready_timeout = \"20ms\"\n\n[services.b]\npath = \".\"\nrun = \"b\"\nready_timeout = \"30ms\"\n")
	fakeSupervisor(t, nil)
	t.Cleanup(swap(&composeAllowance, 0))
	statusSequence(t, map[string]string{"a": "starting", "b": "starting"})
	out, _, err := run(t, dir, "up", "-d")
	require.NoError(t, err)
	assert.Equal(t, "still starting after 50ms; see 'proteus status'\n", out)
}

func TestUpDetachAgainstRunningStack(t *testing.T) {
	dir := writeDemo(t, demoStack)
	holdLock(t, dir)
	var got session.Request
	fakeLiveSession(t, []session.StartResult{{Service: "web", Outcome: "started"}}, &got)
	t.Cleanup(swap(&startDetached, func(*exec.Cmd) (<-chan struct{}, error) {
		t.Fatal("nothing is spawned against a running stack")
		return nil, nil
	}))
	out, _, err := run(t, dir, "up", "-d", "web")
	require.NoError(t, err)
	assert.Equal(t, "started web\n", out)
	assert.Equal(t, session.Request{Cmd: "start", Services: []string{"web"}}, got)
}

func TestSuperviseFlagUsesKeepAliveAndPlain(t *testing.T) {
	t.Cleanup(swap(&runTUI, noTUI(t)))
	t.Cleanup(swap(&interactive, func(io.Reader, io.Writer) bool { return true }))
	var gotOpts session.UpOptions
	var gotDeps session.Deps
	t.Cleanup(swap(&upFunc, func(_ context.Context, _ string, o session.UpOptions, d session.Deps) error {
		gotOpts, gotDeps = o, d
		return nil
	}))
	_, _, err := run(t, writeDemo(t, demoStack), "up", "--supervise", "web")
	require.NoError(t, err)
	assert.True(t, gotOpts.KeepAlive)
	assert.Equal(t, []string{"web"}, gotOpts.Args)
	assert.Nil(t, gotDeps.Sink)
	assert.NotNil(t, gotDeps.Out)
}

func TestSuperviseFlagIsHidden(t *testing.T) {
	out, _, err := run(t, writeDemo(t, demoStack), "up", "--help")
	require.NoError(t, err)
	assert.Contains(t, out, "--detach")
	assert.NotContains(t, out, "--supervise")
}

func TestLogsAllSkipsTheSupervisorLog(t *testing.T) {
	dir := writeDemo(t, demoStack)
	writeLog(t, dir, "backend", "b1")
	writeLog(t, dir, "up", "backend | b1")
	out, _, err := run(t, dir, "logs")
	require.NoError(t, err)
	assert.Equal(t, "b1\n", out)
}

// The supervisor never asks a live session to start services: session.Up's
// own lock decides, so a stack that is already up fails the detached run.
func TestSuperviseSkipsTheLiveSessionCheck(t *testing.T) {
	dir := writeDemo(t, demoStack)
	holdLock(t, dir)
	t.Cleanup(swap(&callFunc, func(string, session.Request) (session.Reply, error) {
		t.Error("the supervisor must not call a live session")
		return session.Reply{Services: map[string]string{"backend": "ready"}}, nil
	}))
	var called bool
	t.Cleanup(swap(&upFunc, func(context.Context, string, session.UpOptions, session.Deps) error {
		called = true
		return nil
	}))
	_, _, err := run(t, dir, "up", "--supervise", "web")
	require.NoError(t, err)
	assert.True(t, called, "session.Up reports the lock conflict itself")
}

func TestStartDetachedSignalsExitAndReaps(t *testing.T) {
	c := exec.Command("/usr/bin/true")
	exited, err := startDetached(c)
	require.NoError(t, err)
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("exited did not close")
	}
	require.NotNil(t, c.ProcessState, "the child was waited for")
	assert.True(t, c.ProcessState.Exited())
	assert.ErrorIs(t, syscall.Kill(c.Process.Pid, 0), syscall.ESRCH, "no zombie remains")
}

func TestSchemaCommand(t *testing.T) {
	out, _, err := run(t, t.TempDir(), "schema")
	require.NoError(t, err)
	assert.Equal(t, string(schema.JSON()), out)
}

func TestCheckJSONOK(t *testing.T) {
	out, errOut, err := run(t, writeDemo(t, demoStack), "check", "--json")
	require.NoError(t, err)
	assert.Empty(t, errOut)
	assert.True(t, strings.HasSuffix(out, "}\n"))
	var v CheckView
	require.NoError(t, json.Unmarshal([]byte(out), &v))
	assert.True(t, v.OK)
	assert.True(t, strings.HasSuffix(v.File, stack.FileName))
	assert.Equal(t, []ProblemView{}, v.Problems)
}

func TestCheckJSONProblems(t *testing.T) {
	dir := writeDemo(t, "[stack]\nname = \"demo\"\n\n[services.a]\npath = \"nope\"\nrun = \"x\"\nneeds = [\"ghost\"]\n")
	out, errOut, err := run(t, dir, "check", "--json")
	var exit exitError
	require.True(t, errors.As(err, &exit))
	assert.Equal(t, 1, exit.code)
	assert.Empty(t, errOut)
	var v CheckView
	require.NoError(t, json.Unmarshal([]byte(out), &v))
	assert.False(t, v.OK)
	require.Len(t, v.Problems, 2)
	assert.Equal(t, ProblemView{Path: "services.a.needs", Message: `unknown component "ghost"`}, v.Problems[0])
	assert.Equal(t, "services.a.path", v.Problems[1].Path)
}

func TestCheckJSONSyntaxError(t *testing.T) {
	out, errOut, err := run(t, writeDemo(t, "[stack\nname ="), "check", "--json")
	var exit exitError
	require.True(t, errors.As(err, &exit))
	assert.Equal(t, 1, exit.code)
	assert.Empty(t, errOut)
	var v CheckView
	require.NoError(t, json.Unmarshal([]byte(out), &v))
	assert.False(t, v.OK)
	require.Len(t, v.Problems, 1)
	assert.Equal(t, "", v.Problems[0].Path)
	assert.NotEmpty(t, v.Problems[0].Message)
}

func TestPlanJSON(t *testing.T) {
	out, _, err := run(t, writeDemo(t, profiledStack), "plan", "--json")
	require.NoError(t, err)
	var v map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &v))
	assert.Equal(t, "full", v["profile"])
	assert.Equal(t, []any{"postgres"}, v["infra"])
	assert.Equal(t, map[string]any{"backend": "selected", "web": "selected"}, v["states"])
	svcs := v["services"].([]any)
	require.Len(t, svcs, 2)
	backend := svcs[0].(map[string]any)
	assert.Equal(t, "backend", backend["name"])
	assert.Equal(t, float64(8000), backend["port"])
	assert.Equal(t, "http://127.0.0.1:8000", backend["url"])
	assert.Contains(t, backend, "ready")
	assert.Contains(t, backend["command"], "serve --token ***")
	env := backend["env"].(map[string]any)
	assert.Equal(t, "***", env["TOKEN"])
	assert.Equal(t, "it's", env["QUOTED"])
}

func TestPlanJSONEmptyCollections(t *testing.T) {
	out, _, err := run(t, writeDemo(t, "[stack]\nname = \"demo\"\n"), "plan", "--json")
	require.NoError(t, err)
	assert.NotContains(t, out, "null")
	for _, want := range []string{`"order": []`, `"states": {}`, `"infra": []`, `"mocks": []`, `"warnings": []`, `"services": []`} {
		assert.Contains(t, out, want)
	}
}

func TestStatusJSONRunning(t *testing.T) {
	dir := writeDemo(t, demoStack)
	t.Cleanup(swap(&callFunc, func(string, session.Request) (session.Reply, error) {
		return session.Reply{Services: map[string]string{"backend": "ready", "web": "starting"}}, nil
	}))
	t.Cleanup(swap(&newPS, func(string, string) containerLister {
		return fakePS{containers: []docker.Container{{Service: "postgres", State: "running", Health: "healthy"}}}
	}))
	out, _, err := run(t, dir, "status", "--json")
	require.NoError(t, err)
	var v StatusView
	require.NoError(t, json.Unmarshal([]byte(out), &v))
	assert.True(t, v.Running)
	assert.Equal(t, "demo", v.Stack)
	assert.Equal(t, []ComponentView{
		{Name: "backend", Kind: "service", State: "ready", Port: new(8000)},
		{Name: "web", Kind: "service", State: "starting", Port: new(3000)},
		{Name: "postgres", Kind: "infra", State: "running (healthy)", Port: new(5432)},
	}, v.Components)
	assert.Contains(t, out, `"pid": null`)
}

func TestStatusJSONNotRunning(t *testing.T) {
	t.Cleanup(swap(&callFunc, func(string, session.Request) (session.Reply, error) {
		return session.Reply{}, errors.New("dial unix: no such file")
	}))
	out, _, err := run(t, writeDemo(t, demoStack), "status", "--json")
	require.NoError(t, err)
	assert.Equal(t, "{\n  \"running\": false,\n  \"stack\": \"demo\"\n}\n", out)
}

func TestTextOutputUnchanged(t *testing.T) {
	out, _, err := run(t, writeDemo(t, demoStack), "plan")
	require.NoError(t, err)
	assert.Equal(t, strings.Join([]string{
		"Profile: none (every service; no default profile)",
		"Profiles: none",
		"Start order: backend, web",
		"External: none",
		"Absent: none",
		"Infra: postgres",
		"Mocks: none",
		"backend: serve --token ***",
		"  DATABASE_URL=postgres://u:p@127.0.0.1:5432/db",
		"  QUOTED=it's",
		"  TOKEN=***",
		"web: web",
		"  API=http://127.0.0.1:8000",
		"",
	}, "\n"), out)
}

const volumelessStack = `[stack]
name = "demo"

[services.api]
path = "."
run = "serve"
needs = ["db"]

[[services.api.setup]]
name = "migrate"
run = "migrate"
inputs = ["migrations/*.sql"]

[infra.db]
image = "postgres:17"
`

func TestCheckPrintsWarnings(t *testing.T) {
	dir := writeDemo(t, volumelessStack)

	out, errOut, err := run(t, dir, "check")

	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, "ok: "))
	assert.Equal(t, `warning: services.api.setup[0].inputs: db has no volumes, so its data is lost on every exit; if "migrate" writes to it, drop its inputs so it runs on every start`+"\n", errOut)
}

func TestCheckJSONWarnings(t *testing.T) {
	dir := writeDemo(t, volumelessStack)

	out, _, err := run(t, dir, "check", "--json")

	require.NoError(t, err)
	var v CheckView
	require.NoError(t, json.Unmarshal([]byte(out), &v))
	assert.True(t, v.OK)
	assert.Equal(t, []ProblemView{{
		Path:    "services.api.setup[0].inputs",
		Message: `db has no volumes, so its data is lost on every exit; if "migrate" writes to it, drop its inputs so it runs on every start`,
	}}, v.Warnings)
}

func TestCheckJSONWarningsAlwaysPresent(t *testing.T) {
	out, _, err := run(t, writeDemo(t, demoStack), "check", "--json")

	require.NoError(t, err)
	assert.Contains(t, out, `"warnings": []`)
}

const manualSecretStack = `[stack]
name = "demo"

[secrets]
pypi = {}
unused = {}
generated = { generate = "hex32" }

[services.api]
path = "."
run = "serve"
env.PYPI = "{{secrets.pypi}}"
env.GEN = "{{secrets.generated}}"
`

func TestCheckWarnsOnUnsetManualSecret(t *testing.T) {
	dir := writeDemo(t, manualSecretStack)

	_, errOut, err := run(t, dir, "check")

	require.NoError(t, err)
	resolved, _ := filepath.EvalSymlinks(dir)
	errOut = strings.Replace(errOut, dir, resolved, 1)
	assert.Equal(t, "warning: secrets.pypi: not set in the shell or "+filepath.Join(resolved, ".proteus.env")+"\n", errOut)
}

func TestCheckQuietWhenManualSecretSet(t *testing.T) {
	dir := writeDemo(t, manualSecretStack)
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".proteus.env"), []byte("pypi=x\n"), 0o600))

	_, errOut, err := run(t, dir, "check")

	require.NoError(t, err)
	assert.Empty(t, errOut)
}

func TestEnvFetchesOnlyTheServicesSecrets(t *testing.T) {
	dir := writeDemo(t, `[stack]
name = "demo"

[secrets]
mine = { command = "echo m" }
theirs = { command = "touch theirs-ran; echo t" }

[services.api]
path = "."
run = "serve"
env.MINE = "{{secrets.mine}}"

[services.other]
path = "."
run = "other"
env.THEIRS = "{{secrets.theirs}}"

[profiles]
api = ["api"]
default = "api"
`)

	out, _, err := run(t, dir, "env", "api")

	require.NoError(t, err)
	assert.Equal(t, "export MINE='m'\n", out)
	assert.NoFileExists(t, filepath.Join(dir, "theirs-ran"))
}

func TestUpSetupFlag(t *testing.T) {
	var gotOpts session.UpOptions
	t.Cleanup(swap(&upFunc, func(_ context.Context, _ string, o session.UpOptions, _ session.Deps) error {
		gotOpts = o
		return nil
	}))

	_, _, err := run(t, writeDemo(t, demoStack), "up", "--setup", "--no-tui")

	require.NoError(t, err)
	assert.True(t, gotOpts.ForceSetup)
}

func TestUpSetupAgainstRunningStack(t *testing.T) {
	dir := writeDemo(t, demoStack)
	holdLock(t, dir)
	var got session.Request
	fakeLiveSession(t, []session.StartResult{{Service: "web", Outcome: "started"}}, &got)

	_, _, err := run(t, dir, "up", "web", "--setup")

	require.NoError(t, err)
	assert.Equal(t, session.Request{Cmd: "start", Services: []string{"web"}, Setup: true}, got)
}

func TestUpDetachPassesSetup(t *testing.T) {
	dir := writeDemo(t, demoStack)
	cmd, _ := fakeSupervisor(t, nil)
	statusSequence(t, map[string]string{"backend": "ready", "web": "ready"})

	_, _, err := run(t, dir, "up", "-d", "--setup")

	require.NoError(t, err)
	assert.Contains(t, (*cmd).Args, "--setup")
}

func TestRestartSetupFlag(t *testing.T) {
	var got session.Request
	t.Cleanup(swap(&callFunc, func(_ string, req session.Request) (session.Reply, error) {
		got = req
		return session.Reply{}, nil
	}))

	_, _, err := run(t, writeDemo(t, demoStack), "restart", "web", "--setup")

	require.NoError(t, err)
	assert.Equal(t, session.Request{Cmd: "restart", Service: "web", Setup: true}, got)
}

const setupPlanStack = `[stack]
name = "demo"

[secrets]
tok = {}

[services.api]
path = "."
run = "serve"
env.MODE = "dev"

[[services.api.setup]]
name = "install"
run = "npm ci"
inputs = ["package-lock.json"]

[[services.api.setup]]
name = "seed"
run = "seed"

[services.web]
path = "."
run = "web"
env.TOKEN = "{{secrets.tok}}"

[[services.web.setup]]
name = "build"
run = "build"
inputs = ["src/*"]
`

func TestPlanShowsSetupSteps(t *testing.T) {
	dir := writeDemo(t, setupPlanStack)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "package-lock.json"), []byte("{}"), 0o644))

	out, _, err := run(t, dir, "plan")

	require.NoError(t, err)
	assert.Contains(t, out, "api: serve\n  MODE=dev\n  setup:\n    install  run (never run)\n    seed     run (no inputs)\n")
	assert.Contains(t, out, "  setup:\n    build  run (secret tok not fetched yet)\n")
}

func TestPlanSkipsUnchangedSetupStep(t *testing.T) {
	dir := writeDemo(t, setupPlanStack)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "package-lock.json"), []byte("{}"), 0o644))
	resolved, _ := filepath.EvalSymlinks(dir)
	step := stack.SetupStep{Name: "install", Run: "npm ci", Inputs: []string{"package-lock.json"}}
	fp, err := setup.Fingerprint(setup.Spec{Dir: resolved, Env: map[string]string{"MODE": "dev"}}, step)
	require.NoError(t, err)
	store := setup.Store{Dir: filepath.Join(dir, ".proteus", "demo", "setup")}
	require.NoError(t, store.Save("api", "install", fp))

	out, _, err := run(t, dir, "plan")

	require.NoError(t, err)
	assert.Contains(t, out, "    install  skip (unchanged)\n")
}

func TestPlanJSONSetupSteps(t *testing.T) {
	dir := writeDemo(t, setupPlanStack)
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".proteus.env"), []byte("tok=x\n"), 0o600))

	out, _, err := run(t, dir, "plan", "--json")

	require.NoError(t, err)
	var v PlanView
	require.NoError(t, json.Unmarshal([]byte(out), &v))
	byName := map[string]PlanServiceView{}
	for _, s := range v.Services {
		byName[s.Name] = s
	}
	assert.Equal(t, []PlanStepView{
		{Name: "install", Run: "npm ci", Inputs: []string{"package-lock.json"}, Action: "run", Reason: "never run"},
		{Name: "seed", Run: "seed", Inputs: []string{}, Action: "run", Reason: "no inputs"},
	}, byName["api"].Setup)
	assert.Equal(t, []PlanStepView{
		{Name: "build", Run: "build", Inputs: []string{"src/*"}, Action: "run", Reason: "never run"},
	}, byName["web"].Setup, "a secret in .proteus.env counts as fetched")
}

func TestPlanJSONSetupAlwaysPresent(t *testing.T) {
	out, _, err := run(t, writeDemo(t, demoStack), "plan", "--json")

	require.NoError(t, err)
	assert.Contains(t, out, `"setup": []`)
}

func TestInitAddsOnlyMissingIgnores(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".proteus/\n"), 0o644))

	_, _, err := run(t, dir, "init")

	require.NoError(t, err)
	ignore, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	require.NoError(t, err)
	assert.Equal(t, ".proteus/\n.proteus.env\n", string(ignore))
}

func TestStartupDoneWaitsForSetup(t *testing.T) {
	p := plan.Plan{States: map[string]plan.State{"api": plan.Selected}}

	done := startupDone(p, false)

	assert.False(t, done(session.Reply{Services: map[string]string{"api": "setting up"}}))
	assert.True(t, done(session.Reply{Services: map[string]string{"api": "ready"}}))
}

func TestAwaitStartupDoesNotCountSetupTime(t *testing.T) {
	t.Cleanup(swap(&detachPoll, 5*time.Millisecond))
	start := time.Now()
	t.Cleanup(swap(&callFunc, func(string, session.Request) (session.Reply, error) {
		if time.Since(start) < 150*time.Millisecond {
			return session.Reply{Services: map[string]string{"api": "setting up"}}, nil
		}
		return session.Reply{Services: map[string]string{"api": "ready"}}, nil
	}))
	p := plan.Plan{States: map[string]plan.State{"api": plan.Selected}}

	_, outcome := awaitStartup(context.Background(), "sock", make(chan struct{}), startupDone(p, false), 50*time.Millisecond)

	assert.Equal(t, startupReady, outcome, "a long setup step must not make up -d report it as slow")
}

func TestCheckWarnsWhenSecretsFileNotIgnored(t *testing.T) {
	dir := writeDemo(t, demoStack)
	require.NoError(t, exec.Command("git", "-C", dir, "init", "-q").Run())
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".proteus.env"), []byte("token=x\n"), 0o600))

	_, errOut, err := run(t, dir, "check")

	require.NoError(t, err)
	assert.Contains(t, errOut, "warning: .proteus.env: holds your secrets but git does not ignore it; add it to .gitignore\n")
}
