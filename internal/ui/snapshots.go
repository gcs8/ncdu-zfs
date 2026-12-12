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

func snapshotFields(s *model.Snapshot, p analyze.Point, w int) string {
	created, unique, written, refer := "", "UNIQUE", "WRITTEN", "REFER"
	holds, clones, reclaim, marginal := "HOLD", "CL", "RECLAIM", "MARGINAL"
	if s == nil {
		created = "CREATED (local)"
	} else {
		created, unique = creation(s.Creation, false), report.Size(s.Used)
		written, refer = report.Size(s.Written), report.Size(s.Referenced)
		holds, clones = number(s.UserRefs, ""), "no"
		if len(s.Clones) > 0 {
			clones = "yes"
		}
		reclaim, marginal = "?", report.Size(p.Marginal)
		if p.N != 0 {
			reclaim = report.Size(&p.Reclaim)
		}
	}
	var fields string
	if w >= 126 {
		fields += cell(created, 16)
	}
	fields += cell(unique, 11)
	if w >= snapshotDetailWidth {
		fields += cell(written, 11) + cell(refer, 11)
	}
	return fields + cell(holds, 5) + cell(clones, 3) + cell(reclaim, 11) + cell(marginal, 11)
}

func (m *browser) snapshotsView() string {
	d := m.selected()
	title := "Snapshots  /  " + report.Text(d.Name)
	mode := "automatic"
	if m.exact {
		mode = "exact"
	}
	note := "Press r to measure oldest-first reclaim. Only dry runs are allowed."
	if c := m.curve; c != nil {
		mode = "exact"
		if c.Sampled {
			mode = "sampled"
		}
		note = "Marginal = additional space freed after removing older snapshots."
		if c.Sampled {
			note = "Sampled: ? across skipped ranges. Press x for all points."
		}
		if c.Blocker != "" {
			note = warning.Render("Blocked at " + report.Text(strings.TrimPrefix(c.Blocker, d.Name)))
		} else if c.Gap != nil && *c.Gap != 0 {
			note = warning.Render("Snapshot space minus measured reclaim: " + report.Size(c.Gap))
		}
	}
	summary := fmt.Sprintf("%d snapshots  ·  oldest first  ·  %s used  ·  %s", len(d.Snapshots), report.Size(d.Props.Number("usedbysnapshots")), mode)
	fields := snapshotFields(nil, analyze.Point{}, m.width)
	free := m.width - lipgloss.Width(fields) - 5
	nameWidth := min(m.snapNameWidth, free-lipgloss.Width("Δ SPACE"))
	bar := min(28, free-nameWidth)
	header := "  " + pad("SNAPSHOT", nameWidth) + " " + fields + "Δ SPACE"
	var rows []string
	detail := ""
	for j := m.detail.top; j < min(m.detail.top+m.page(), len(d.Snapshots)); j++ {
		s := d.Snapshots[j]
		p := m.points[j+1]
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
		rows = append(rows, marker(selected)+name+" "+snapshotFields(s, p, m.width)+graph)
		if selected {
			stamp := creation(s.Creation, false)
			if s.Creation != nil {
				stamp += " " + time.Unix(*s.Creation, 0).Format("MST")
			}
			detail = fmt.Sprintf("%d/%d  %s", j+1, len(d.Snapshots), stamp)
			if m.width < snapshotDetailWidth {
				detail += "  Written " + report.Size(s.Written) + "  Refer " + report.Size(s.Referenced)
			}
			detail += "  " + report.Text(s.ShortName())
		}
	}
	if len(rows) == 0 {
		rows = append(rows, "No snapshots")
		if m.curve == nil || m.curve.Gap == nil || *m.curve.Gap == 0 {
			note = ""
		}
	}
	return m.screen(title, summary, header, rows, note, detail, "r reclaim", "x toggle exact", "Esc cancel/back", "↑↓ move")
}
