//go:build unix

// Package tui is the split-screen terminal UI of an interactive `proteus up`:
// the stack's components on the left, their logs on the right and the keys
// and last notice at the bottom. The model only reads and changes the stack
// through a session.Controller, from commands, so Update never blocks.
package tui

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"

	"github.com/oneroar/proteus/internal/runner"
	"github.com/oneroar/proteus/internal/session"
)

// statusEvery is how often the model re-reads Status, as a safety net for
// StateChanged events the session dropped.
const statusEvery = time.Second

// LogLine is one line a component wrote. Sink is the efficient way to feed
// a running program; LogLine suits occasional lines.
type LogLine struct{ Component, Line string }

// SessionEvent is an event the session published.
type SessionEvent session.Event

// Stopping reports teardown progress for one component.
type Stopping struct{ Component, State string }

// Done reports that teardown finished. The model reads Status once more, so
// a StateChanged the session dropped during teardown cannot leave a row
// stale, and quits. The owner prints Summary once the program has left the
// alternate screen.
type Done struct{ Summary string }

// QuitRequested is produced by a command when the user presses q or Ctrl-C.
// The model does not quit: it switches to stopping mode and waits for Done.
// The program's owner intercepts this message (tea.WithFilter) and cancels
// the session; a second QuitRequested, from Ctrl-C during teardown, asks for
// a force-kill.
type QuitRequested struct{}

// StopRequested tells the model the stack is stopping for a reason other
// than its own quit key, such as a signal: it switches to stopping mode
// without asking to quit, so only Ctrl-C can then ask for a force-kill.
type StopRequested struct{}

type (
	// statusMsg is a Snapshot read when the model had applied seq
	// StateChanged events; an older one than the latest event is stale.
	statusMsg struct {
		snap session.Snapshot
		seq  int
	}
	statusTickMsg struct{}
	// finalStatusMsg is the Snapshot read once teardown finished; the model
	// applies it and quits.
	finalStatusMsg struct{ snap session.Snapshot }
	// resultMsg is the outcome of a controller call. failed results are also
	// logged to component's pane.
	resultMsg struct {
		component, notice string
		failed            bool
	}
)

// Model is the UI's state. It is a tea.Model; use New. Copies share their
// log buffers, so only the Model that Update returns is current.
type Model struct {
	stack string
	ctl   session.Controller

	rows     []session.Component
	selected int
	top      int // first row shown in the component pane

	logs       map[string]*ring
	all        *ring
	pending    []logEntry   // from LogLine messages
	sources    []*logBuffer // from Sinks
	flushArmed bool
	logsOf     string // "" for all components
	prefix     int    // name column width of the all-logs view
	vp         viewport.Model
	follow     bool

	notice        string
	events        int // StateChanged events applied
	stopping      bool
	width, height int
}

// New returns the model for stack, showing every component's logs and
// following them. It reads the controller's Status once for the first rows.
func New(stack string, ctl session.Controller) Model {
	m := Model{
		stack:  stack,
		ctl:    ctl,
		logs:   map[string]*ring{},
		all:    &ring{},
		prefix: minPrefix,
		vp:     viewport.New(),
		follow: true,
	}
	return m.setRows(ctl.Status())
}

// Init starts the Status safety-net tick.
func (m Model) Init() tea.Cmd { return statusTick() }

func statusTick() tea.Cmd {
	return tea.Tick(statusEvery, func(time.Time) tea.Msg { return statusTickMsg{} })
}

