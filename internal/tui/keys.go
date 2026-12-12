//go:build unix

package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
)

// keyMap is every key the UI answers to; the bottom bar is drawn from its
// help texts, in this order.
type keyMap struct {
	Up, Down, Logs, AllLogs, Start, Stop, Restart, RestartSetup, PageUp, PageDown, Follow, Quit key.Binding
}

var keys = keyMap{
	Up:      key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/↓", "select")),
	Down:    key.NewBinding(key.WithKeys("down", "j")),
	Logs:    key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "logs")),
	AllLogs: key.NewBinding(key.WithKeys("a"), key.WithHelp("a", "all logs")),
	Start:   key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "start")),
	Stop:    key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "stop")),
	Restart: key.NewBinding(key.WithKeys("r"), key.WithHelp("r/R", "restart/+setup")),
	// RestartSetup restarts with every setup step forced; Restart's help
	// covers it, so the bar stays one line.
	RestartSetup: key.NewBinding(key.WithKeys("R")),
	PageUp:       key.NewBinding(key.WithKeys("pgup"), key.WithHelp("pgup/pgdn", "scroll")),
	PageDown:     key.NewBinding(key.WithKeys("pgdown")),
	Follow:       key.NewBinding(key.WithKeys("G", "end"), key.WithHelp("G", "follow")),
	Quit:         key.NewBinding(key.WithKeys("q", "ctrl+c"), key.WithHelp("q", "quit")),
}

// forceQuit is the key that, pressed again during teardown, asks the owner
// to force-kill what is left.
const forceQuit = "ctrl+c"

// helpLine is the key help shown while the stack runs.
func helpLine() string {
	bindings := []key.Binding{keys.Up, keys.Logs, keys.AllLogs, keys.Start, keys.Stop, keys.Restart, keys.PageUp, keys.Follow, keys.Quit}
	parts := make([]string, 0, len(bindings))
	for _, b := range bindings {
		h := b.Help()
		parts = append(parts, h.Key+" "+h.Desc)
	}
	return strings.Join(parts, " · ")
}
