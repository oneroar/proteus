//go:build unix

package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var fakesvc string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fakesvc")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fakesvc = filepath.Join(dir, "fakesvc")
	build := exec.Command("go", "build", "-o", fakesvc, "./testdata/fakesvc")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building fakesvc: %v\n%s", err, out)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// syncBuffer is an io.Writer safe to read while the mux writes to it.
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

// blockingWriter never returns from Write until release is closed.
type blockingWriter struct {
	release chan struct{}
	buf     syncBuffer
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	<-w.release
	return w.buf.Write(p)
}

func fakeCmd(args string) string {
	return "'" + fakesvc + "' " + args
}

func start(t *testing.T, mux *Mux, args string, env ...string) *Proc {
	t.Helper()
	p, err := Start(Spec{Name: "api", Dir: t.TempDir(), Command: fakeCmd(args), Env: env}, mux)
	require.NoError(t, err)
	t.Cleanup(func() { p.Stop(100 * time.Millisecond) })
	return p
}

func waitExit(t *testing.T, p *Proc, within time.Duration) Exit {
	t.Helper()
	select {
	case ex := <-p.Done():
		return ex
	case <-time.After(within):
		t.Fatalf("process did not exit within %s", within)
		return Exit{}
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func accepts(port int) bool {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 100*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func TestStartCapturesOutputAndEnv(t *testing.T) {
	out := &syncBuffer{}
	logDir := filepath.Join(t.TempDir(), "logs")
	p := start(t, NewMux(out, false, logDir), `-print "$FOO"`, "FOO=bar")

	assert.Equal(t, 0, waitExit(t, p, 5*time.Second).Code)
	require.Eventually(t, func() bool { return strings.Contains(out.String(), "api      | bar\n") }, 2*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool {
		data, _ := os.ReadFile(filepath.Join(logDir, "api.log"))
		return string(data) == "bar\n"
	}, 2*time.Second, 10*time.Millisecond)
	assert.Equal(t, p.PID(), p.PGID())
}

func TestExitCodeReported(t *testing.T) {
	p := start(t, NewMux(io.Discard, false, ""), "-exit 3")

	assert.Equal(t, Exit{Code: 3}, waitExit(t, p, 5*time.Second))
	ex, exited := p.Exit()
	assert.True(t, exited)
	assert.Equal(t, Exit{Code: 3}, ex, "Exit is available after Done was drained")
	assert.Equal(t, Exit{Code: 3}, p.Stop(time.Second), "Stop after exit returns the stored Exit")
}

func TestStopTermThenKill(t *testing.T) {
	out := &syncBuffer{}
	p := start(t, NewMux(out, false, ""), "-ignore-term -print started")
	require.Eventually(t, func() bool { return strings.Contains(out.String(), "started") }, 5*time.Second, 10*time.Millisecond)
	_, exited := p.Exit()
	assert.False(t, exited, "no Exit while running")

	began := time.Now()
	ex := p.Stop(200 * time.Millisecond)
	elapsed := time.Since(began)

	assert.GreaterOrEqual(t, elapsed, 200*time.Millisecond, "SIGTERM was ignored, so Stop waits the grace period")
	assert.Less(t, elapsed, time.Second)
	assert.Equal(t, -1, ex.Code)
	assert.ErrorContains(t, ex.Err, "signal")
	assert.ErrorIs(t, syscall.Kill(p.PID(), 0), syscall.ESRCH)
	assert.Equal(t, ex, p.Stop(time.Second), "Stop is idempotent")
}

func TestStopKillsGrandchildren(t *testing.T) {
	for _, tc := range []struct{ name, args string }{
		{"grandchild obeys TERM", "-child -child-port %d"},
		{"grandchild ignores TERM", "-child -child-port %d -child-ignore-term"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := freePort(t)
			p := start(t, NewMux(io.Discard, false, ""), fmt.Sprintf(tc.args, port))
			require.NoError(t, WaitReady(context.Background(), Probe{Port: port}, 5*time.Second))

			p.Stop(time.Second)

			assert.Eventually(t, func() bool { return !accepts(port) }, time.Second, 20*time.Millisecond)
		})
	}
}

func TestStopGivesTheGroupItsGrace(t *testing.T) {
	out := &syncBuffer{}
	port := freePort(t)
	p := start(t, NewMux(out, false, ""), fmt.Sprintf("-child -child-port %d -child-term-delay 200ms", port))
	require.NoError(t, WaitReady(context.Background(), Probe{Port: port}, 5*time.Second))

	began := time.Now()
	p.Stop(time.Second)

	assert.GreaterOrEqual(t, time.Since(began), 200*time.Millisecond, "Stop waits for the grandchild's shutdown")
	assert.Eventually(t, func() bool { return strings.Contains(out.String(), "api      | term handled\n") }, time.Second, 10*time.Millisecond,
		"grandchild finished its TERM handler instead of being killed")
}

func TestStartDoesNotInheritEnvironment(t *testing.T) {
	t.Setenv("PROTEUS_RUNNER_LEAK", "leaked")
	out := &syncBuffer{}
	p := start(t, NewMux(out, false, ""), `-print "[$PROTEUS_RUNNER_LEAK]"`)

	waitExit(t, p, 5*time.Second)
	require.Eventually(t, func() bool { return strings.Contains(out.String(), "api      | []\n") }, 2*time.Second, 10*time.Millisecond)
}

func TestMuxFlushesPartialLine(t *testing.T) {
	out := &syncBuffer{}
	p := start(t, NewMux(out, false, ""), "-partial tail")

	waitExit(t, p, 5*time.Second)
	require.Eventually(t, func() bool { return strings.HasSuffix(out.String(), "api      | tail\n") }, 2*time.Second, 10*time.Millisecond)
}

func TestMuxLongLine(t *testing.T) {
	out := &syncBuffer{}
	p := start(t, NewMux(out, false, ""), "-long 100000")
	waitExit(t, p, 5*time.Second)

	payload := func() string {
		var b strings.Builder
		for _, line := range strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n") {
			b.WriteString(strings.TrimPrefix(line, "api      | "))
		}
		return b.String()
	}
	require.Eventually(t, func() bool { return len(payload()) == 100000 }, 2*time.Second, 10*time.Millisecond)
	assert.Equal(t, strings.Repeat("x", 100000), payload())
	assert.Equal(t, 2, strings.Count(out.String(), "\n"), "split at 64 KiB")
}

func TestMuxSlowWriterDoesNotBlockChild(t *testing.T) {
	out := &blockingWriter{release: make(chan struct{})}
	lines := make([]string, 5000)
	for i := range lines {
		lines[i] = fmt.Sprintf("line-%d", i)
	}
	p := start(t, NewMux(out, false, ""), "-print "+strings.Join(lines, ","))

	assert.Equal(t, 0, waitExit(t, p, 2*time.Second).Code)

	close(out.release)
	require.Eventually(t, func() bool { return strings.Contains(out.buf.String(), " lines dropped]") }, 2*time.Second, 10*time.Millisecond)
}

func TestMuxLogFileKeepsEveryLineUnderBackPressure(t *testing.T) {
	out := &blockingWriter{release: make(chan struct{})}
	logDir := t.TempDir()
	w := NewMux(out, false, logDir).Writer("api", "")
	var want strings.Builder
	for i := range 5000 {
		line := fmt.Sprintf("line-%d\n", i)
		want.WriteString(line)
		_, err := io.WriteString(w, line)
		require.NoError(t, err)
	}

	got, err := os.ReadFile(filepath.Join(logDir, "api.log"))
	require.NoError(t, err)
	assert.Equal(t, 5000, strings.Count(string(got), "\n"), "lines in the log file")
	assert.True(t, string(got) == want.String(), "log file differs from the output written")
	close(out.release)
	require.NoError(t, w.Close())
}

func TestMuxColours(t *testing.T) {
	plain, coloured := &syncBuffer{}, &syncBuffer{}
	NewMux(plain, false, "").Note("api", "hello")
	m := NewMux(coloured, true, "")
	m.Note("api", "one")
	m.Note("api", "two")

	assert.Equal(t, "api      | hello\n", plain.String())
	assert.NotContains(t, plain.String(), "\x1b[")
	lines := strings.Split(strings.TrimSuffix(coloured.String(), "\n"), "\n")
	require.Len(t, lines, 2)
	assert.True(t, strings.HasPrefix(lines[0], "\x1b[3"))
	assert.Equal(t, strings.TrimSuffix(lines[0], "one"), strings.TrimSuffix(lines[1], "two"), "colour is stable per name")
}

func TestMuxPaddingAndTail(t *testing.T) {
	out := &syncBuffer{}
	logDir := t.TempDir()
	m := NewMux(out, false, logDir)
	w := m.Writer("api", "")
	m.Writer("background-worker", "")
	for i := range 205 {
		_, err := fmt.Fprintf(w, "l%d\n", i)
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	m.Note("api", "noted")

	assert.True(t, strings.HasSuffix(out.String(), "l204\napi               | noted\n"), "padded to the longest name")
	tail := m.Tail("api", 3)
	assert.Equal(t, []string{"l202", "l203", "l204"}, tail)
	assert.Len(t, m.Tail("api", 1000), 200)
	assert.Empty(t, m.Tail("api", -1))
	assert.Empty(t, m.Tail("unknown", 3))
	data, err := os.ReadFile(filepath.Join(logDir, "api.log"))
	require.NoError(t, err)
	assert.NotContains(t, string(data), "noted", "notes are not written to the log file")
}

func TestWaitReadyHTTPAndTCP(t *testing.T) {
	t.Run("tcp after delay", func(t *testing.T) {
		port := freePort(t)
		start(t, NewMux(io.Discard, false, ""), fmt.Sprintf("-listen :%d -ready-after 300ms", port))

		assert.NoError(t, WaitReady(context.Background(), Probe{Port: port}, 2*time.Second))
	})
	t.Run("http redirect is ready", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		}))
		defer srv.Close()

		assert.NoError(t, WaitReady(context.Background(), Probe{URL: srv.URL}, 2*time.Second))
	})
	t.Run("http 500 times out", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		err := WaitReady(context.Background(), Probe{URL: srv.URL}, 600*time.Millisecond)
		assert.EqualError(t, err, srv.URL+" not ready after 600ms")
	})
	t.Run("tcp nothing listening", func(t *testing.T) {
		port := freePort(t)
		err := WaitReady(context.Background(), Probe{Port: port}, 300*time.Millisecond)
		assert.EqualError(t, err, fmt.Sprintf("127.0.0.1:%d not ready after 300ms", port))
	})
	t.Run("zero probe", func(t *testing.T) {
		assert.NoError(t, WaitReady(context.Background(), Probe{}, time.Nanosecond))
	})
	t.Run("cancelled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := WaitReady(ctx, Probe{Port: freePort(t)}, time.Minute)
		assert.True(t, errors.Is(err, context.Canceled))
	})
}