// Update is pure: controller calls and timers happen in the returned commands.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		return m.resize(msg.Width, msg.Height), nil
	case tea.KeyPressMsg:
		return m.key(msg)
	case LogLine:
		return m.queueLog(logEntry{component: msg.Component, line: msg.Line})
	case logsReady:
		return m.sourceReady(msg.buf)
	case flushMsg:
		m.flushArmed = false
		return m.flush(), nil
	case SessionEvent:
		return m.event(session.Event(msg))
	case Stopping:
		m, _ = m.setState(msg.Component, msg.State)
		return m, nil
	case StopRequested:
		m.stopping = true
		return m, nil
	case Done:
		ctl := m.ctl
		return m, func() tea.Msg { return finalStatusMsg{snap: ctl.Status()} }
	case finalStatusMsg:
		return m.setRows(msg.snap), tea.Quit
	case statusTickMsg:
		if m.stopping {
			return m, nil
		}
		return m, tea.Batch(m.fetchStatus(), statusTick())
	case statusMsg:
		if m.stopping || msg.seq < m.events {
			return m, nil
		}
		return m.setRows(msg.snap), nil
	case resultMsg:
		m.notice = msg.notice
		if msg.failed && msg.component != "" {
			return m.queueLog(logEntry{component: msg.component, line: "! " + msg.notice})
		}
		return m, nil
	}
	return m, nil
}

func (m Model) key(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	if m.stopping {
		if msg.String() == forceQuit {
			return m, requestQuit
		}
		return m, nil
	}
	switch {
	case key.Matches(msg, keys.Quit):
		m.stopping = true
		return m, requestQuit
	case key.Matches(msg, keys.Up):
		m.selected = max(m.selected-1, 0)
		return m.scrollRows(), nil
	case key.Matches(msg, keys.Down):
		m.selected = max(min(m.selected+1, len(m.rows)-1), 0)
		return m.scrollRows(), nil
	case key.Matches(msg, keys.Logs):
		if c, ok := m.current(); ok {
			return m.showLogs(c.Name), nil
		}
	case key.Matches(msg, keys.AllLogs):
		return m.showLogs(""), nil
	case key.Matches(msg, keys.PageUp):
		m.vp.PageUp()
		m.follow = false
	case key.Matches(msg, keys.PageDown):
		m.vp.PageDown()
		m.follow = m.vp.AtBottom()
	case key.Matches(msg, keys.Follow):
		m.follow = true
		m.vp.GotoBottom()
	case key.Matches(msg, keys.Start, keys.Stop, keys.Restart, keys.RestartSetup):
		return m.act(msg)
	}
	return m, nil
}

func requestQuit() tea.Msg { return QuitRequested{} }

// act runs s, x, r or R on the selected service. Infra and mocks run for the
// whole stack, so they refuse.
func (m Model) act(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	c, ok := m.current()
	if !ok {
		return m, nil
	}
	if c.Kind != "service" {
		m.notice = c.Name + " is infrastructure; it runs for the whole stack"
		return m, nil
	}
	ctl, name := m.ctl, c.Name
	switch {
	case key.Matches(msg, keys.Start):
		m.notice = "starting " + name + "…"
		return m, func() tea.Msg {
			res, err := ctl.Start(context.Background(), []string{name}, false)
			if err != nil {
				return resultMsg{component: name, notice: err.Error(), failed: true}
			}
			return startResult(name, res)
		}
	case key.Matches(msg, keys.Stop):
		m.notice = "stopping " + name + "…"
		return m, controllerCall(name, name+" stopped", func() error { return ctl.Stop(context.Background(), name) })
	case key.Matches(msg, keys.RestartSetup):
		m.notice = "restarting " + name + " with setup…"
		return m, controllerCall(name, name+" restarted with setup", func() error { return ctl.Restart(context.Background(), name, true) })
	default:
		m.notice = "restarting " + name + "…"
		return m, controllerCall(name, name+" restarted", func() error { return ctl.Restart(context.Background(), name, false) })
	}
}

func controllerCall(name, success string, call func() error) tea.Cmd {
	return func() tea.Msg {
		if err := call(); err != nil {
			return resultMsg{component: name, notice: err.Error(), failed: true}
		}
		return resultMsg{component: name, notice: success}
	}
}

