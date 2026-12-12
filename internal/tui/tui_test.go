//go:build unix

package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/charmbracelet/x/exp/teatest/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oneroar/proteus/internal/session"
)

// fakeController records calls and answers with canned results.
type fakeController struct {
	mu      sync.Mutex
	snap    session.Snapshot
	calls   []string
	results []session.StartResult
	err     error
}

func (f *fakeController) Status() session.Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snap
}

func (f *fakeController) Start(_ context.Context, names []string, _ bool) ([]session.StartResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "start "+strings.Join(names, ","))
	return f.results, f.err
}

func (f *fakeController) Stop(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "stop "+name)
	return f.err
}

func (f *fakeController) Restart(_ context.Context, name string, forceSetup bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := "restart "
	if forceSetup {
		call = "restart+setup "
	}
	f.calls = append(f.calls, call+name)
	return f.err
}

func (f *fakeController) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// acme is a stack with every kind of row; the Snapshot lists infra before
// services to show the model orders rows itself.
func acme() session.Snapshot {
	return session.Snapshot{Stack: "acme", Profile: "default", Components: []session.Component{
		{Name: "postgres", Kind: "infra", State: "healthy", Port: 5432},
		{Name: "backend", Kind: "service", State: "ready", Port: 8000, PID: 4242},
		{Name: "web", Kind: "service", State: "absent", Port: 8080},
		{Name: "proteus", Kind: "mock", State: "healthy", Port: 8090},
	}}
}

func keyPress(k string) tea.KeyPressMsg {
	switch k {
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "pgup":
		return tea.KeyPressMsg{Code: tea.KeyPgUp}
	case "pgdown":
		return tea.KeyPressMsg{Code: tea.KeyPgDown}
	case "end":
		return tea.KeyPressMsg{Code: tea.KeyEnd}
	case "ctrl+c":
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	}
	r := []rune(k)[0]
	return tea.KeyPressMsg{Code: r, Text: k}
}

func newModel(t *testing.T, ctl *fakeController, w, h int) Model {
	t.Helper()
	return update(t, New("acme", ctl), tea.WindowSizeMsg{Width: w, Height: h})
}

// update feeds msgs to m in order, discarding the commands.
func update(t *testing.T, m Model, msgs ...tea.Msg) Model {
	t.Helper()
	for _, msg := range msgs {
		m, _ = step(t, m, msg)
	}
	return m
}

func step(t *testing.T, m Model, msg tea.Msg) (Model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(msg)
	nm, ok := next.(Model)
	require.True(t, ok, "Update returned %T", next)
	return nm, cmd
}

// press sends a key and runs the command it returns, feeding the result back,
// as the program would.
func press(t *testing.T, m Model, k string) Model {
	t.Helper()
	m, cmd := step(t, m, keyPress(k))
	if cmd != nil {
		m = update(t, m, cmd())
	}
	return m
}

func content(m Model) string { return ansi.Strip(m.View().Content) }

func rowLine(t *testing.T, m Model, name string) string {
	t.Helper()
	for line := range strings.SplitSeq(content(m), "\n") {
		if strings.Contains(line, " "+name+" ") {
			return line
		}
	}
	t.Fatalf("no row for %s in:\n%s", name, content(m))
	return ""
}

func logLines(component string, from, to int) []tea.Msg {
	msgs := make([]tea.Msg, 0, to-from)
	for i := from; i < to; i++ {
		msgs = append(msgs, LogLine{Component: component, Line: fmt.Sprintf("line %d", i)})
	}
	return msgs
}

func TestRowsOrderServicesThenInfraThenProteus(t *testing.T) {
	m := newModel(t, &fakeController{snap: acme()}, 120, 30)
	var names []string
	for _, c := range m.rows {
		names = append(names, c.Name)
	}
	assert.Equal(t, []string{"backend", "web", "postgres", "proteus"}, names)
}

