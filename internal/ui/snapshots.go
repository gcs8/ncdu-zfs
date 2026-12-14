package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/report"
)

const snapshotDetailWidth = 104

func (m *browser) snapshotFields(s *model.Snapshot, p analyze.Point, w int) string {
	created, unique, written, refer := "", "UNIQUE", "WRITTEN", "REFER"
	holds, clones, reclaim, held := "HOLD", "CL", "RECLAIM", "HELD"
	if s == nil {
		created = "CREATED (local)"
	} else {
		created, unique = creation(s.Creation, false), m.size(s.Used)
		written, refer = m.size(s.Written), m.size(s.Referenced)
		holds, clones = number(s.UserRefs, ""), "no"
		if len(s.Clones) > 0 {
			clones = "yes"
		}
		reclaim, held = "?", m.size(p.Marginal)
		if p.N != 0 {
			reclaim = m.size(&p.Reclaim)
		}
	}
	var fields string
	if w >= 126 {
		fields += cell(created, 16)
	}
	fields += cell(unique, 11) + cell(held, 11)
	if w >= snapshotDetailWidth {
		fields += cell(written, 11) + cell(refer, 11)
	}
	return fields + cell(holds, 5) + cell(clones, 3) + cell(reclaim, 11)
}

func rangeLabel(d *model.Dataset, r span, room int) string {
	first := clip(report.Text(d.Snapshots[r.first].ShortName()), room)
	if r.first == r.last {
		return " (" + first + ")"
	}
	last := clip(report.Text(d.Snapshots[r.last].ShortName()), room)
	return " (" + first + " … " + last + ")"
}

func (m *browser) snapshotSummary(d *model.Dataset) (string, string) {
	order := "oldest first"
	if m.heldOrder != nil {
		order = "held ↓"
	}
	mode := "auto"
	if m.exact {
		mode = "exact"
	}
	note := "r measures reclaim; HELD is the extra freed after older snapshots go."
	if c := m.curve; c != nil {
		mode = "exact"
		if c.Sampled {
			mode = "sampled"
		}
		if c.Blocker != "" {
			note = warning.Render("Blocked at " + report.Text(strings.TrimPrefix(c.Blocker, d.Name)))
		} else if c.Gap != nil && *c.Gap != 0 {
			note = warning.Render("Snapshot space minus measured reclaim: " + m.size(c.Gap))
		} else if c.Sampled {
			note = "Sampled: ? across gaps. Press x for all points."
		} else {
			note = "HELD = extra bytes freed after all older snapshots are gone."
		}
	}
	countLabel := fmt.Sprintf("%d snapshots", len(d.Snapshots))
	if d.SnapsPending {
		switch {
		case m.loading:
			countLabel = "Loading snapshots…"
		case m.loadFailed:
			countLabel = "Snapshot load failed"
		default:
			countLabel = "Snapshots not loaded"
		}
	}
	summary := fmt.Sprintf("%s  ·  %s  ·  %s used  ·  %s", countLabel, order, m.size(d.Props.Number("usedbysnapshots")), mode)
	if m.target > 0 && m.curve != nil && m.curve.Target == m.target {
		if p := m.curve.Minimum; p != nil {
			label := fmt.Sprintf("Destroy oldest %d", p.N)
			amounts := fmt.Sprintf(": frees %s (target %s)", m.size(&p.Reclaim), m.size(&m.target))
			room := (m.width - lipgloss.Width(label+amounts) - 8) / 2
			if room >= 2 {
				label += rangeLabel(d, span{0, p.N - 1}, room)
			}
			summary = label + amounts
			if m.curve.Blocker == "" {
				if m.curve.Gap != nil && *m.curve.Gap != 0 {
					note = "c preview command  ·  gap " + m.size(m.curve.Gap)
				} else {
					note = "c preview command   u clear target"
				}
			}
		} else {
			var total int64
			if n := len(m.curve.Points); n > 0 {
				total = m.curve.Points[n-1].Reclaim
			}
			summary = fmt.Sprintf("Target %s not reached · unblocked prefix frees %s", m.size(&m.target), m.size(&total))
		}
	} else if len(m.marks) > 0 {
		r, ok := contiguous(m.marks)
		if !ok {
			return fmt.Sprintf("%d marked · only contiguous ranges can be measured exactly", len(m.marks)), "Space toggle  ·  u clear  ·  h chronological order"
		}
		summary = fmt.Sprintf("Marked %d", len(m.marks)) + rangeLabel(d, r, 16)
		if m.freed != nil {
			summary += " · frees " + m.size(m.freed)
			note = "c preview command   u clear marks"
		} else {
			note = "Enter measure this range   Space toggle   u clear marks"
		}
	}
	return summary, note
}

