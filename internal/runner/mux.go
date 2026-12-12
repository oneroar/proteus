package runner

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// maxLine is the longest line the mux emits; longer lines are split.
	maxLine = 64 * 1024
	// queueLines bounds each Writer's backlog before lines are dropped.
	queueLines = 1024
	// tailLines is how many recent lines Tail keeps per component.
	tailLines = 200
	// minWidth is the narrowest padded name prefix.
	minWidth = 8
)

// palette holds the ANSI foreground colours component names are drawn in.
var palette = [...]int{31, 32, 33, 34, 35, 36}

// Sink receives every whole line, already split and capped, in arrival order
// per component. Lines are delivered from a per-component drain goroutine, so
// Line may be called concurrently for different components and a slow Line
// back-pressures only its own component: once that queue is full, lines are
// dropped from the sink (never from the log file) and reported with a marker.
type Sink interface{ Line(component, line string) }

// widthBinder is implemented by sinks that pad component names to the width
// the mux tracks, which only the mux knows.
type widthBinder interface{ bindWidth(func() int) }

// PlainSink returns a Sink writing "<name padded> | line" to out, each line
// atomically. When color is false no escape codes are written.
func PlainSink(out io.Writer, color bool) Sink {
	return &plainSink{out: out, color: color}
}

type plainSink struct {
	out   io.Writer
	color bool
	width func() int

	mu sync.Mutex
}

func (s *plainSink) bindWidth(width func() int) { s.width = width }

func (s *plainSink) Line(name, line string) {
	width := minWidth
	if s.width != nil {
		width = s.width()
	}
	var b strings.Builder
	padded := fmt.Sprintf("%-*s", width, name)
	if s.color {
		fmt.Fprintf(&b, "\x1b[%dm%s\x1b[0m", colour(name), padded)
	} else {
		b.WriteString(padded)
	}
	b.WriteString(" | ")
	b.WriteString(line)
	b.WriteByte('\n')

	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = io.WriteString(s.out, b.String())
}

// Mux fans the output of many components into one Sink, with a raw
// per-component log file alongside when a log directory is set.
//
// Each Writer queues lines for its own drain goroutine, so a slow sink never
// blocks the process producing the output: once the queue is full, lines are
// dropped from the sink and later reported with a marker line. The log file is
// written as lines arrive and never drops any.
type Mux struct {
	sink   Sink
	logDir string

	mu    sync.Mutex
	width int
	tails map[string]*ring
}

// NewMux returns a Mux writing PlainSink output to out. When color is false no
// escape codes are written; when logDir is empty no log files are written.
func NewMux(out io.Writer, color bool, logDir string) *Mux {
	return NewMuxWithSink(PlainSink(out, color), logDir)
}

// NewMuxWithSink returns a Mux delivering lines to sink.
func NewMuxWithSink(sink Sink, logDir string) *Mux {
	m := &Mux{sink: sink, logDir: logDir, width: minWidth, tails: map[string]*ring{}}
	if b, ok := sink.(widthBinder); ok {
		b.bindWidth(m.nameWidth)
	}
	return m
}

func (m *Mux) nameWidth() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.width
}

// Writer returns the stream for one component. Its output goes to the mux
// delivered to the sink and, raw, to <logDir>/<name>.log, each line preceded
// by prefix ("" for none). Close flushes a trailing partial line and waits
// until everything queued is written.
func (m *Mux) Writer(name, prefix string) io.WriteCloser {
	m.register(name)
	w := &lineWriter{mux: m, name: name, prefix: prefix, lines: make(chan string, queueLines), done: make(chan struct{})}
	if m.logDir != "" {
		f, err := openLog(m.logDir, name)
		if err != nil {
			m.Note(name, fmt.Sprintf("[proteus: log file disabled: %v]", err))
		}
		w.file = f
	}
	go w.drain()
	return w
}

// Tail returns up to the last n lines a component wrote, oldest first.
func (m *Mux) Tail(name string, n int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.tails[name]
	if !ok {
		return nil
	}
	return r.last(n)
}

// Note sends a CLI message attributed to a component to the sink only.
func (m *Mux) Note(name, msg string) {
	m.register(name)
	for _, line := range strings.Split(msg, "\n") {
		m.sink.Line(name, line)
	}
}

