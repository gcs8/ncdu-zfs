package ui

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/report"
)

type snapshotState struct {
	exact                 bool
	curve                 *analyze.Curve
	points                map[int]analyze.Point
	peak                  int64
	snapNameWidth         int
	heldOrder             []int // display position -> chronological index; nil is oldest first
	marks                 map[int]bool
	anchor                int
	visual                bool
	marked                *span
	freed                 *int64
	target                int64
	modal, input, command string
}

func (s *snapshotState) index(j int) int {
	if s.heldOrder != nil {
		return s.heldOrder[j]
	}
	return j
}

func (m *browser) sortHeld(enable bool) {
	count := len(m.selected().Snapshots)
	if count == 0 {
		return
	}
	current := m.index(m.detail.at)
	m.heldOrder = nil
	m.detail.at = current
	if enable {
		order := make([]int, count)
		for i := range order {
			order[i] = i
		}
		slices.SortStableFunc(order, func(a, b int) int { return compare(m.points[a+1].Marginal, m.points[b+1].Marginal, false) })
		m.heldOrder = order
		m.detail.at = slices.Index(order, current)
	}
	m.fit()
}

func (m *browser) resetMarks() {
	m.marks = nil
	m.anchor, m.visual = -1, false
	m.marked = nil
	m.freed = nil
}

func (m *browser) mark(i int, extend bool) {
	m.target = 0
	m.freed = nil
	m.marked = nil
	if extend {
		m.marks = make(map[int]bool)
		for j := min(i, m.anchor); j <= max(i, m.anchor); j++ {
			m.marks[j] = true
		}
		return
	}
	m.anchor, m.visual = -1, false
	if m.marks == nil {
		m.marks = make(map[int]bool)
	}
	if m.marks[i] {
		delete(m.marks, i)
	} else {
		m.marks[i] = true
	}
}

func (m *browser) snapshotKey(k string) tea.Cmd {
	d := m.selected()
	count := len(d.Snapshots)
	if m.active != nil {
		return nil
	}
	if d.SnapsPending {
		switch k {
		case "r", "T", "x", "enter", "c", "h", " ", "v":
			m.notice = "Snapshots not loaded; reopen t to load"
		}
		return nil
	}
	switch k {
	case "T":
		m.modal = "target"
		m.input = ""
	case "c":
		m.preview()
	case "h":
		if m.curve == nil {
			m.notice = "Press r to measure held space first"
			return nil
		}
		m.anchor, m.visual = -1, false
		m.sortHeld(m.heldOrder == nil)
		if m.heldOrder != nil {
			m.detail = cursor{}
		}
	case "x":
		if !m.exact && prefix(d) > 200 {
			m.modal = "confirm"
			return nil
		}
		return m.toggleExact()
	case "r", "enter":
		if len(m.marks) > 0 {
			r, ok := contiguous(m.marks)
			if !ok {
				m.notice = "Only contiguous chronological ranges can be measured exactly"
				return nil
			}
			m.anchor, m.visual = -1, false
			m.marked = &r
			m.freed = nil
		} else if k == "enter" {
			return nil
		} else {
			m.target = 0
		}
		return m.start(d)
	case " ":
		if count > 0 {
			m.mark(m.index(m.detail.at), false)
		}
	case "u":
		m.resetMarks()
		m.target = 0
	case "v", "shift+up", "shift+down", "up", "down", "j", "k", "home", "end", "g", "G", "pgup", "pgdown":
		if count == 0 {
			return nil
		}
		if k == "v" && m.visual {
			m.anchor, m.visual = -1, false
			return nil
		}
		if k == "v" || strings.HasPrefix(k, "shift+") {
			if m.heldOrder != nil {
				m.notice = "Press h for chronological order before extending a range"
				return nil
			}
			if k == "v" {
				m.visual = true
			}
			if m.anchor < 0 {
				m.anchor = m.detail.at
			}
		}
		m.detail.move(strings.TrimPrefix(k, "shift+"), count, m.page())
		if m.anchor >= 0 {
			m.mark(m.detail.at, true)
		}
	}
	return nil
}

func (m *browser) toggleExact() tea.Cmd {
	m.resetMarks()
	m.target = 0
	m.exact = !m.exact
	return m.start(m.selected())
}

func (m *browser) preview() {
	var r span
	switch {
	case len(m.marks) > 0 && m.marked != nil && m.freed != nil:
		r = *m.marked
	case m.target > 0 && m.curve != nil && m.curve.Minimum != nil:
		r.last = m.curve.Minimum.N - 1
	default:
		m.notice = "Reach a target or measure a contiguous range with Enter first"
		return
	}
	d := m.selected()
	if _, err := r.validate(d.Snapshots); err != nil {
		m.notice = err.Error()
		return
	}
	word, err := report.DestroyTarget(d.Name, d.Snapshots[r.first].ShortName(), d.Snapshots[r.last].ShortName())
	if err != nil {
		m.notice = err.Error()
		return
	}
	m.modal = "command"
	m.command = word
}

