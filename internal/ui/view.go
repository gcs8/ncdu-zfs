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
func (m *browser) size(n *int64) string { return report.Units(m.prefs.Units).Size(n) }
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

func (m *browser) theme() string {
	if m.setup != nil {
		return m.setup.Theme
	}
	return m.prefs.Theme
}

func (m *browser) View() string {
	v := m.view()
	if m.theme() == "mono" {
		return ansi.Strip(v)
	}
	return v
}

func (m *browser) view() string {
	if m.width < 68 {
		return clip("Terminal too narrow (minimum 68 columns)", m.width)
	}
	if m.height < 10 {
		return clip("Enlarge terminal  ·  q quit", m.width)
	}
	if !m.help && (m.loading && m.summaries[m.selected()] != nil || m.loadFailed && m.panel != "") {
		return m.screen("Dataset", "", "", nil, "", "", "R refresh")
	}
	if m.inspector != nil {
		return m.inspectorView()
	}
	if m.setup != nil {
		return m.setupView()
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
	case "Evidence":
		return m.evidenceView()
	case "Live":
		return m.liveView()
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
		if m.showMap() {
			return m.treemapView()
		}
		return m.datasetsView()
	default:
		return m.textView()
	}
}

// Hints are ordered by priority; help and exit always have reserved space.
func (m *browser) keybar(hints ...string) string {
	if m.inspector != nil && m.inspector.tab == censusTab {
		return "o objects   l lists   r new count   ↑↓ scroll   Esc close"
	}
	if m.inspector != nil {
		return "Tab pages   ↑↓ scroll   Enter confirm   r replan   Esc close"
	}
	if m.setup != nil {
		return "Enter apply    s save locally    Esc cancel"
	}
	if m.showMap() && m.active == nil {
		return "↑↓ move  Enter open  ← up  Tab list  F2 setup  ? help  q quit"
	}
	if m.panel == "" && m.dir != "" && m.prefs.Treemap && m.listOnly {
		hints = append([]string{"Tab map"}, hints...)
	}
	tail := "? help  q quit"
	if m.panel == "" && m.prefs.Advanced {
		tail = "F2 setup  ? help  q quit"
		var keys []string
		if m.prefs.ShowZDB {
			keys = append(keys, "E")
		}
		if m.prefs.Live {
			keys = append(keys, "L")
		}
		for _, id := range m.prefs.Panels {
			if id != "arc" && m.prefs.enabled(id) {
				keys = append(keys, panelLabels[id][:1])
			}
		}
		if len(keys) > 0 {
			hints = append([]string{strings.Join(keys, " ") + " views"}, hints...)
		}
	}
	if m.panel != "" {
		tail = "? help  q close"
	}
	if m.panel == "Evidence" && m.evidence.data != nil && m.evidence.data.Allocator != nil {
		if m.evidence.flag == "-mmm" {
			return "Tab page   ↑↓ move   1/2 summary   r new plan   q close"
		}
		return "[ ] vdev   Tab page   ↑↓ move   1/2/3 plan   r refresh   q close"
	}
	if m.panel == "Evidence" {
		if m.evidence.plan.Query.Sharing() || m.evidence.plan.Query.Logs() {
			return "r new plan    Esc cancel    q close"
		}
		return "[ ] leaf    r new plan    Esc cancel    q close"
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
		if !m.prefs.ShowZDB && hint == "M metadata" || !m.prefs.enabled("arc") && hint == "A ARC" {
			continue
		}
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
	color := accent
	switch m.theme() {
	case "light":
		color = ink("4").Bold(true)
	case "dark":
		color = ink("14").Bold(true)
	}
	brand := color.Render("ncdu-zfs") + "  " + bold.Render(title)
	tag := dim.Render("READ ONLY")
	if m.active != nil {
		status := "Collecting…"
		if m.inspector != nil {
			status = "Inspector · Esc cancels"
		} else if m.panel == "Files" {
			status = "Checking filesystem…"
			if !m.files.start.IsZero() {
				status = fmt.Sprintf("Scanning · %s · %d entries", time.Since(m.files.start).Truncate(time.Second), m.files.plan.Progress.Load())
			}
			hints = nil
		} else if m.panel == "Evidence" {
			status = "Verifying pool and cache…"
			if m.evidence.running {
				status = "Reading evidence · Esc cancels"
			}
			hints = []string{"Esc cancel"}
		} else if m.panel == "bands" {
			status = "Reading local metadata cache…"
			hints = []string{"Esc cancel"}
		} else if m.panel == "Metadata" {
			status = m.meta.status()
			hints = []string{"Esc cancel"}
		} else if m.collecting {
			hints = []string{"Esc cancel"}
		} else if m.loading {
			status = "Loading dataset details…"
			hints = []string{"Esc cancel"}
		} else if m.progress != nil {
			status = m.progress.status()
		}
		summary = accent.Render(string([]rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")[m.frame%10]) + " " + status)
	}
	if m.panel == "" && m.setup == nil && m.configError != "" {
		note = warning.Render(report.Text(m.configError))
	}
	if m.notice != "" && m.setup == nil {
		note = warning.Render(report.Text(m.notice))
	}
	w := m.width - 2
	lines := []string{pad(brand, w-10) + " " + tag, summary, dim.Render(pad(header, w))}
	lines = append(lines, rows...)
	for len(lines) < m.height-3 {
		lines = append(lines, "")
	}
	lines = append(lines, note, detail, color.Render(m.keybar(hints...)))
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
	m.helpScroll.move(k, max(1, len(m.helpText())-page+1), page)
}

func (m *browser) helpText() []string {
	if m.showMap() {
		return mapHelp
	}
	if m.prefs.ShowZDB && !m.prefs.Advanced && m.prefs.enabled("arc") {
		return helpLines
	}
	var lines []string
	for _, l := range helpLines {
		if !m.prefs.ShowZDB && strings.Contains(l, "to run zdb") {
			continue
		}
		if !m.prefs.enabled("arc") && strings.HasSuffix(l, ", ARC") {
			l = "  i  o              Properties, ancestry"
		}
		lines = append(lines, l)
		if l == helpLines[0] && m.prefs.Advanced {
			lines = append(lines, "  F2 Setup    From pool or dataset list:")
			if m.prefs.ShowZDB {
				lines = append(lines, "  i  Info / block inspector · datasets, snapshots and Files", "  E  Pool evidence · config, uberblock, labels, feature counts", "     d/D dedup   t/T block cloning   1/2/3 slabs", "     "+logKeys)
			}
			if m.prefs.Live {
				lines = append(lines, "  L  Live meters · Tab or 1–9: select source", "     ← → device · ↑ ↓ scroll · Esc stop")
			}
			for _, id := range m.prefs.Panels {
				if id != "arc" && m.prefs.enabled(id) {
					lines = append(lines, "  "+panelLabels[id])
				}
			}
		}
	}
	return lines
}
func (m *browser) helpView() string {
	lines := m.helpText()
	if len(lines)+2 > m.height {
		start := m.helpScroll.at
		end := min(len(lines), start+m.height-3)
		hint := fmt.Sprintf("↑↓ scroll  %d–%d/%d    Esc or q close", start+1, end, len(lines))
		lines = append(lines[start:end:end], accent.Render(hint))
	}
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).MaxWidth(m.width).Padding(0, 1).Render(strings.Join(lines, "\n"))
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, box)
}
