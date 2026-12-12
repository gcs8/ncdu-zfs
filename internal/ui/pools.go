package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/report"
)

func classSize(a map[string]*int64, key string) string {
	n, ok := a[key]
	if !ok && len(a) > 0 {
		return "—"
	}
	return report.Size(n)
}

func poolFields(p *model.Pool, w int) string {
	health, size, alloc, free, frag, cap := "HEALTH", "SIZE", "ALLOC", "FREE", "FRAG", "CAP"
	ratio, dedup, over := "COMP", "DEDUP", "OVERHEAD"
	classes := []string{"NORMAL", "SPECIAL", "DEDUP CLASS", "LOG"}
	if p != nil {
		health = known(p.Health)
		size, alloc, free = report.Size(p.Size), report.Size(p.Allocated), report.Size(p.Free)
		frag, cap = number(p.Fragmentation, "%"), number(p.Capacity, "%")
		ratio = "?"
		if p.Root != nil {
			ratio = report.Ratio(model.Ratio(p.Root.Props["compressratio"].Value))
		}
		dedup, over = report.Ratio(p.DedupRatio), report.Size(analyze.PoolGap(p))
		totals := report.Allocations(p)
		for j, k := range []string{"normal", "special", "dedup", "logs"} {
			classes[j] = classSize(totals, k)
		}
	}
	fields := cell(health, 8) + cell(size, 11) + cell(alloc, 11) + cell(free, 11)
	if w >= 90 {
		fields += cell(frag, 5) + cell(cap, 5)
	}
	if w >= 104 {
		fields += cell(ratio, 7) + cell(dedup, 7)
	}
	if w >= 124 {
		fields += cell(over, 11)
	}
	if w >= 172 {
		for _, s := range classes {
			fields += cell(s, 11)
		}
	}
	return fields
}

func (m *browser) poolsView() string {
	pools := m.inv.Pools
	fields := poolFields(nil, m.width)
	nameWidth := m.width - 4 - lipgloss.Width(fields)
	header := "  " + pad("POOL", nameWidth) + fields
	var rows []string
	var note, detail string
	for j := m.list.top; j < min(len(pools), m.list.top+m.page()); j++ {
		p := pools[j]
		name, ratio := p.Name, "?"
		if p.Root != nil {
			name = p.Root.DisplayName()
			ratio = report.Ratio(model.Ratio(p.Root.Props["compressratio"].Value))
		}
		selected := j == m.list.at
		rows = append(rows, marker(selected)+nameCell(name, p.Name, "", nameWidth, selected)+poolFields(p, m.width))
		if selected {
			a := report.Allocations(p)
			note = fmt.Sprintf("Normal %s   Special %s   Dedup %s   Log %s", classSize(a, "normal"), classSize(a, "special"), classSize(a, "dedup"), classSize(a, "logs"))
			detail = fmt.Sprintf("Comp %s  Dedup %s  Overhead %s", ratio, report.Ratio(p.DedupRatio), report.Size(analyze.PoolGap(p)))
			if m.width < 90 {
				detail += "  Frag " + number(p.Fragmentation, "%") + "  Cap " + number(p.Capacity, "%")
			}
		}
	}
	if len(rows) == 0 {
		rows = append(rows, "No pools available")
	}
	summary := fmt.Sprintf("%d pools   %s", len(pools), known(m.inv.Version))
	if len(m.inv.Warnings) > 0 {
		summary += "   " + warning.Render(report.Text(strings.Join(m.inv.Warnings, "; ")))
	}
	return m.screen("Pools", summary, header, rows, note, detail, "↑↓ move  Enter open  i info  t snaps  o tree  A ARC  R refresh  ? help  q quit")
}
