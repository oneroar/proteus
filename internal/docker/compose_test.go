package docker

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fakeExec struct {
	calls  [][]string
	stdout string
	stderr string
	err    error
}

func (f *fakeExec) Run(_ context.Context, stdout, stderr io.Writer, name string, args ...string) error {
	f.calls = append(f.calls, append([]string{name}, args...))
	io.WriteString(stdout, f.stdout)
	io.WriteString(stderr, f.stderr)
	return f.err
}

func TestComposeDownOmitsFileWhenAbsent(t *testing.T) {
	present := filepath.Join(t.TempDir(), "compose.yaml")
	if err := os.WriteFile(present, []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &fakeExec{}
	for _, file := range []string{present, present + ".gone"} {
		if err := (Compose{Project: "acme", File: file, Exec: f}).Down(context.Background(), true); err != nil {
			t.Fatal(err)
		}
	}
	want := [][]string{
		{"docker", "compose", "-p", "acme", "-f", present, "down", "--remove-orphans", "--volumes"},
		{"docker", "compose", "-p", "acme", "down", "--remove-orphans", "--volumes"},
	}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("calls: %v\nwant: %v", f.calls, want)
	}
}

func TestComposeCommands(t *testing.T) {
	ctx := context.Background()
	f := &fakeExec{}
	file := filepath.Join(t.TempDir(), "compose.yaml")
	if err := os.WriteFile(file, []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := Compose{Project: "acme", File: file, Exec: f}

	if err := c.Up(ctx, []string{"postgres", "proteus"}, 60*time.Second, false); err != nil {
		t.Fatal(err)
	}
	if err := c.Up(ctx, []string{"postgres"}, 1500*time.Millisecond, false); err != nil {
		t.Fatal(err)
	}
	if err := c.Up(ctx, []string{"proteus"}, time.Minute, true); err != nil {
		t.Fatal(err)
	}
	if err := c.Up(ctx, nil, time.Minute, false); err != nil {
		t.Fatal(err)
	}
	if err := c.Down(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := c.Down(ctx, true); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"docker compose -p acme -f " + file + " up -d --wait --wait-timeout 60 postgres proteus",
		"docker compose -p acme -f " + file + " up -d --wait --wait-timeout 2 postgres",
		"docker compose -p acme -f " + file + " up -d --wait --wait-timeout 60 --force-recreate proteus",
		"docker compose -p acme -f " + file + " down --remove-orphans",
		"docker compose -p acme -f " + file + " down --remove-orphans --volumes",
	}
	var got []string
	for _, call := range f.calls {
		got = append(got, strings.Join(call, " "))
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestUpFailureIncludesStderr(t *testing.T) {
	f := &fakeExec{err: errors.New("exit status 1"), stderr: "port is already allocated\n"}
	c := Compose{Project: "p", File: "f", Exec: f}
	err := c.Up(context.Background(), []string{"a"}, time.Second, false)
	if err == nil || !strings.Contains(err.Error(), "docker compose up: exit status 1: port is already allocated") {
		t.Fatalf("err = %v", err)
	}
}

func TestAvailableError(t *testing.T) {
	f := &fakeExec{err: errors.New("exit status 1"), stderr: "Cannot connect"}
	err := Compose{Exec: f}.Available(context.Background())
	if err == nil || err.Error() != "Docker is not running (docker info failed): Cannot connect" {
		t.Fatalf("err = %v", err)
	}
	if !errors.Is(err, ErrUnavailable) {
		t.Fatal("want errors.Is ErrUnavailable")
	}
	if got := strings.Join(f.calls[0], " "); got != "docker info" {
		t.Fatalf("call = %q", got)
	}
}

func TestAvailableExplainsMissingBinary(t *testing.T) {
	f := &fakeExec{err: errors.New(`exec: "docker": executable file not found in $PATH`)}
	err := Compose{Exec: f}.Available(context.Background())
	want := `Docker is not running (docker info failed): exec: "docker": executable file not found in $PATH`
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %s", err, want)
	}
}

func TestAvailableOK(t *testing.T) {
	if err := (Compose{Exec: &fakeExec{}}).Available(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPSParsesJSONLines(t *testing.T) {
	out := `{"Service":"postgres","State":"running","Health":"healthy","Publishers":[{"URL":"0.0.0.0","TargetPort":5432,"PublishedPort":5433,"Protocol":"tcp"}]}
{"Service":"proteus","State":"exited","Health":""}
`
	c := Compose{Project: "p", File: "f", Exec: &fakeExec{stdout: out}}
	got, err := c.PS(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Service != "postgres" || got[0].Health != "healthy" ||
		got[0].Publishers[0].PublishedPort != 5433 || got[1].State != "exited" {
		t.Fatalf("got %+v", got)
	}
}

func TestPSParsesArrayAndEmpty(t *testing.T) {
	arr := `[{"Service":"a","State":"running"},{"Service":"b","State":"running"}]`
	got, err := Compose{Exec: &fakeExec{stdout: arr}}.PS(context.Background())
	if err != nil || len(got) != 2 || got[1].Service != "b" {
		t.Fatalf("got %+v err=%v", got, err)
	}
	got, err = Compose{Exec: &fakeExec{stdout: "  \n"}}.PS(context.Background())
	if err != nil || len(got) != 0 {
		t.Fatalf("empty: got %+v err=%v", got, err)
	}
}

func TestLogsCommandQuotes(t *testing.T) {
	c := Compose{Project: "acme", File: "/my dir/it's/compose.yaml"}
	want := `docker compose -p 'acme' -f '/my dir/it'\''s/compose.yaml' logs -f --no-log-prefix --no-color 'postgres'`
	if got := c.LogsCommand("postgres"); got != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}

func TestLogsTail(t *testing.T) {
	f := &fakeExec{stdout: "ready\nbad spec\n"}
	got, err := Compose{Project: "acme", File: "/s/compose.yaml", Exec: f}.Logs(context.Background(), "proteus", 20)
	if err != nil || got != "ready\nbad spec\n" {
		t.Fatalf("got %q err=%v", got, err)
	}
	want := [][]string{{"docker", "compose", "-p", "acme", "-f", "/s/compose.yaml", "logs", "--no-color", "--no-log-prefix", "--tail", "20", "proteus"}}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("calls: %v\nwant: %v", f.calls, want)
	}

	f = &fakeExec{stderr: "no such service", err: errors.New("exit status 1")}
	if _, err := (Compose{Exec: f}).Logs(context.Background(), "x", 20); err == nil || !strings.Contains(err.Error(), "no such service") {
		t.Fatalf("err = %v", err)
	}
}