func TestUpdateKeysCallController(t *testing.T) {
	tests := []struct {
		name   string
		keys   []string
		call   string
		notice string
	}{
		{"start web", []string{"down", "s"}, "start web", "started web; backend started as a dependency of web"},
		{"stop backend", []string{"x"}, "stop backend", "backend stopped"},
		{"restart web with k/j", []string{"j", "j", "k", "r"}, "restart web", "web restarted"},
		{"restart backend with setup", []string{"R"}, "restart+setup backend", "backend restarted with setup"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctl := &fakeController{snap: acme(), results: []session.StartResult{
				{Service: "web", Outcome: "started"},
				{Service: "backend", Outcome: "started as a dependency of web"},
			}}
			m := newModel(t, ctl, 120, 30)
			for _, k := range tt.keys {
				m = press(t, m, k)
			}
			assert.Equal(t, []string{tt.call}, ctl.recorded())
			assert.Equal(t, tt.notice, m.notice)
			assert.Contains(t, content(m), tt.notice)
		})
	}
}

func TestControllerErrorsBecomeNoticesAndLogLines(t *testing.T) {
	ctl := &fakeController{snap: acme(), err: fmt.Errorf("backend is not running")}
	m := newModel(t, ctl, 120, 30)
	m = press(t, m, "x")
	m = press(t, m, "enter")
	assert.Equal(t, "backend is not running", m.notice)
	m = update(t, m, flushMsg{})
	assert.Contains(t, content(m), "! backend is not running")
}

func TestFailedStartOutcomeIsLogged(t *testing.T) {
	ctl := &fakeController{snap: acme(), results: []session.StartResult{{Service: "web", Outcome: "failed: port 8080 in use"}}}
	m := newModel(t, ctl, 120, 30)
	m = press(t, m, "down")
	m = press(t, m, "s")
	m = press(t, m, "enter")
	m = update(t, m, flushMsg{})
	assert.Equal(t, "web failed: port 8080 in use", m.notice)
	assert.Contains(t, content(m), "! web failed: port 8080 in use")
}

func TestInfraRowsAreReadOnly(t *testing.T) {
	for _, row := range []struct {
		downs int
		name  string
	}{{2, "postgres"}, {3, "proteus"}} {
		for _, k := range []string{"s", "x", "r"} {
			ctl := &fakeController{snap: acme()}
			m := newModel(t, ctl, 120, 30)
			for range row.downs {
				m = press(t, m, "down")
			}
			m, cmd := step(t, m, keyPress(k))
			assert.Nil(t, cmd)
			assert.Empty(t, ctl.recorded())
			assert.Equal(t, row.name+" is infrastructure; it runs for the whole stack", m.notice)
		}
	}
}

func TestSelectionStaysInBounds(t *testing.T) {
	m := newModel(t, &fakeController{snap: acme()}, 120, 30)
	m = press(t, m, "up")
	assert.Equal(t, 0, m.selected)
	for range 10 {
		m = press(t, m, "down")
	}
	assert.Equal(t, 3, m.selected)
}

func TestEventsUpdateRows(t *testing.T) {
	m := newModel(t, &fakeController{snap: acme()}, 120, 30)
	assert.Contains(t, rowLine(t, m, "web"), "absent")

	m = update(t, m, SessionEvent{Kind: session.StateChanged, Component: "web", State: "starting"})
	assert.Contains(t, rowLine(t, m, "web"), "◌ web")
	assert.Contains(t, rowLine(t, m, "web"), "starting")

	m = update(t, m, SessionEvent{Kind: session.Notice, Message: "web: started"})
	assert.Equal(t, "web: started", m.notice)
}

func TestUnknownComponentEventRefetchesStatus(t *testing.T) {
	ctl := &fakeController{snap: acme()}
	m := newModel(t, ctl, 120, 30)
	grown := acme()
	grown.Components = append(grown.Components, session.Component{Name: "redis", Kind: "infra", State: "starting"})
	ctl.snap = grown

	m, cmd := step(t, m, SessionEvent{Kind: session.StateChanged, Component: "redis", State: "starting"})
	require.NotNil(t, cmd)
	m = update(t, m, cmd())
	assert.Contains(t, rowLine(t, m, "redis"), "starting")
}

