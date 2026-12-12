//go:build unix

package tui

import (
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	// minLeft is the narrowest the component pane gets, borders included.
	minLeft = 28
	// minLogs is the narrowest terminal that still shows the log pane.
	minLogs = 60
	// barLines is the notice line plus the key help.
	barLines = 2
)

var (
	green  = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	yellow = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	grey   = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	red    = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	cyan   = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	bold   = lipgloss.NewStyle().Bold(true)
	faint  = lipgloss.NewStyle().Faint(true)
)

// glyph is a state's marker and the style it and the state are drawn in.
func glyph(state string) (string, lipgloss.Style) {
	switch {
	case state == "ready" || state == "healthy":
		return "●", green
	case state == "starting" || state == "setting up" || state == "stopping":
		return "◌", yellow
	case state == "external":
		return "◆", cyan
	case state == "failed" || strings.HasPrefix(state, "exited"):
		return "✕", red
	default: // absent, stopped, down
		return "○", grey
	}
}

// panes splits width into the component pane, about 30% and at least minLeft
// columns, and the log pane, which is shown only from minLogs columns.
func panes(width int) (left, right int, logs bool) {
	left = min(max(minLeft, width*30/100), max(width, 0))
	return left, max(width-left, 0), width >= minLogs
}

func (m Model) resize(width, height int) Model {
	m.width, m.height = width, height
	_, right, _ := panes(width)
	m.vp.SetWidth(max(right-2, 0))
	m.vp.SetHeight(max(height-barLines-2, 0))
	if m.follow {
		m.vp.GotoBottom()
	}
	return m.scrollRows()
}

// View draws the panes and the bottom bar in exactly width×height cells.
func (m Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	return v
}

func (m Model) render() string {
	if m.width <= 0 || m.height <= 0 {
		return ""
	}
	var lines []string
	if paneH := m.height - barLines; paneH > 0 {
		left, right, showLogs := panes(m.width)
		rows := m.rowLines(left - 2)
		services := box(m.stack+" ─ services", rows[m.top:], left, paneH)
		var logs []string
		if showLogs {
			logs = box(m.logsTitle(), strings.Split(m.vp.View(), "\n"), right, paneH)
		} else {
			logs = box("", []string{"widen the terminal"}, right, paneH)
		}
		for i := range paneH {
			lines = append(lines, services[i]+logs[i])
		}
	}
	help := faint.Render(helpLine())
	if m.stopping {
		help = yellow.Render("stopping…") + faint.Render(" · ctrl+c again to force")
	}
	lines = append(lines, fit(" "+m.notice, m.width), fit(" "+help, m.width))
	return strings.Join(lines[max(len(lines)-m.height, 0):], "\n")
}

func (m Model) logsTitle() string {
	if m.logsOf == "" {
		return "logs: all"
	}
	return "logs: " + m.logsOf
}

// rowLines renders one aligned row per component: selection marker, glyph,
// name, state, port and, for running services, the PID.
func (m Model) rowLines(width int) []string {
	nameW, stateW := 0, len("starting")
	for _, c := range m.rows {
		nameW = max(nameW, ansi.StringWidth(c.Name))
		stateW = max(stateW, ansi.StringWidth(c.State))
	}
	lines := make([]string, len(m.rows))
	for i, c := range m.rows {
		g, style := glyph(c.State)
		marker, name := " ", pad(c.Name, nameW)
		if i == m.selected {
			marker, name = "›", bold.Render(name)
		}
		row := marker + " " + style.Render(g) + " " + name + "  " + style.Render(pad(c.State, stateW)) + "  " + pad(number(c.Port), 5)
		if pid := strconv.Itoa(c.PID); c.Kind == "service" && c.PID > 0 && ansi.StringWidth(row)+1+len(pid) <= width {
			row += " " + grey.Render(pid)
		}
		lines[i] = fit(row, width)
	}
	return lines
}

func number(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// box draws a w×h bordered pane with title in its top border; body lines are
// cut or padded to the inner width. Below 2×2 it is blank.
func box(title string, body []string, w, h int) []string {
	lines := make([]string, h)
	if w < 2 || h < 2 {
		for i := range lines {
			lines[i] = strings.Repeat(" ", max(w, 0))
		}
		return lines
	}
	inner := w - 2
	top := ""
	if title != "" {
		top = ansi.Truncate(" "+bold.Render(title)+" ", inner, "…")
	}
	lines[0] = "┌" + top + strings.Repeat("─", inner-ansi.StringWidth(top)) + "┐"
	for i := 1; i < h-1; i++ {
		line := ""
		if i-1 < len(body) {
			line = body[i-1]
		}
		lines[i] = "│" + fit(line, inner) + "│"
	}
	lines[h-1] = "└" + strings.Repeat("─", inner) + "┘"
	return lines
}

// fit cuts s to w cells, marking the cut, or pads it to w.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = ansi.Truncate(s, w, "…")
	return s + strings.Repeat(" ", w-ansi.StringWidth(s))
}

func pad(s string, w int) string { return s + strings.Repeat(" ", max(w-ansi.StringWidth(s), 0)) }