func TestCheckPorts(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	busy := ln.Addr().(*net.TCPAddr).Port
	free := freePort(t)

	got := CheckPorts(map[string]int{"api": busy, "web": free})

	require.Len(t, got, 1)
	assert.Equal(t, "api", got[0].Component)
	assert.Equal(t, busy, got[0].Port)
	if _, err := exec.LookPath("lsof"); err == nil {
		assert.Equal(t, os.Getpid(), got[0].PID)
	}
}

func TestCheckPortsSkipsZero(t *testing.T) {
	assert.Empty(t, CheckPorts(map[string]int{"worker": 0}))
}

func TestCheckPortsDetectsWildcardListener(t *testing.T) {
	ln, err := net.Listen("tcp", ":0")
	require.NoError(t, err)
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	got := CheckPorts(map[string]int{"web": port})

	require.Len(t, got, 1)
	assert.Equal(t, "web", got[0].Component)
	assert.Equal(t, port, got[0].Port)
}

func TestKillGroup(t *testing.T) {
	out := &syncBuffer{}
	p := start(t, NewMux(out, false, ""), "-ignore-term -print started")
	require.Eventually(t, func() bool { return strings.Contains(out.String(), "started") }, 5*time.Second, 10*time.Millisecond)

	KillGroup(p.PGID(), 100*time.Millisecond)

	assert.Equal(t, -1, waitExit(t, p, 2*time.Second).Code)
	KillGroup(p.PGID(), 100*time.Millisecond)
}

