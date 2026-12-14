package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/report"
)

const (
	poolPercentWidth = 90
	poolRatioWidth   = 104
	poolGapWidth     = 124
	poolClassesWidth = 172
)

func (m *browser) classSize(a map[string]*int64, key string) string {
	n, ok := a[key]
	if !ok && len(a) > 0 {
		return "—"
	}
	return m.size(n)
}

func (m *browser) poolFields(p *model.Pool, w int) string {
	health, size, alloc, free, frag, cap := "HEALTH", "SIZE", "ALLOC", "FREE", "FRAG", "CAP"
	ratio, dedup, over := "COMP", "DEDUP", "OVERHEAD"
	classes := []string{"NORMAL", "SPECIAL", "DEDUP CLASS", "LOG"}
	if p != nil {
		health = known(p.Health)
		size, alloc, free = m.size(p.Size), m.size(p.Allocated), m.size(p.Free)
		frag, cap = number(p.Fragmentation, "%"), number(p.Capacity, "%")
		ratio = "?"
		if p.Root != nil {
			ratio = report.Ratio(model.Ratio(p.Root.Props["compressratio"].Value))
		}
		dedup, over = report.Ratio(p.DedupRatio), m.size(analyze.PoolGap(p))
		totals := report.Allocations(p)
		for j, k := range []string{"normal", "special", "dedup", "logs"} {
			classes[j] = m.classSize(totals, k)
		}
	}
	fields := cell(health, 8) + cell(size, 11) + cell(alloc, 11) + cell(free, 11)
	if w >= poolPercentWidth {
		fields += cell(frag, 5) + cell(cap, 5)
	}
	if w >= poolRatioWidth {
		fields += cell(ratio, 7) + cell(dedup, 7)
	}
	if w >= poolGapWidth {
		fields += cell(over, 11)
	}
	if w >= poolClassesWidth {
		for _, s := range classes {
			fields += cell(s, 11)
		}
	}
	return fields
}

func (m *browser) poolsView() string {
	pools := m.inv.Pools
	fields := m.poolFields(nil, m.width)
	nameWidth := m.width - 4 - lipgloss.Width(fields)
	header := "  " + pad("POOL", nameWidth) + fields
	summary := fmt.Sprintf("%d pools   %s", len(pools), known(m.inv.Version))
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
		rows = append(rows, marker(selected)+nameCell(name, p.Name, "", nameWidth, selected)+m.poolFields(p, m.width))
		if selected {
			if devices := report.Auxiliary(p).Lines(); len(devices) > 0 {
				summary += "   ▶ " + strings.Join(devices, "  ")
			}
			if m.width < poolClassesWidth {
				a := report.Allocations(p)
				note = fmt.Sprintf("Normal %s   Special %s   Dedup %s   Log %s", m.classSize(a, "normal"), m.classSize(a, "special"), m.classSize(a, "dedup"), m.classSize(a, "logs"))
			}
			var extra []string
			if m.width < poolPercentWidth {
				extra = append(extra, "Frag "+number(p.Fragmentation, "%"), "Cap "+number(p.Capacity, "%"))
			}
			if m.width < poolRatioWidth {
				extra = append(extra, "Comp "+ratio, "Dedup "+report.Ratio(p.DedupRatio))
			}
			if m.width < poolGapWidth {
				extra = append(extra, "Overhead "+m.size(analyze.PoolGap(p)))
			}
			if m.width >= poolRatioWidth {
				extra = append(extra, "GUID "+known(p.GUID))
				if len(p.Vdevs) > 0 {
					extra = append(extra, fmt.Sprintf("Top-level vdevs %d", len(p.Vdevs)))
				}
			}
			detail = strings.Join(extra, "  ")
		}
	}
	if len(rows) == 0 {
		rows = append(rows, report.NoPools(m.metadata.Host))
	}
	if len(m.inv.Warnings) > 0 {
		summary += "   " + warning.Render(report.Text(strings.Join(m.inv.Warnings, "; ")))
	}
	return m.screen("Pools", summary, header, rows, note, detail, "↑↓ move", "Enter open", "i info", "t snaps", "M metadata", "R refresh", "o tree", "A ARC")
}