func TestStatusRefreshKeepsSelectionByName(t *testing.T) {
	ctl := &fakeController{snap: acme()}
	m := newModel(t, ctl, 120, 30)
	m = press(t, m, "down") // web
	grown := acme()
	grown.Components = append([]session.Component{{Name: "api", Kind: "service", State: "ready"}}, grown.Components...)
	m = update(t, m, statusMsg{snap: grown})
	assert.Equal(t, "web", m.rows[m.selected].Name)
}

func TestLogBufferCapAndCoalescing(t *testing.T) {
	t.Run("cap", func(t *testing.T) {
		m := newModel(t, &fakeController{snap: acme()}, 120, 30)
		m = update(t, m, logLines("backend", 0, 6000)...)
		m = update(t, m, flushMsg{})

		backend := m.logs["backend"].items()
		require.Len(t, backend, logCap)
		assert.Equal(t, "line 1000", backend[0].line)
		assert.Equal(t, "line 5999", backend[logCap-1].line)
		assert.Len(t, m.all.items(), logCap)
	})

	t.Run("one viewport update per tick", func(t *testing.T) {
		m := newModel(t, &fakeController{snap: acme()}, 120, 30)
		m = press(t, m, "enter") // backend

		var armed int
		for _, msg := range logLines("backend", 0, 1000) {
			var cmd tea.Cmd
			m, cmd = step(t, m, msg)
			if cmd != nil {
				armed++
			}
		}
		assert.Equal(t, 1, armed, "one flush tick armed for the whole burst")
		assert.Zero(t, m.vp.TotalLineCount(), "nothing reaches the viewport before the tick")

		m, cmd := step(t, m, flushMsg{})
		assert.Nil(t, cmd, "an empty buffer arms no further tick")
		assert.Equal(t, 1000, m.vp.TotalLineCount())
		assert.Contains(t, content(m), "line 999")
	})
}

func TestFollowAndScroll(t *testing.T) {
	m := newModel(t, &fakeController{snap: acme()}, 120, 30)
	m = press(t, m, "enter")
	m = update(t, m, logLines("backend", 0, 200)...)
	m = update(t, m, flushMsg{})
	require.True(t, m.follow)
	require.True(t, m.vp.AtBottom())

	m = press(t, m, "pgup")
	assert.False(t, m.follow)
	offset := m.vp.YOffset()
	m = update(t, m, logLines("backend", 200, 300)...)
	m = update(t, m, flushMsg{})
	assert.Equal(t, offset, m.vp.YOffset(), "a scrolled-up view stays put")
	assert.NotContains(t, content(m), "line 299")

	m = press(t, m, "G")
	assert.True(t, m.follow)
	assert.True(t, m.vp.AtBottom())
	assert.Contains(t, content(m), "line 299")

	m = press(t, m, "pgup")
	m = press(t, m, "end")
	assert.True(t, m.follow)

	m = press(t, m, "pgup")
	m = press(t, m, "pgdown")
	assert.True(t, m.follow, "paging back to the bottom resumes following")
}

func TestAllLogsArePrefixed(t *testing.T) {
	m := newModel(t, &fakeController{snap: acme()}, 120, 30)
	m = press(t, m, "enter")
	m = update(t, m, LogLine{Component: "backend", Line: "GET / 200"}, LogLine{Component: "web", Line: "compiled"}, flushMsg{})
	assert.NotContains(t, content(m), "compiled")

	m = press(t, m, "a")
	assert.Contains(t, content(m), "logs: all")
	assert.Contains(t, content(m), "backend  | GET / 200")
	assert.Contains(t, content(m), "web      | compiled")
}

func TestQuitRequestsTeardown(t *testing.T) {
	for _, k := range []string{"q", "ctrl+c"} {
		t.Run(k, func(t *testing.T) {
			ctl := &fakeController{snap: acme()}
			m := newModel(t, ctl, 120, 30)
			m, cmd := step(t, m, keyPress(k))
			require.NotNil(t, cmd)
			assert.Equal(t, QuitRequested{}, cmd())
			assert.Contains(t, content(m), "stopping…")

			m, cmd = step(t, m, keyPress("s"))
			assert.Nil(t, cmd, "keys other than quit are ignored while stopping")
			assert.Empty(t, ctl.recorded())

			m = update(t, m, Stopping{Component: "backend", State: "stopping"})
			assert.Contains(t, rowLine(t, m, "backend"), "stopping")

			m, cmd = step(t, m, Done{Summary: "stack acme stopped"})
			require.NotNil(t, cmd)
			_, cmd = step(t, m, cmd())
			require.NotNil(t, cmd)
			assert.Equal(t, tea.QuitMsg{}, cmd())
		})
	}
}