// startResult joins the per-service outcomes of starting name into one
// notice, for example "started web; backend started as a dependency of web".
func startResult(name string, results []session.StartResult) resultMsg {
	msg := resultMsg{component: name}
	parts := make([]string, 0, len(results))
	for _, r := range results {
		if r.Outcome == "started" {
			parts = append(parts, "started "+r.Service)
			continue
		}
		parts = append(parts, r.Service+" "+r.Outcome)
		if strings.HasPrefix(r.Outcome, "failed") && r.Service == name {
			msg.failed = true
		}
	}
	msg.notice = strings.Join(parts, "; ")
	if len(parts) == 0 {
		msg.notice = "nothing to start"
	}
	return msg
}

func (m Model) fetchStatus() tea.Cmd {
	ctl, seq := m.ctl, m.events
	return func() tea.Msg { return statusMsg{snap: ctl.Status(), seq: seq} }
}

func (m Model) event(e session.Event) (Model, tea.Cmd) {
	switch e.Kind {
	case session.Notice:
		m.notice = e.Message
	case session.StateChanged:
		m.events++
		var known bool
		if m, known = m.setState(e.Component, e.State); !known {
			return m, m.fetchStatus()
		}
	}
	return m, nil
}

// setState sets one row's state, reporting whether the row exists. The PID
// is cleared, since a changed state means the process ended or was replaced;
// the next Status brings the new one.
func (m Model) setState(name, state string) (Model, bool) {
	i := slices.IndexFunc(m.rows, func(c session.Component) bool { return c.Name == name })
	if i < 0 {
		return m, false
	}
	m.rows = slices.Clone(m.rows)
	m.rows[i].State = state
	m.rows[i].PID = 0
	return m, true
}

// kindOrder puts services first, then infra, then the Proteus engine.
var kindOrder = map[string]int{"service": 0, "infra": 1, "mock": 2}

// setRows replaces the rows with snap's components, keeping the selection on
// the same component when it is still there.
func (m Model) setRows(snap session.Snapshot) Model {
	prev, hadPrev := m.current()
	rows := slices.Clone(snap.Components)
	slices.SortStableFunc(rows, func(a, b session.Component) int {
		return cmp.Compare(kindOrder[a.Kind], kindOrder[b.Kind])
	})
	m.rows = rows
	if hadPrev {
		if i := slices.IndexFunc(rows, func(c session.Component) bool { return c.Name == prev.Name }); i >= 0 {
			m.selected = i
		}
	}
	m.selected = max(min(m.selected, len(rows)-1), 0)
	for _, c := range rows {
		m.prefix = max(m.prefix, len(c.Name))
	}
	return m.scrollRows()
}

// scrollRows moves the component pane's first row as little as needed to
// keep the selected row in view, and no further than leaves the pane full.
func (m Model) scrollRows() Model {
	visible := max(m.height-barLines-2, 1)
	m.top = min(m.top, m.selected)
	m.top = max(m.top, m.selected-visible+1)
	m.top = max(min(m.top, len(m.rows)-visible), 0)
	return m
}

func (m Model) current() (session.Component, bool) {
	if m.selected < 0 || m.selected >= len(m.rows) {
		return session.Component{}, false
	}
	return m.rows[m.selected], true
}

// showLogs switches the log pane to one component, or to all for "", and
// follows it.
func (m Model) showLogs(name string) Model {
	m = m.flush()
	m.logsOf = name
	m.follow = true
	return m.refreshLogs()
}

// Sink adapts the UI to runner.Sink. Lines collect in a buffer the model
// empties on its flush tick; only the first line after each flush sends p a
// message, so a flooding component costs one message per frame. That Send
// blocks until p runs; after p exits it is a no-op and lines stay buffered,
// bounded per component.
func Sink(p *tea.Program) runner.Sink { return programSink{p: p, buf: newLogBuffer()} }

type programSink struct {
	p   *tea.Program
	buf *logBuffer
}

func (s programSink) Line(component, line string) {
	if s.buf.add(component, line) {
		s.p.Send(logsReady{buf: s.buf})
	}
}