func (m *browser) modalKey(k string) tea.Cmd {
	if k == "esc" || k == "q" && m.modal != "target" {
		m.modal = ""
		m.notice = ""
		return nil
	}
	if !m.modalFits() {
		return nil
	}
	switch m.modal {
	case "confirm":
		if k == "y" {
			m.modal = ""
			return m.toggleExact()
		}
		if k == "n" {
			m.modal = ""
		}
	case "target":
		before := m.input
		switch k {
		case "enter":
			d := m.selected()
			if d == nil || d.SnapsPending {
				m.modal = ""
				m.notice = "Snapshots not loaded; reopen t to load"
				return nil
			}
			n, err := parseTarget(m.input, d.Props.Number("usedbysnapshots"))
			if err != nil {
				m.notice = err.Error()
				return nil
			}
			m.modal = ""
			m.target = n
			m.resetMarks()
			m.sortHeld(false)
			m.detail = cursor{}
			m.curve = nil
			m.points = nil
			m.peak = 0
			return m.start(d)
		case "backspace", "ctrl+h":
			if len(m.input) > 0 {
				m.input = m.input[:len(m.input)-1]
			}
		case "ctrl+u":
			m.input = ""
		default:
			if len(k) == 1 && k[0] >= 32 && k[0] < 127 && len(m.input) < 64 {
				m.input += k
			}
		}
		if before != m.input {
			m.notice = ""
		}
	case "command":
		if k == "y" {
			out := m.output
			if out == nil || os.Getenv("TERM") == "dumb" {
				m.notice = "Select the command above to copy manually"
				return nil
			}
			// Explicit clipboard action only. No newline and never passed to a Runner.
			seq := ansi.SetSystemClipboard("zfs destroy " + m.command)
			m.notice = "OSC 52 requested; if unsupported, select the text above"
			return func() tea.Msg { _, _ = io.WriteString(out, seq); return nil }
		}
	}
	return nil
}

func (m *browser) modalText() string {
	w := min(m.width-6, 108)
	var lines []string
	switch m.modal {
	case "target":
		lines = []string{accent.Render("Reclaim target"), "", "Size: 50G    Snapshot share: 10%    AVAIL increase: avail+20G", "Quotas and reservations may limit actual AVAIL growth.", "> " + clip(m.input, w-4) + "▏", "", "Enter search   Esc cancel"}
	case "confirm":
		n := prefix(m.selected())
		estimate := "Unknown latency. Run r first for a timing sample."
		latency, source := m.latency, "dry run"
		if latency == 0 {
			latency, source = m.baseline, "inventory command"
		}
		if latency > 0 {
			estimate = fmt.Sprintf("Estimate: %s at %s per %s", (time.Duration(n) * latency).Round(time.Millisecond), latency.Round(time.Microsecond), source)
		}
		lines = []string{warning.Render("Compute the exact curve?"), fmt.Sprintf("%d dry runs before blockers (less if cached)", n), estimate, "", "y continue   n or Esc cancel"}
	case "command":
		lines = []string{warning.Render("DESTRUCTIVE COMMAND  ·  ncdu-zfs never runs this"), "Verify the range first:", "zfs destroy -nvp " + m.command, "", "Manual command:", "zfs destroy " + m.command, "", "y copy via OSC 52 (if supported)   Esc close"}
	}
	if m.notice != "" {
		lines = append(lines, warning.Render(clip(report.Text(m.notice), w)))
	}
	text := strings.Join(lines, "\n")
	if m.modal == "command" {
		return text
	}
	return ansi.Hardwrap(text, w, true)
}

func (m *browser) modalFits() bool {
	if m.width < 68 || m.height < 10 {
		return false
	}
	text := m.modalText()
	return lipgloss.Height(text) <= m.height-2 && lipgloss.Width(text) <= m.width
}

func (m *browser) modalView() string {
	if !m.modalFits() {
		return "Enlarge terminal to view the full dialog. Esc closes it."
	}
	text := m.modalText()
	// Keep commands at column zero on their own unwrapped lines. Bubble
	// Tea truncates over-wide lines, so never display a partial command.
	if m.modal == "command" {
		return lipgloss.PlaceVertical(m.height, lipgloss.Center, text)
	}
	box := lipgloss.NewStyle().Padding(0, 1).Border(lipgloss.RoundedBorder()).Render(text)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, box)
}
