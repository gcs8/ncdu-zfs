package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zdbcache"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

// Placement is a separate opt-in under M. Keep the metadata preview or
// traversal intact when returning from a placement result.
type placementPanel struct {
	open      bool
	plan      *zfs.PlacementPlan
	progress  *zfs.PlacementProgress
	data      *report.PlacementReport
	source    string
	display   report.PlacementOptions
	table     report.PlacementTable
	selection cursor
	expanded  *zfs.DatasetPlacement
}

func (m *browser) planPlacement(useCache bool) tea.Cmd {
	m.meta.placement = placementPanel{open: true}
	m.detail = cursor{}
	m.panelLines()
	panel, opt, c := m.meta, m.metadata, m.collector
	return m.background(func(ctx context.Context) result {
		out := result{job: ctx, meta: &panel}
		if replay, ok := c.Runner.(*runner.Replay); ok {
			v, err := zfs.ReplayPlacement(replay, panel.pool.Name, panel.pool.GUID)
			if err != nil {
				out.err = err
				return out
			}
			panel.placement.data = new(report.PlacementWithTraversal(v, panel.data))
			panel.placement.source = "replay cache"
			return out // No plan: Enter cannot start a read.
		}
		plan, err := c.PlanPlacement(ctx, panel.pool.Name, opt.Host, opt.Sudo)
		if err != nil {
			out.err = err
			return out
		}
		if plan.GUID() != panel.pool.GUID {
			out.err = fmt.Errorf("pool GUID changed; press R to refresh")
			return out
		}
		pp := &panel.placement
		pp.plan = &plan
		if useCache && len(plan.Command()) > 0 {
			v, err := plan.Cached()
			if err != nil {
				out.err = fmt.Errorf("placement cache: %w", err)
				return out
			}
			if v != nil {
				pp.data = new(report.Placement(v, plan.GUID(), opt.Host))
				pp.source = "cache"
			}
		}
		return out
	})
}

func (m *browser) runPlacement() tea.Cmd {
	m.meta.armed = false
	m.meta.started = time.Now()
	m.meta.placement.progress = new(zfs.PlacementProgress)
	panel, opt, c := m.meta, m.metadata, m.collector
	return m.background(func(ctx context.Context) result {
		panel.started = time.Time{}
		out := result{job: ctx, meta: &panel}
		pp := &panel.placement
		v, err := c.RunPlacement(ctx, *pp.plan, pp.progress)
		if err != nil {
			out.err = err
			return out
		}
		pp.source = "live"
		pp.display.Timeout = runner.PlacementTimeout(c.Runner)
		pp.data = new(report.Placement(v, pp.plan.GUID(), opt.Host))
		if len(v.SpecialIDs) > 0 && ctx.Err() == nil {
			if err := pp.plan.Save(v); err != nil {
				out.err = fmt.Errorf("result not cached: %w", err)
			} else if note := zdbcache.SudoNote(); note != "" {
				pp.source += " · " + report.Text(note)
			}
		}
		return out
	})
}

func (m *browser) placementKey(k string) tea.Cmd {
	p := &m.meta
	pp := &p.placement
	switch {
	case k == "esc" && m.active != nil:
		m.stop()
		p.started = time.Time{}
		m.notice = "Placement request canceled"
	case k == "q" || k == "M":
		m.setPanel("")
	case pp.expanded != nil && (k == "esc" || k == "left" || k == "backspace"):
		pp.expanded = nil
		m.detail = cursor{}
		m.panelLines()
	case k == "esc" || k == "p" || k == "left" || k == "backspace":
		m.stop()
		m.notice = ""
		p.placement = placementPanel{}
		m.detail = cursor{}
		m.panelLines()
	case m.active != nil:
		return nil
	case k == "r" && !m.metadata.Replay:
		return m.planPlacement(false)
	case pp.expanded != nil:
		m.detail.move(k, max(1, len(m.lines)-m.page()+1), m.page())
	case pp.data != nil:
		switch k {
		case "a":
			pp.display.All = !pp.display.All
			pp.table = report.PlacementTable{}
			pp.selection = cursor{}
			m.panelLines()
		case "enter":
			if d := pp.selected(); d != nil {
				pp.expanded = d
				m.detail = cursor{}
				m.panelLines()
			}
		default:
			pp.move(k, m.page())
		}
	case k == "enter" && pp.plan != nil && len(pp.plan.Command()) > 0 && m.planFits():
		if p.armed {
			return m.runPlacement()
		}
		m.notice = ""
		p.armed = true
	}
	return nil
}