func TestDoneAppliesFinalStatus(t *testing.T) {
	ctl := &fakeController{snap: acme()}
	m := newModel(t, ctl, 120, 30)
	m = press(t, m, "q")
	m = update(t, m, Stopping{Component: "backend", State: "stopping"})
	ctl.mu.Lock()
	ctl.snap.Components[1].State = "stopped"
	ctl.mu.Unlock()

	m, cmd := step(t, m, Done{Summary: "stack acme stopped"})
	require.NotNil(t, cmd)
	m, cmd = step(t, m, cmd())
	assert.Contains(t, rowLine(t, m, "backend"), "stopped", "a dropped StateChanged left backend stopping")
	require.NotNil(t, cmd)
	assert.Equal(t, tea.QuitMsg{}, cmd())
}

func TestComponentPaneScrollsToSelection(t *testing.T) {
	snap := session.Snapshot{Stack: "acme"}
	for i := range 20 {
		snap.Components = append(snap.Components, session.Component{Name: fmt.Sprintf("svc%02d", i), Kind: "service", State: "ready"})
	}
	m := newModel(t, &fakeController{snap: snap}, 120, 10)
	assert.Contains(t, content(m), "svc00")
	for range 15 {
		m = press(t, m, "down")
	}
	view := content(m)
	assert.Len(t, strings.Split(view, "\n"), 10)
	assert.Contains(t, view, "› ● svc15")
	assert.NotContains(t, view, "svc00")
	for range 15 {
		m = press(t, m, "up")
	}
	assert.Contains(t, content(m), "› ● svc00")
}

func TestSecondCtrlCWhileStoppingIsForwarded(t *testing.T) {
	m := newModel(t, &fakeController{snap: acme()}, 120, 30)
	m = press(t, m, "q")
	_, cmd := step(t, m, keyPress("ctrl+c"))
	require.NotNil(t, cmd)
	assert.Equal(t, QuitRequested{}, cmd())
}

func TestStopRequestedEntersStoppingWithoutAskingToQuit(t *testing.T) {
	ctl := &fakeController{snap: acme()}
	m := newModel(t, ctl, 120, 30)
	m, cmd := step(t, m, StopRequested{})
	assert.Nil(t, cmd)
	assert.Contains(t, content(m), "stopping…")

	m, cmd = step(t, m, keyPress("q"))
	assert.Nil(t, cmd, "q while stopping does not ask again")
	_, cmd = step(t, m, keyPress("s"))
	assert.Nil(t, cmd)
	assert.Empty(t, ctl.recorded())

	_, cmd = step(t, m, keyPress("ctrl+c"))
	require.NotNil(t, cmd)
	assert.Equal(t, QuitRequested{}, cmd(), "Ctrl-C still asks for a force-kill")
}

func TestStatusIgnoredWhileStopping(t *testing.T) {
	m := newModel(t, &fakeController{snap: acme()}, 120, 30)
	m = press(t, m, "q")
	m = update(t, m, Stopping{Component: "backend", State: "stopped"})
	m, cmd := step(t, m, statusTickMsg{})
	assert.Nil(t, cmd)
	m = update(t, m, statusMsg{snap: acme()})
	assert.Contains(t, rowLine(t, m, "backend"), "stopped")
}

