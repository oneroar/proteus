package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/oneroar/proteus/internal/session"
	"github.com/oneroar/proteus/internal/stack"
	"github.com/oneroar/proteus/internal/tui"
)

const (
	// eventBuffer is how many session events may wait for the program before
	// StateChanged events are dropped; the model's Status poll covers those.
	eventBuffer = 256
	// killWait bounds how long a force-kill waits for the program to restore
	// the terminal before exiting.
	killWait = 2 * time.Second
	// sessionComponent names the session's own messages in the log pane.
	sessionComponent = "up"
	// sessionOutputLines is how many of the session's own lines are kept to
	// print once the UI has closed.
	sessionOutputLines = 1000
)

// The UI's entry points; tests replace them.
var (
	interactive = func(in io.Reader, out io.Writer) bool { return isTerminal(in) && isTerminal(out) }
	runTUI      = func(p *tea.Program) error {
		_, err := p.Run()
		return err
	}
	killStack = forceKill
)

// upTUI runs `up` behind the split-screen UI. The program runs from before
// the session starts, so nothing the session sends it ever waits on a program
// that is not running, and every Send is a no-op once it has exited. q and
// Ctrl-C arrive as keys and count as the first interrupt, as do SIGINT,
// SIGTERM and SIGHUP; a second one force-kills. When Up returns the program
// quits and the summary prints on the restored terminal, after the session's
// own messages when Up failed, since the UI that showed them is gone. A run
// that failed before the stack started prints no summary.
func upTUI(parent context.Context, in io.Reader, out io.Writer, file string, o session.UpOptions, d session.Deps) error {
	s, err := stack.Parse(file)
	if err != nil {
		return err
	}
	progCtx, endProg := context.WithCancel(context.Background())
	defer endProg()
	// interrupt is set before the program runs, which is when the filter
	// first calls it.
	var interrupt func()
	p := tea.NewProgram(newScreen(s.Name),
		tea.WithContext(progCtx), tea.WithInput(in), tea.WithOutput(out),
		tea.WithoutSignalHandler(), tea.WithFilter(quitFilter(func() { interrupt() })))
	finished := make(chan struct{})
	ctx, interrupt, stop := interruptContext(parent, func() {
		p.Kill()
		select {
		case <-finished:
		case <-time.After(killWait):
		}
		killStack(file)
	})
	defer stop()
	upCtx, cancelUp := context.WithCancel(ctx)
	defer cancelUp()

	runErr := make(chan error, 1)
	go func() {
		err := runTUI(p)
		endProg()
		close(finished)
		cancelUp()
		runErr <- err
	}()

	events := make(chan session.Event, eventBuffer)
	go forwardEvents(p.Send, events, func() bool { return ctx.Err() != nil })
	go stopOnCancel(ctx, p.Send)
	output := &sessionOutput{send: p.Send}
	o.KeepAlive = true
	d.Out, d.Color, d.Sink, d.Events = output, false, tui.Sink(p), events
	var ran atomic.Bool
	d.Attach = func(ctl session.Controller) {
		ran.Store(true)
		p.Send(attached{tui.New(s.Name, ctl)})
	}

	upErr := func() error {
		defer func() {
			if r := recover(); r != nil {
				p.Kill()
				<-finished
				panic(r)
			}
		}()
		return upFunc(upCtx, file, o, d)
	}()
	summary := fmt.Sprintf("stack %q stopped", s.Name)
	p.Send(tui.Done{Summary: summary})
	progErr := <-runErr
	if upErr != nil {
		output.printTo(out)
	}
	if ran.Load() {
		fmt.Fprintln(out, summary)
	}
	return errors.Join(upErr, progErr)
}

// quitFilter turns the model's quit requests into interrupts, so the first
// cancels the session and a second, during teardown, force-kills. An
// InterruptMsg counts as one too: it would otherwise end the program with
// the stack still up.
func quitFilter(interrupt func()) func(tea.Model, tea.Msg) tea.Msg {
	return func(_ tea.Model, msg tea.Msg) tea.Msg {
		switch msg.(type) {
		case tui.QuitRequested, tea.InterruptMsg:
			interrupt()
			return nil
		}
		return msg
	}
}