func (pp placementPanel) selected() *zfs.DatasetPlacement {
	i := pp.selection.at - pp.table.First
	if i < 0 || i >= len(pp.table.Rows) {
		return nil
	}
	return &pp.table.Rows[i]
}

// Let the summary and incomplete footer scroll into view even when they
// exceed a page. Otherwise keep the cursor on selectable datasets.
func (pp *placementPanel) move(k string, page int) {
	c, t := &pp.selection, pp.table
	c.move(k, len(t.Lines), page)
	if len(t.Rows) == 0 {
		return
	}
	first, last := t.First, t.First+len(t.Rows)-1
	if c.at < first && first < page {
		c.at = first
		c.top = 0
	}
	if c.at > last && last >= len(t.Lines)-page {
		c.at = last
		c.top = max(0, len(t.Lines)-page)
	}
}

func (m *browser) placementLines(w int) []string {
	p := &m.meta
	pp := &p.placement
	if pp.expanded != nil {
		var lines []string
		for _, line := range pp.data.Breakdown(p.units, *pp.expanded) {
			lines = append(lines, strings.Split(ansi.Wrap(line, w, ""), "\n")...)
		}
		return lines
	}
	if pp.data != nil {
		t := pp.data.Table(p.units, w-2, pp.display)
		if pp.selected() != nil {
			pp.selection.at += t.First - pp.table.First
		}
		// Reserve a marker column even without terminal colors.
		if t.First > 0 {
			for i := t.First - 1; i < t.First+len(t.Rows); i++ {
				t.Lines[i] = "  " + t.Lines[i]
			}
		}
		pp.table = t
		pp.move("", m.page())
		return t.Lines
	}
	if pp.plan == nil {
		return nil
	}
	a := pp.plan.Command()
	if len(a) == 0 {
		return []string{report.NoSpecial}
	}
	prefix := report.Command(a[:len(a)-2]...)
	return []string{report.Command(a...), prefix + " -dd DATASET", prefix + " -dddddbbbbbb DATASET OBJECT...",
		prefix + " -N -dd POOL/OBJSET", prefix + " -N -dddddbbbbbb POOL/OBJSET OBJECT...", "",
		warning.Render("Heavy I/O: reads all live dataset tables, up to 3 at once."),
		"Reads dnodes and zvol trees within limits. Samples large groups.",
		"Root: POOL/. Numeric children: -N. IDs from live tables only."}
}

func (m *browser) placementView() string {
	p := m.meta
	pp := p.placement
	summary, header, note := "Read-only placement", "Inspection plan", ""
	if pp.data != nil {
		summary = pp.source + " · " + localStamp(pp.data.FinishedAt)
		header = "Live metadata by normal ASIZE"
		if pp.data.Partial {
			header += " (partial)"
		}
	} else if pp.plan != nil && len(pp.plan.Command()) > 0 {
		switch {
		case !m.planFits():
			note = "Enlarge terminal to see the full plan before confirming"
		case p.armed:
			note = warning.Render("Confirm heavy I/O: press Enter again to run · Esc to cancel")
		default:
			note = "Press Enter twice to run · Esc to cancel"
		}
		if !p.started.IsZero() {
			note = ""
		}
	}
	if m.metadata.Host != "" {
		summary += " · " + report.Text(m.metadata.Host)
	}
	start := min(m.detail.at, len(m.lines))
	hints := []string{"↑↓ scroll", "Esc metadata"}
	if pp.expanded != nil {
		header = "Per-type metadata · sampled/eligible objects"
		hints = []string{"↑↓ scroll", "Esc table"}
	} else if pp.data != nil {
		start = pp.selection.top
		if pp.table.First > 0 && start >= pp.table.First && start < pp.table.First+len(pp.table.Rows) {
			header = m.lines[pp.table.First-1]
		}
		toggle := "a all"
		if pp.display.All {
			toggle = "a summary"
		}
		hints = []string{"↑↓ PgUp/PgDn", "Enter detail", toggle, "Esc metadata"}
	}
	if !m.metadata.Replay {
		hints = append(hints, "r new plan")
	}
	rows := m.lines[start:min(start+m.page(), len(m.lines))]
	if pp.expanded == nil && pp.selected() != nil {
		rows = slices.Clone(rows)
		i := pp.selection.at - start
		rows[i] = marker(true) + focus.Render(rows[i][2:])
	}
	return m.screen("Placement / "+report.Text(p.pool.Name), summary, header, rows, note, "", hints...)
}