func TestViewNarrowTerminal(t *testing.T) {
	ctl := &fakeController{snap: acme()}

	m := newModel(t, ctl, 70, 20)
	first := strings.Split(content(m), "\n")[0]
	corner := strings.Index(first, "┐")
	require.GreaterOrEqual(t, corner, 0)
	assert.Equal(t, 28, ansi.StringWidth(first[:corner+len("┐")]), "left pane width")
	assert.Contains(t, first, "logs:")

	m = newModel(t, ctl, 50, 20)
	assert.Contains(t, content(m), "widen the terminal")
	assert.NotContains(t, content(m), "logs:")

	m = update(t, m, logLines("backend", 0, 50)...)
	m = update(t, m, flushMsg{})
	for w := 0; w <= 130; w += 3 {
		for h := 0; h <= 35; h += 2 {
			m = update(t, m, tea.WindowSizeMsg{Width: w, Height: h})
			lines := strings.Split(content(m), "\n")
			assert.LessOrEqual(t, len(lines), max(h, 1), "%dx%d height", w, h)
			for _, line := range lines {
				assert.LessOrEqual(t, ansi.StringWidth(line), w, "%dx%d: %q", w, h, line)
			}
		}
	}
}

func TestStaleStatusIsIgnored(t *testing.T) {
	ctl := &fakeController{snap: acme()}
	m := newModel(t, ctl, 120, 30)
	stale := m.fetchStatus()
	m = update(t, m, SessionEvent{Kind: session.StateChanged, Component: "web", State: "starting"})
	m = update(t, m, stale())
	assert.Contains(t, rowLine(t, m, "web"), "starting", "a snapshot read before the event loses")

	m = update(t, m, m.fetchStatus()())
	assert.Contains(t, rowLine(t, m, "web"), "absent", "a fresh snapshot wins")
}

func TestNarrowRowDropsPIDFirst(t *testing.T) {
	m := newModel(t, &fakeController{snap: acme()}, 120, 30)
	row := m.rowLines(30)[0]
	assert.Contains(t, ansi.Strip(row), "8000")
	assert.NotContains(t, ansi.Strip(row), "4242")
	assert.NotContains(t, ansi.Strip(row), "…")
	assert.Contains(t, ansi.Strip(m.rowLines(34)[0]), "4242")
}

func TestEmptyStack(t *testing.T) {
	ctl := &fakeController{snap: session.Snapshot{Stack: "acme"}}
	m := newModel(t, ctl, 120, 30)
	for _, k := range []string{"down", "up", "s", "enter", "down"} {
		m = press(t, m, k)
		assert.Equal(t, 0, m.selected)
	}
	assert.Empty(t, ctl.recorded())
}

func TestStartWithNothingToStart(t *testing.T) {
	ctl := &fakeController{snap: acme()}
	m := newModel(t, ctl, 120, 30)
	m = press(t, m, "s")
	assert.Equal(t, "nothing to start", m.notice)
}

func TestLogBufferDropsOldestPerComponent(t *testing.T) {
	b := newLogBuffer()
	assert.True(t, b.add("web", "first"), "the first line wakes the program")
	for i := range 6000 {
		assert.False(t, b.add("backend", fmt.Sprintf("line %d", i)))
	}
	batch := b.take()
	require.Len(t, batch, 1+logCap+1)
	assert.Equal(t, "first", batch[0].line)
	assert.Equal(t, "line 1000", batch[1].line)
	assert.Equal(t, logEntry{component: "backend", line: "[proteus: 1000 lines dropped]", seq: batch[logCap].seq}, batch[logCap+1])
	assert.True(t, b.add("web", "again"), "the first line after a take wakes again")
	assert.Len(t, b.take(), 1)

	m := newModel(t, &fakeController{snap: acme()}, 120, 30)
	m = press(t, m, "enter")
	for i := range 6000 {
		b.add("backend", fmt.Sprintf("line %d", i))
	}
	m = update(t, m, logsReady{buf: b}, flushMsg{})
	assert.Contains(t, content(m), "[proteus: 1000 lines dropped]")
}

