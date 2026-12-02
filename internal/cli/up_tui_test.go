package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oneroar/proteus/internal/session"
	"github.com/oneroar/proteus/internal/tui"
)

// flushWait outlasts the UI's log flush tick.
const flushWait = 300 * time.Millisecond

// headless runs `up` in dir through a real tea.Program reading keys from a
// pipe and rendering into a buffer. up is the fake session, given a way to
// press keys. It returns the plain view of the program's final model, sized after
// the fact since a non-terminal output reports no size, with the output and
// the error.
func headless(t *testing.T, dir string, up func(ctx context.Context, d session.Deps, press func(string)) error) (string, string, error) {
	t.Helper()
	t.Cleanup(swap(&interactive, func(io.Reader, io.Writer) bool { return true }))
	var final tea.Model
	t.Cleanup(swap(&runTUI, func(p *tea.Program) error {
		m, err := p.Run()
		final = m
		return err
	}))
	in, keys := io.Pipe()
	t.Cleanup(func() { _ = keys.Close() })
	press := func(k string) {
		_, err := keys.Write([]byte(k))
		require.NoError(t, err)
	}
	t.Cleanup(swap(&upFunc, func(ctx context.Context, _ string, _ session.UpOptions, d session.Deps) error {
		return up(ctx, d, press)
	}))
	t.Chdir(dir)
	var out bytes.Buffer
	root := NewRoot(&out, io.Discard)
	root.SetIn(in)
	root.SetArgs([]string{"up"})
	err := root.Execute()
	if final == nil {
		return "", out.String(), err
	}
	sized, _ := final.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	return ansi.Strip(sized.View().Content), out.String(), err
}

func TestUpTUIRealProgramAttachLogQuitDone(t *testing.T) {
	var mu sync.Mutex
	var order []string
	record := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, s)
	}
	var stopped atomic.Bool
	view, out, err := headless(t, writeDemo(t, demoStack), func(ctx context.Context, d session.Deps, press func(string)) error {
		d.Attach(fakeController{stopped: &stopped})
		record("attach")
		d.Sink.Line("api", "hello from api")
		time.Sleep(flushWait)
		press("q")
		<-ctx.Done()
		record("cancelled")
		stopped.Store(true)
		d.Events <- session.Event{Kind: session.StateChanged, Component: "api", State: "stopped"}
		time.Sleep(flushWait)
		return nil
	})
	record("exit")
	require.NoError(t, err)
	assert.Equal(t, []string{"attach", "cancelled", "exit"}, order)
	assert.Contains(t, view, "hello from api")
	assert.Contains(t, view, "stopping…")
	assert.Regexp(t, `api\s+stopped`, view)
	assert.Contains(t, out, "\x1b[?1049l", "the program left the alternate screen")
	assert.Regexp(t, `\x1b\[\?1049l[\s\S]*stack "demo" stopped\n$`, out, "the summary prints after it")
}

func TestUpTUISignalThenQDoesNotForce(t *testing.T) {
	var forced atomic.Bool
	t.Cleanup(swap(&killStack, func(string) { forced.Store(true) }))
	view, _, err := headless(t, writeDemo(t, demoStack), func(ctx context.Context, d session.Deps, press func(string)) error {
		d.Attach(fakeController{})
		require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGTERM))
		<-ctx.Done()
		time.Sleep(flushWait)
		press("q")
		time.Sleep(flushWait)
		return nil
	})
	require.NoError(t, err)
	assert.False(t, forced.Load(), "q after a signal must not force-kill")
	assert.Contains(t, view, "stopping…")
}

// A panic in the session re-panics only once the program has shut down,
// which restores the terminal.
func TestUpTUIPanicStopsTheProgramFirst(t *testing.T) {
	var exited atomic.Bool
	t.Cleanup(swap(&interactive, func(io.Reader, io.Writer) bool { return true }))
	t.Cleanup(swap(&runTUI, func(p *tea.Program) error {
		_, err := p.Run()
		exited.Store(true)
		return err
	}))
	t.Cleanup(swap(&upFunc, func(context.Context, string, session.UpOptions, session.Deps) error {
		panic("boom")
	}))
	t.Chdir(writeDemo(t, demoStack))
	in, keys := io.Pipe()
	t.Cleanup(func() { _ = keys.Close() })
	root := NewRoot(io.Discard, io.Discard)
	root.SetIn(in)
	root.SetArgs([]string{"up"})
	assert.PanicsWithValue(t, "boom", func() { _ = root.Execute() })
	assert.True(t, exited.Load())
}

func TestStopOnCancelSendsOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	sent := make(chan tea.Msg, 2)
	done := make(chan struct{})
	go func() {
		stopOnCancel(ctx, func(m tea.Msg) { sent <- m })
		close(done)
	}()
	select {
	case <-sent:
		t.Fatal("sent before cancel")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	<-done
	assert.Equal(t, tui.StopRequested{}, <-sent)
	assert.Empty(t, sent)
}

func TestScreenStopRequestedBeforeAttach(t *testing.T) {
	var s tea.Model = newScreen("demo")
	s, cmd := s.Update(tui.StopRequested{})
	assert.Nil(t, cmd)
	_, cmd = press(s, "q")
	assert.Nil(t, cmd, "q after a signal is not a second interrupt")
	s, _ = s.Update(attached{tui.New("demo", fakeController{})})
	s, _ = s.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	assert.Contains(t, s.View().Content, "stopping…")
	_, cmd = press(s, "q")
	assert.Nil(t, cmd)
}

func TestSessionOutputKeepsLastLines(t *testing.T) {
	w := &sessionOutput{send: func(tea.Msg) {}}
	for i := range sessionOutputLines + 5 {
		fmt.Fprintf(w, "line %d\n", i)
	}
	var out bytes.Buffer
	w.printTo(&out)
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	require.Len(t, lines, sessionOutputLines)
	assert.Equal(t, "line 5", lines[0])
	assert.Equal(t, fmt.Sprintf("line %d", sessionOutputLines+4), lines[len(lines)-1])
}
