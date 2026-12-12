package ui

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/gcs8/ncdu-zfs/internal/report"
)

var (
	bold    = lipgloss.NewStyle().Bold(true)
	dim     = lipgloss.NewStyle().Faint(true)
	focus   = bold.Reverse(true)
	accent  = ink("6").Bold(true)
	warning = ink("3").Bold(true)
)

// Use the terminal's own palette, with distinct symbols even without color.
func ink(color string) lipgloss.Style {
	style := lipgloss.NewStyle()
	if os.Getenv("NO_COLOR") != "" {
		return style
	}
	return style.Foreground(lipgloss.Color(color))
}

func clip(s string, w int) string {
	if w < 1 {
		return ""
	}
	return ansi.Truncate(s, w, "…")
}
func pad(s string, w int) string {
	s = clip(s, w)
	return s + strings.Repeat(" ", max(0, w-lipgloss.Width(s)))
}
func cell(s string, w int) string {
	s = clip(s, w)
	return strings.Repeat(" ", max(0, w-lipgloss.Width(s))) + s + " "
}
func number(n *int64, suffix string) string {
	if n == nil {
		return "?"
	}
	return fmt.Sprint(*n) + suffix
}
func known(s string) string {
	if s == "" || s == "-" {
		return "?"
	}
	return report.Text(s)
}
func marker(selected bool) string {
	if selected {
		return accent.Render("▶ ")
	}
	return "  "
}
func nameCell(name, raw, comment string, w int, selected bool) string {
	main := clip(known(name), w)
	if selected {
		main = focus.Render(main)
	}
	if raw != "" && name != raw && w-lipgloss.Width(main) >= 6 {
		main += dim.Render("  " + report.Text(raw))
	}
	if comment != "" && w-lipgloss.Width(main) >= 6 {
		main += dim.Render("  · " + report.Text(comment))
	}
	return pad(main, w)
}

func (m *browser) View() string {
	if m.width < 68 {
		return clip("Terminal too narrow (minimum 68 columns)", m.width)
	}
	if m.height < 10 {
		return clip("Enlarge terminal  ·  q quit", m.width)
	}
	if m.modal != "" {
		return m.modalView()
	}
	if m.help {
		return m.helpView()
	}
	if m.inv == nil {
		return m.screen("Pools", "", "", nil, "", "", "R retry")
	}
	switch m.panel {
	case "Files":
		return m.filesView()
	case "Metadata":
		return m.metadataView()
	case "Snapshots":
		return m.snapshotsView()
	case "":
		if m.dir == "" {
			return m.poolsView()
		}
		return m.datasetsView()
	default:
		return m.textView()
	}
}

// Hints are ordered by priority; help and exit always have reserved space.
func (m *browser) keybar(hints ...string) string {
	tail := "? help  q quit"
	if m.panel != "" {
		tail = "? help  q close"
	}
	if m.panel == "Files" && m.active != nil {
		return "Esc cancel  q close"
	}
	if m.panel == "Metadata" {
		switch {
		case m.active != nil && !m.meta.started.IsZero():
			return "Esc cancel"
		case m.active != nil:
			tail = "q close"
		case m.meta.how:
			tail = "? / h results  q close"
		case m.meta.data != nil && m.meta.plan == nil:
			tail = "? / h how  q close"
		}
	}
	remaining := m.width - 2 - lipgloss.Width(tail)
	var b strings.Builder
	for _, hint := range hints {
		width := lipgloss.Width(hint) + 2
		if width > remaining {
			continue
		}
		b.WriteString(hint + "  ")
		remaining -= width
	}
	return b.String() + tail
}

// All tables reserve the same six lines, including the contextual footer.
func (m *browser) screen(title, summary, header string, rows []string, note, detail string, hints ...string) string {
	brand := accent.Render("ncdu-zfs") + "  " + bold.Render(title)
	tag := dim.Render("READ ONLY")
	if m.active != nil {
		status := "Collecting…"
		if m.panel == "Files" {
			status = "Checking filesystem…"
			if !m.files.start.IsZero() {
				status = fmt.Sprintf("Scanning · %s · %d entries", time.Since(m.files.start).Truncate(time.Second), m.files.plan.Progress.Load())
			}
			hints = nil
		} else if m.panel == "Metadata" {
			status = m.meta.status()
			hints = []string{"Esc cancel"}
		} else if m.collecting {
			hints = []string{"Esc cancel"}
		} else {
			status = m.progress.status()
		}
		summary = accent.Render(string([]rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")[m.frame%10]) + " " + status)
	}
	if m.notice != "" {
		note = warning.Render(report.Text(m.notice))
	}
	w := m.width - 2
	lines := []string{pad(brand, w-10) + " " + tag, summary, dim.Render(pad(header, w))}
	lines = append(lines, rows...)
	for len(lines) < m.height-3 {
		lines = append(lines, "")
	}
	lines = append(lines, note, detail, accent.Render(m.keybar(hints...)))
	for j, s := range lines {
		lines[j] = " " + clip(s, w)
	}
	return strings.Join(lines, "\n")
}

var helpLines = []string{
	accent.Render("ncdu-zfs  /  Keyboard help"), "",
	bold.Render("Browse"),
	"  ↑ ↓  k j          Move selection or scroll",
	"  PgUp  PgDn        Move one page",
	"  Home  End  g G    First / last",
	"  →  l  Enter       Open pool or filesystem; volume → Properties",
	"                    On [snapshots] → Snapshots",
	"  f / [own data]    Preview a filesystem walk; Enter confirms",
	"  Files             a allocated/apparent, R rescan, Esc cancel",
	"  ←  h  Backspace   Up one level",
	"  n s S C           Sort: name, used, snapshots, compression",
	"                    Repeat to reverse; unknown values sort last.", "",
	bold.Render("Inspect"),
	"  i  o  A           Properties, ancestry, ARC",
	"  M                 Metadata (preview; Enter twice to run zdb)",
	"  t                 Snapshots, oldest first",
	"  UNIQUE            Bytes held by this snapshot alone",
	"  HELD              Extra bytes freed after all older snaps go",
	"  h                 Sort by held / return to creation order",
	"  T                 Find the smallest oldest-first range",
	"  Space / v         Toggle mark / extend with movement",
	"  Shift + ↑ ↓       Extend a range in chronological order",
	"  Enter / u         Measure marked range / clear selection",
	"  c then y          Preview command / request clipboard copy",
	"  r  x              Reclaim dry run / toggle exact and recompute",
	"  Esc               Cancel refresh or dry run; close panel",
	"  R                 Refresh inventory",
	"  ?  q              Help / close panel or quit from a list", "",
	dim.Render("Read only. Reclaim uses zfs destroy -nvp, never a live destroy."),
}

func (m *browser) scrollHelp(k string) {
	page := max(1, m.height-3)
	m.helpScroll.move(k, max(1, len(helpLines)-page+1), page)
}

func (m *browser) helpView() string {
	lines := helpLines
	if len(lines)+2 > m.height {
		start := m.helpScroll.at
		end := min(len(lines), start+m.height-3)
		hint := fmt.Sprintf("↑↓ scroll  %d–%d/%d    Esc or q close", start+1, end, len(lines))
		lines = append(lines[start:end:end], accent.Render(hint))
	}
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).MaxWidth(m.width).Padding(0, 1).Render(strings.Join(lines, "\n"))
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, box)
}