type recordedLine struct{ component, line string }

type recordingSink struct {
	mu    sync.Mutex
	lines []recordedLine
}

func (s *recordingSink) Line(component, line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines = append(s.lines, recordedLine{component, line})
}

func (s *recordingSink) recorded() []recordedLine {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]recordedLine(nil), s.lines...)
}

func TestCustomSinkReceivesLines(t *testing.T) {
	sink := &recordingSink{}
	logDir := t.TempDir()
	m := NewMuxWithSink(sink, logDir)
	p := start(t, m, "-print a,b")

	assert.Equal(t, 0, waitExit(t, p, 5*time.Second).Code)
	require.Eventually(t, func() bool { return len(sink.recorded()) == 2 }, 2*time.Second, 10*time.Millisecond)
	m.Note("api", "noted")

	assert.Equal(t, []recordedLine{{"api", "a"}, {"api", "b"}, {"api", "noted"}}, sink.recorded())
	data, err := os.ReadFile(filepath.Join(logDir, "api.log"))
	require.NoError(t, err)
	assert.Equal(t, "a\nb\n", string(data))
}

func TestPlainSinkMatchesLegacyOutput(t *testing.T) {
	out := &syncBuffer{}
	m := NewMuxWithSink(PlainSink(out, false), "")
	m.Writer("background-worker", "")
	m.Note("api", "hello")

	assert.Equal(t, "api               | hello\n", out.String())
}

func TestStartPrefixesLines(t *testing.T) {
	sink := &recordingSink{}
	logDir := t.TempDir()
	m := NewMuxWithSink(sink, logDir)
	p, err := Start(Spec{Name: "api", Dir: t.TempDir(), Command: fakeCmd("-print a,b"), Prefix: "setup:install | "}, m)
	require.NoError(t, err)

	assert.Equal(t, 0, waitExit(t, p, 5*time.Second).Code)
	require.Eventually(t, func() bool { return len(sink.recorded()) == 2 }, 2*time.Second, 10*time.Millisecond)

	assert.Equal(t, []recordedLine{{"api", "setup:install | a"}, {"api", "setup:install | b"}}, sink.recorded())
	assert.Equal(t, []string{"setup:install | a", "setup:install | b"}, m.Tail("api", 5))
	data, err := os.ReadFile(filepath.Join(logDir, "api.log"))
	require.NoError(t, err)
	assert.Equal(t, "setup:install | a\nsetup:install | b\n", string(data))
}