func (m *Mux) register(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.width = max(m.width, len(name))
	if _, ok := m.tails[name]; !ok {
		m.tails[name] = &ring{}
	}
}

func (m *Mux) record(name, line string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tails[name].add(line)
}

func colour(name string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))
	return palette[h.Sum32()%uint32(len(palette))]
}

func openLog(dir, name string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(dir, name+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
}

// lineWriter splits a component's output into lines, appends each to the log
// file and queues it for its drain goroutine without ever blocking the caller
// on out.
type lineWriter struct {
	mux    *Mux
	name   string
	prefix string
	lines  chan string
	done   chan struct{}

	mu      sync.Mutex
	file    *os.File // nil once a write to it has failed
	buf     []byte
	dropped int
	closed  bool
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	w.buf = append(w.buf, p...)
	start := 0
	for {
		rest := w.buf[start:]
		i := bytes.IndexByte(rest, '\n')
		switch {
		case i >= 0 && i <= maxLine:
			w.enqueue(string(rest[:i]))
			start += i + 1
		case len(rest) > maxLine:
			w.enqueue(string(rest[:maxLine]))
			start += maxLine
		default:
			w.buf = append(w.buf[:0], rest...)
			return len(p), nil
		}
	}
}

// enqueue logs one line and queues it, first reporting any lines dropped since
// the queue last had room. It must be called with w.mu held.
func (w *lineWriter) enqueue(line string) {
	line = w.prefix + line
	w.mux.record(w.name, line)
	w.log(line)
	if w.dropped > 0 {
		if !w.offer(droppedMarker(w.dropped)) {
			w.dropped++
			return
		}
		w.dropped = 0
	}
	if !w.offer(line) {
		w.dropped++
	}
}

// log appends a line to the log file. A failed write disables the file and is
// reported on out like any other line, so it can be dropped but never blocks.
// It must be called with w.mu held.
func (w *lineWriter) log(line string) {
	if w.file == nil {
		return
	}
	if _, err := w.file.WriteString(line + "\n"); err != nil {
		_ = w.file.Close()
		w.file = nil
		if !w.offer(fmt.Sprintf("[proteus: log file disabled: %v]", err)) {
			w.dropped++
		}
	}
}

func (w *lineWriter) offer(line string) bool {
	select {
	case w.lines <- line:
		return true
	default:
		return false
	}
}

func droppedMarker(n int) string {
	return fmt.Sprintf("[proteus: %d lines dropped]", n)
}

// Close queues the trailing partial line and any pending drop marker, then
// waits for the drain goroutine to write everything out.
func (w *lineWriter) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		<-w.done
		return nil
	}
	w.closed = true
	var rest []string
	if len(w.buf) > 0 {
		last := w.prefix + string(w.buf)
		w.mux.record(w.name, last)
		w.log(last)
		if w.dropped > 0 {
			rest = append(rest, droppedMarker(w.dropped))
		}
		rest = append(rest, last)
	} else if w.dropped > 0 {
		rest = append(rest, droppedMarker(w.dropped))
	}
	w.buf, w.dropped = nil, 0
	file := w.file
	w.file = nil
	w.mu.Unlock()

	var err error
	if file != nil {
		err = file.Close()
	}
	for _, line := range rest {
		w.lines <- line
	}
	close(w.lines)
	<-w.done
	return err
}

func (w *lineWriter) drain() {
	defer close(w.done)
	for line := range w.lines {
		w.mux.sink.Line(w.name, line)
	}
}

// ring keeps the most recent tailLines lines.
type ring struct {
	lines [tailLines]string
	next  int
	full  bool
}

func (r *ring) add(line string) {
	r.lines[r.next] = line
	r.next = (r.next + 1) % tailLines
	r.full = r.full || r.next == 0
}

func (r *ring) last(n int) []string {
	size := r.next
	if r.full {
		size = tailLines
	}
	n = max(0, min(n, size))
	out := make([]string, 0, n)
	for i := size - n; i < size; i++ {
		out = append(out, r.lines[(r.next-size+i+tailLines)%tailLines])
	}
	return out
}
