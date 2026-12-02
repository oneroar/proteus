//go:build unix

package tui

import (
	"cmp"
	"fmt"
	"slices"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
)

// logCap is how many lines the UI keeps per component and for the
// interleaved view. Log files on disk keep everything.
const logCap = 5000

// flushEvery is how often buffered log lines reach the viewport. Coalescing
// per frame keeps a flooding service from re-rendering the pane per line.
const flushEvery = 50 * time.Millisecond

// minPrefix is the narrowest name column in the all-logs view, as in plain
// mode.
const minPrefix = 8

// logEntry is one line; seq orders a batch taken from a logBuffer.
type logEntry struct {
	component, line string
	seq             uint64
}

// ring keeps the last logCap entries, overwriting the oldest.
type ring struct {
	buf   []logEntry
	start int
}

func (r *ring) push(e logEntry) {
	if len(r.buf) < logCap {
		r.buf = append(r.buf, e)
		return
	}
	r.buf[r.start] = e
	r.start = (r.start + 1) % logCap
}

// items returns the entries oldest first, in a new slice.
func (r *ring) items() []logEntry {
	if r == nil {
		return nil
	}
	out := make([]logEntry, 0, len(r.buf))
	out = append(out, r.buf[r.start:]...)
	return append(out, r.buf[:r.start]...)
}

type flushMsg struct{}

func flushTick() tea.Cmd {
	return tea.Tick(flushEvery, func(time.Time) tea.Msg { return flushMsg{} })
}

// queueLog buffers a line for the next flush.
func (m Model) queueLog(e logEntry) (Model, tea.Cmd) {
	m.pending = append(m.pending, e)
	return m.armFlush()
}

// sourceReady registers a sink buffer holding lines for the next flush.
func (m Model) sourceReady(b *logBuffer) (Model, tea.Cmd) {
	if !slices.Contains(m.sources, b) {
		m.sources = append(slices.Clip(m.sources), b)
	}
	return m.armFlush()
}

// armFlush schedules a flush unless one is due, so an idle UI never ticks.
func (m Model) armFlush() (Model, tea.Cmd) {
	if m.flushArmed {
		return m, nil
	}
	m.flushArmed = true
	return m, flushTick()
}

// logBuffer collects lines from the runner's drain goroutines between
// flushes, so a flood costs the program one wake-up message per frame rather
// than one message per line. Each component keeps at most logCap pending
// lines; older ones are dropped and reported on the next take.
type logBuffer struct {
	mu       sync.Mutex
	seq      uint64
	pending  map[string]*ring
	dropped  map[string]int
	signaled bool
}

func newLogBuffer() *logBuffer {
	return &logBuffer{pending: map[string]*ring{}, dropped: map[string]int{}}
}

// add buffers a line, reporting whether the program must be woken: only the
// first line since the last take wakes it.
func (b *logBuffer) add(component, line string) (wake bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.pending[component]
	if r == nil {
		r = &ring{}
		b.pending[component] = r
	}
	if len(r.buf) == logCap {
		b.dropped[component]++
	}
	b.seq++
	r.push(logEntry{component: component, line: line, seq: b.seq})
	wake, b.signaled = !b.signaled, true
	return wake
}

// take empties the buffer, returning its lines in arrival order, each
// component's drop marker after its lines.
func (b *logBuffer) take() []logEntry {
	b.mu.Lock()
	pending, dropped := b.pending, b.dropped
	b.pending, b.dropped, b.signaled = map[string]*ring{}, map[string]int{}, false
	b.mu.Unlock()

	var out []logEntry
	for name, r := range pending {
		items := r.items()
		out = append(out, items...)
		if n := dropped[name]; n > 0 {
			marker := fmt.Sprintf("[proteus: %d lines dropped]", n)
			out = append(out, logEntry{component: name, line: marker, seq: items[len(items)-1].seq})
		}
	}
	slices.SortStableFunc(out, func(a, b logEntry) int { return cmp.Compare(a.seq, b.seq) })
	return out
}

// logsReady wakes the model to take buf's lines on the next flush.
type logsReady struct{ buf *logBuffer }

// flush moves buffered lines, from LogLine messages and from every sink
// buffer, into the rings and, when any belongs to the view on screen,
// refreshes the viewport once.
func (m Model) flush() Model {
	batch := m.pending
	m.pending = nil
	for _, b := range m.sources {
		batch = append(batch, b.take()...)
	}
	if len(batch) == 0 {
		return m
	}
	visible := false
	for _, e := range batch {
		r := m.logs[e.component]
		if r == nil {
			r = &ring{}
			m.logs[e.component] = r
		}
		r.push(e)
		m.all.push(e)
		m.prefix = max(m.prefix, len(e.component))
		visible = visible || m.logsOf == "" || m.logsOf == e.component
	}
	if visible {
		m = m.refreshLogs()
	}
	return m
}

// refreshLogs loads the selected view's lines into the viewport, keeping the
// bottom in sight while following.
func (m Model) refreshLogs() Model {
	var entries []logEntry
	if m.logsOf == "" {
		entries = m.all.items()
	} else {
		entries = m.logs[m.logsOf].items()
	}
	lines := make([]string, len(entries))
	for i, e := range entries {
		if m.logsOf == "" {
			lines[i] = fmt.Sprintf("%-*s | %s", m.prefix, e.component, e.line)
		} else {
			lines[i] = e.line
		}
	}
	m.vp.SetContentLines(lines)
	if m.follow {
		m.vp.GotoBottom()
	}
	return m
}