// TestSinkCoalescesMessages floods a running program through Sink and
// counts the messages it receives: a frame's lines cost one wake-up, not
// one message each.
func TestSinkCoalescesMessages(t *testing.T) {
	var logMsgs atomic.Int64
	count := func(_ tea.Model, msg tea.Msg) tea.Msg {
		switch msg.(type) {
		case logsReady, LogLine:
			logMsgs.Add(1)
		}
		return msg
	}
	tm := teatest.NewTestModel(t, New("acme", &fakeController{snap: acme()}),
		teatest.WithInitialTermSize(120, 30), teatest.WithProgramOptions(tea.WithFilter(count)))
	sink := Sink(tm.GetProgram())
	const lines = 10000
	start := time.Now()
	for i := range lines {
		sink.Line("backend", fmt.Sprintf("line %d", i))
	}
	ticks := time.Since(start)/flushEvery + 2
	tm.Send(flushMsg{})
	require.NoError(t, tm.Quit())
	m := tm.FinalModel(t, teatest.WithFinalTimeout(5*time.Second)).(Model)

	assert.LessOrEqual(t, logMsgs.Load(), int64(ticks), "messages are bounded by flush ticks, not by %d lines", lines)
	backend := m.logs["backend"].items()
	require.Len(t, backend, logCap)
	last := slices.IndexFunc(backend, func(e logEntry) bool { return e.line == fmt.Sprintf("line %d", lines-1) })
	assert.GreaterOrEqual(t, last, logCap-2, "the newest line is kept, followed at most by a drop marker")
}

func TestSinkSendsLogLines(t *testing.T) {
	tm := teatest.NewTestModel(t, New("acme", &fakeController{snap: acme()}), teatest.WithInitialTermSize(120, 30))
	Sink(tm.GetProgram()).Line("backend", "hello from the sink")
	tm.Send(flushMsg{})
	require.NoError(t, tm.Quit())
	m := tm.FinalModel(t, teatest.WithFinalTimeout(5*time.Second)).(Model)
	assert.Equal(t, "hello from the sink", m.logs["backend"].items()[0].line)
}

func TestViewGolden(t *testing.T) {
	backendLogs := []tea.Msg{
		LogLine{Component: "backend", Line: "listening on :8000"},
		LogLine{Component: "postgres", Line: "database system is ready to accept connections"},
		LogLine{Component: "backend", Line: "GET /api/v1/orgs 200"},
		LogLine{Component: "web", Line: "compiled successfully"},
		LogLine{Component: "backend", Line: "GET / 200"},
	}
	// run drives a real program; snap is what Status returns, so the
	// safety-net refresh agrees with the events sent.
	run := func(t *testing.T, snap session.Snapshot, msgs []tea.Msg, quit bool) Model {
		t.Helper()
		tm := teatest.NewTestModel(t, New("acme", &fakeController{snap: snap}), teatest.WithInitialTermSize(120, 30))
		for _, msg := range msgs {
			tm.Send(msg)
		}
		if quit {
			require.NoError(t, tm.Quit())
		}
		return tm.FinalModel(t, teatest.WithFinalTimeout(5*time.Second)).(Model)
	}

	t.Run("ready", func(t *testing.T) {
		msgs := append(slices.Clone(backendLogs), keyPress("enter"), flushMsg{})
		golden.RequireEqual(t, content(run(t, acme(), msgs, true)))
	})
	t.Run("all-logs", func(t *testing.T) {
		snap := acme()
		snap.Components[2].State = "starting"
		msgs := append(slices.Clone(backendLogs),
			SessionEvent{Kind: session.StateChanged, Component: "web", State: "starting"},
			SessionEvent{Kind: session.Notice, Message: "backend references web; restart it to pick up web's URL"},
			keyPress("a"), flushMsg{})
		golden.RequireEqual(t, content(run(t, snap, msgs, true)))
	})
	t.Run("stopping", func(t *testing.T) {
		snap := acme()
		snap.Components[0].State = "stopping"
		snap.Components[1].State, snap.Components[1].PID = "stopped", 0
		msgs := append(slices.Clone(backendLogs), flushMsg{}, keyPress("q"),
			Stopping{Component: "backend", State: "stopped"},
			Stopping{Component: "postgres", State: "stopping"},
			Done{Summary: "stack acme stopped"})
		golden.RequireEqual(t, content(run(t, snap, msgs, false)))
	})
}

func TestSettingUpRow(t *testing.T) {
	m := newModel(t, &fakeController{snap: acme()}, 120, 30)

	m = update(t, m, SessionEvent{Kind: session.StateChanged, Component: "web", State: "setting up"})

	row := rowLine(t, m, "web")
	assert.Contains(t, row, "◌")
	assert.Contains(t, row, "setting up")
}