func (m *browser) snapshotsView() string {
	d := m.selected()
	title := "Snapshots"
	if m.visual {
		title += " · VISUAL"
	}
	if m.target > 0 || len(m.marks) > 0 {
		if m.heldOrder != nil {
			title += " · held ↓"
		}
		if m.curve != nil && m.curve.Sampled {
			title += " · sampled"
		}
	}
	title += "  /  " + report.Text(d.Name)
	summary, note := m.snapshotSummary(d)
	fields := m.snapshotFields(nil, analyze.Point{}, m.width)
	free := m.width - lipgloss.Width(fields) - 5
	nameWidth := min(m.snapNameWidth, free-lipgloss.Width("Δ SPACE"))
	bar := min(28, free-nameWidth)
	header := "  " + pad("SNAPSHOT", nameWidth) + " " + fields + "Δ SPACE"
	var rows []string
	detail := ""
	for j := m.detail.top; j < min(m.detail.top+m.page(), len(d.Snapshots)); j++ {
		i := m.index(j)
		s := d.Snapshots[i]
		p := m.points[i+1]
		selected := j == m.detail.at
		name := nameCell(s.DisplayName(), "", "", nameWidth, selected)
		graph := dim.Render("?")
		if p.Marginal != nil {
			length := int(math.Round(float64(*p.Marginal) / float64(max(1, m.peak)) * float64(bar)))
			if *p.Marginal > 0 {
				length = max(length, 1)
			}
			graph = accent.Render(strings.Repeat("█", length))
		}
		prefix := marker(selected)
		if m.marks[i] || m.target > 0 && m.curve != nil && m.curve.Minimum != nil && i < m.curve.Minimum.N {
			prefix = accent.Render("● ")
			if selected {
				prefix = accent.Render("▶●")
			}
		}
		rows = append(rows, prefix+name+" "+m.snapshotFields(s, p, m.width)+graph)
		if selected {
			stamp := creation(s.Creation, false)
			if s.Creation != nil {
				stamp += " " + time.Unix(*s.Creation, 0).Format("MST")
			}
			detail = fmt.Sprintf("%d/%d  %s", i+1, len(d.Snapshots), stamp)
			if m.width < snapshotDetailWidth {
				detail += "  Written " + m.size(s.Written) + "  Refer " + m.size(s.Referenced)
			}
			detail += "  " + report.Text(s.ShortName())
			if s.Used != nil && p.Marginal != nil && *p.Marginal > 0 && *p.Marginal/2 >= *s.Used {
				hint := "  ·  shared with older snapshots"
				if m.width < snapshotDetailWidth {
					hint = "  ·  shared blocks"
				}
				pos := fmt.Sprintf("%d/%d  %s  ", i+1, len(d.Snapshots), stamp)
				detail = pos + clip(report.Text(s.ShortName()), m.width-2-lipgloss.Width(pos+hint)) + hint
			}
		}
	}
	if len(rows) == 0 {
		msg := "No snapshots"
		if d.SnapsPending {
			switch {
			case m.loading:
				msg = "Loading snapshots…"
			case m.loadFailed:
				msg = "Snapshot load failed (reopen t to retry)"
			default:
				msg = "Snapshots not loaded (reopen t)"
			}
		}
		rows = append(rows, msg)
		if m.curve == nil || m.curve.Gap == nil || *m.curve.Gap == 0 {
			note = ""
		}
	}
	return m.screen(title, summary, header, rows, note, detail, "T target", "Space mark", "r run", "c command", "h held", "x exact", "u clear", "v extend")
}