// forwardEvents hands the session's events to the program: once the stack is
// stopping, state changes are teardown progress. It reads events until the
// process ends, as the channel is never closed: the session's notice flusher
// may still hold notices after Up returns, and must not block on them.
func forwardEvents(send func(tea.Msg), events <-chan session.Event, stopping func() bool) {
	for e := range events {
		if e.Kind == session.StateChanged && stopping() {
			send(tui.Stopping{Component: e.Component, State: e.State})
			continue
		}
		send(tui.SessionEvent(e))
	}
}

// stopOnCancel tells the model once that the stack is stopping when ctx is
// cancelled, so a signal's teardown shows as one and q cannot count as the
// second interrupt that force-kills.
func stopOnCancel(ctx context.Context, send func(tea.Msg)) {
	<-ctx.Done()
	send(tui.StopRequested{})
}

// sessionOutput is the session's Out in UI mode: each line it writes goes to
// the log pane, and the last sessionOutputLines are kept to print once the UI
// has closed.
type sessionOutput struct {
	send func(tea.Msg)

	mu      sync.Mutex
	partial string
	lines   []string
}

func (w *sessionOutput) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	text := w.partial + string(b)
	lines := strings.Split(text, "\n")
	w.partial = lines[len(lines)-1]
	for _, line := range lines[:len(lines)-1] {
		if len(w.lines) == sessionOutputLines {
			w.lines = slices.Delete(w.lines, 0, 1)
		}
		w.lines = append(w.lines, line)
		w.send(tui.LogLine{Component: sessionComponent, Line: line})
	}
	return len(b), nil
}

func (w *sessionOutput) printTo(out io.Writer) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, line := range w.lines {
		fmt.Fprintln(out, line)
	}
}

// attached carries the UI model, made once the session has a Controller.
type attached struct{ ui tui.Model }

// screen is the program's model. Until the session attaches there is no
// tui.Model, so messages are held and replayed into it once it comes. A quit
// pressed meanwhile is requested at once; it, or a StopRequested, puts the
// model in stopping mode when it arrives.
type screen struct {
	stack    string
	ui       tui.Model
	ready    bool
	held     []tea.Msg
	quitting bool
}

func newScreen(stack string) screen { return screen{stack: stack} }

func (s screen) Init() tea.Cmd { return nil }

func (s screen) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if s.ready {
		ui, cmd := s.ui.Update(msg)
		s.ui = ui.(tui.Model)
		return s, cmd
	}
	switch msg := msg.(type) {
	case attached:
		return s.attach(msg.ui)
	case tui.Done:
		return s, tea.Quit
	case tui.StopRequested:
		s.quitting = true
		return s, nil
	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+c":
			s.quitting = true
			return s, requestQuit
		case "q":
			if !s.quitting {
				s.quitting = true
				return s, requestQuit
			}
		}
		return s, nil
	}
	s.held = append(s.held, msg)
	return s, nil
}

func requestQuit() tea.Msg { return tui.QuitRequested{} }

// attach makes ui current and replays the held messages into it, first
// putting it in stopping mode when the stack is already stopping.
func (s screen) attach(ui tui.Model) (tea.Model, tea.Cmd) {
	cmds := []tea.Cmd{ui.Init()}
	if s.quitting {
		m, _ := ui.Update(tui.StopRequested{})
		ui = m.(tui.Model)
	}
	for _, msg := range s.held {
		m, cmd := ui.Update(msg)
		ui = m.(tui.Model)
		cmds = append(cmds, cmd)
	}
	s.ui, s.ready, s.held = ui, true, nil
	return s, tea.Batch(cmds...)
}

func (s screen) View() tea.View {
	if s.ready {
		return s.ui.View()
	}
	v := tea.NewView("starting " + s.stack + "…")
	v.AltScreen = true
	return v
}
