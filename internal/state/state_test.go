package state

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/oneroar/proteus/internal/stack"
)

func TestHelperLock(t *testing.T) {
	root := os.Getenv("PROTEUS_TEST_LOCK_ROOT")
	if root == "" {
		t.Skip("helper process only")
	}
	_, err := Dir{Root: root}.Lock()
	if errors.Is(err, ErrLocked) {
		os.Exit(3)
	}
	if err != nil {
		os.Exit(4)
	}
	os.Exit(0)
}

func runHelperLock(t *testing.T, root string) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperLock$")
	cmd.Env = append(os.Environ(), "PROTEUS_TEST_LOCK_ROOT="+root)
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0
}

func TestLockExcludes(t *testing.T) {
	d := Dir{Root: filepath.Join(t.TempDir(), "state")}
	release, err := d.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if code := runHelperLock(t, d.Root); code != 3 {
		t.Fatalf("child exit = %d, want 3 (ErrLocked)", code)
	}
	release()
	if code := runHelperLock(t, d.Root); code != 0 {
		t.Fatalf("child exit after release = %d, want 0", code)
	}
	release2, err := d.Lock()
	if err != nil {
		t.Fatalf("Lock after holders exited: %v", err)
	}
	release2()
}

func TestLockedErrorNamesHolder(t *testing.T) {
	d := Dir{Root: t.TempDir()}
	if err := d.WriteRunning(Running{PID: 4242}); err != nil {
		t.Fatal(err)
	}
	release, err := d.Lock()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	// flock locks belong to the open file description, so a second open in
	// the same process conflicts as well.
	_, err = d.Lock()
	if !errors.Is(err, ErrLocked) || !strings.Contains(err.Error(), "pid 4242") {
		t.Fatalf("err = %v, want ErrLocked naming pid 4242", err)
	}
}

func TestRunningRoundTrip(t *testing.T) {
	d := Dir{Root: filepath.Join(t.TempDir(), "state")}
	if _, ok, err := d.ReadRunning(); err != nil || ok {
		t.Fatalf("absent: ok=%v err=%v", ok, err)
	}
	want := Running{
		PID:      10,
		Args:     []string{"up", "--profile", "dev"},
		External: []string{"web"},
		Procs:    map[string]Proc{"api": {PID: 11, PGID: 11}},
		Started:  time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC),
	}
	if err := d.WriteRunning(want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := d.ReadRunning()
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got.PID != want.PID || got.Procs["api"] != want.Procs["api"] || !got.Started.Equal(want.Started) ||
		strings.Join(got.Args, " ") != strings.Join(want.Args, " ") || strings.Join(got.External, " ") != "web" {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if err := d.ClearRunning(); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := d.ReadRunning(); ok {
		t.Fatal("still present after ClearRunning")
	}
	if err := d.ClearRunning(); err != nil {
		t.Fatalf("clearing twice: %v", err)
	}
}

func TestReadRunningCorrupt(t *testing.T) {
	d := Dir{Root: t.TempDir()}
	if err := os.WriteFile(filepath.Join(d.Root, "running.json"), []byte("{nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.ReadRunning(); err == nil {
		t.Fatal("want error for corrupt record")
	}
}

func TestAlive(t *testing.T) {
	if !Alive(os.Getpid()) {
		t.Error("own pid should be alive")
	}
	if Alive(0) || Alive(-1) {
		t.Error("non-positive pids are never alive")
	}
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if Alive(cmd.Process.Pid) {
		t.Error("reaped process should not be alive")
	}
}

func TestSecretsStable(t *testing.T) {
	d := Dir{Root: filepath.Join(t.TempDir(), "state")}
	specs := map[string]stack.SecretSpec{"jwt": {Generate: "hex32"}}
	first, err := d.Secrets(specs)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(first["jwt"]) {
		t.Fatalf("jwt = %q, want 64 hex chars", first["jwt"])
	}
	second, err := d.Secrets(specs)
	if err != nil || second["jwt"] != first["jwt"] {
		t.Fatalf("second = %v err=%v, want stable value", second, err)
	}
	info, err := os.Stat(filepath.Join(d.Root, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}

	specs["api"] = stack.SecretSpec{Generate: "hex32"}
	third, err := d.Secrets(specs)
	if err != nil {
		t.Fatal(err)
	}
	if third["jwt"] != first["jwt"] || third["api"] == "" || third["api"] == third["jwt"] {
		t.Fatalf("third = %v", third)
	}
	delete(specs, "jwt")
	fourth, err := d.Secrets(specs)
	if err != nil || len(fourth) != 1 || fourth["api"] != third["api"] {
		t.Fatalf("fourth = %v err=%v", fourth, err)
	}
}

func TestSocketPathShort(t *testing.T) {
	if n := len(Dir{Root: strings.Repeat("x", 300)}.Socket()); n >= 104 {
		t.Fatalf("socket path length = %d, want < 104", n)
	}
}

func TestLayout(t *testing.T) {
	d := For(stack.Stack{Name: "acme", Dir: "/w/acme"})
	if d.Root != "/w/acme/.proteus/acme" {
		t.Fatalf("Root = %q", d.Root)
	}
	if d.ComposeFile() != "/w/acme/.proteus/acme/compose.yaml" ||
		d.ProteusConfig() != "/w/acme/.proteus/acme/proteus/proteus.toml" ||
		d.LogDir() != "/w/acme/.proteus/acme/logs" {
		t.Fatalf("layout: %s %s %s", d.ComposeFile(), d.ProteusConfig(), d.LogDir())
	}
}

func TestBootTime(t *testing.T) {
	boot, err := BootTime()
	if err != nil {
		t.Fatal(err)
	}
	if !boot.Before(time.Now()) || boot.Before(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("implausible boot time %v", boot)
	}
}
