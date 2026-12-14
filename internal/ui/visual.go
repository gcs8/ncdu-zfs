package ui

import (
	"fmt"
	"math"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

func (m *browser) openVisual(id string) tea.Cmd {
	p := m.selectedPool()
	if p == nil {
		return nil
	}
	m.setPanel(id)
	if id == "bands" {
		m.lines = nil
		m.meta.pool = p
		return m.planMetadata(true)
	}
	if id == "timeline" {
		return m.ensurePanelDetails()
	}
	return nil
}

func bar(value, scale *int64, w int) string {
	if w < 1 {
		return ""
	}
	if value == nil || scale == nil || *value < 0 || *scale < *value {
		return pad("?", w)
	}
	n := 0
	if *value > 0 {
		n = max(1, int(math.Round(float64(*value)/float64(*scale)*float64(w))))
	}
	return strings.Repeat("█", n) + dim.Render(strings.Repeat("·", w-n))
}

func (m *browser) waterfall(p *model.Pool, d *model.Dataset) []string {
	var lines []string
	if c := analyze.NormalCapacity(p); c != nil {
		lines = append(lines,
			fmt.Sprintf("Normal leaves %s  →  top SIZE %s", m.size(&c.Raw), m.size(&c.Top)),
			fmt.Sprintf("~ RAIDZ parity %s   pad %s   (128 KiB model)", m.size(&c.Parity), m.size(&c.Padding)),
			fmt.Sprintf("~ Deflated %s   slop %s   (stock, no embedded log)", m.size(&c.Deflated), m.size(&c.Slop)))
	} else {
		lines = append(lines, "Normal geometry unavailable · parity, padding and slop unknown")
	}
	lines = append(lines, "", bold.Render("Pool accounting  /  "+known(p.Name)))
	width := max(1, min(42, m.width-40))
	row := func(label string, n *int64, graph string) {
		lines = append(lines, pad(label, 21)+cell(m.size(n), 12)+"  "+graph)
	}
	var root *int64
	if p.Root != nil {
		root = p.Root.Props.Number("used")
	}
	row("Pool ALLOC", p.Allocated, bar(p.Allocated, p.Size, width))
	row("Root USED", root, bar(root, p.Size, width))
	row("ALLOC − root USED", analyze.PoolGap(p), "")
	s := analyze.Breakdown(d.Props)
	lines = append(lines, "", bold.Render("Dataset  /  "+known(d.Name)))
	row("USED", s.Used, bar(s.Used, s.Used, width))
	// Cumulative endpoints keep four rounded ranges on one common axis.
	// Do not stack an incomplete or inconsistent partition.
	var used int64
	left := 0
	for _, part := range []struct {
		label string
		n     *int64
	}{{"own data", s.Dataset}, {"snapshots", s.Snapshots}, {"children", s.Children}, {"refreservation", s.Reservation}} {
		graph := "?"
		if s.Gap != nil && *s.Gap == 0 {
			used += *part.n
			right := int(math.Round(float64(used) / float64(max(1, *s.Used)) * float64(width)))
			graph = strings.Repeat("·", left) + strings.Repeat("█", right-left) + strings.Repeat("·", width-right)
			if right == left && *part.n > 0 {
				at := min(left, width-1)
				graph = strings.Repeat("·", at) + "▏" + strings.Repeat("·", width-at-1)
			}
			left = right
		}
		row("  "+part.label, part.n, graph)
	}
	row("  unaccounted", s.Gap, "")
	lines = append(lines, "AVAIL "+m.size(d.Props.Number("available"))+"   quota "+m.limit(d, "quota")+"   reservation "+m.limit(d, "reservation"))
	return lines
}

// Reserve the same class and metric columns on group and leaf rows.
func (m *browser) vdevWidth() int { return max(1, m.width-62) }

func (m *browser) topology(p *model.Pool) []string {
	totals := model.ClassSpaceByName(p.Vdevs)
	var lines []string
	var walk func(*model.Vdev, int, bool)
	walk = func(v *model.Vdev, depth int, last bool) {
		name := known(v.Name)
		if len(v.Children) > 0 {
			name += fmt.Sprintf(" ×%d", len(v.Children))
		}
		if depth > 0 {
			branch := "├─ "
			if last {
				branch = "└─ "
			}
			lines = append(lines, pad("", 9)+pad(strings.Repeat("  ", min(8, depth-1))+branch+name, m.vdevWidth())+cell(known(v.Health), 9))
		} else {
			pct, delta := "?", "?"
			val, sz := v.Allocated, v.Size
			if v.AuxiliaryClass() != "" {
				pct, delta = "—", "—"
			} else if val != nil && sz != nil && *sz > 0 {
				used := 100 * float64(*val) / float64(*sz)
				pct = fmt.Sprintf("%.1f%%", used)
				c := totals[v.Class]
				if c.Size != nil && c.Allocated != nil && *c.Size > 0 {
					delta = fmt.Sprintf("%+.1f", used-100*float64(*c.Allocated)/float64(*c.Size))
				}
			}
			lines = append(lines, pad(known(v.Class), 9)+pad(name, m.vdevWidth())+cell(known(v.Health), 9)+cell(m.size(sz), 11)+cell(m.size(val), 11)+cell(pct, 7)+cell(delta, 7))
		}
		for i, child := range v.Children {
			walk(child, depth+1, i == len(v.Children)-1)
		}
	}
	for _, v := range p.Vdevs {
		walk(v, 0, true)
	}
	if len(lines) == 0 {
		return []string{"Topology unavailable"}
	}
	return lines
}

func (m *browser) timeline(d *model.Dataset) []string {
	points := m.history[d]
	var maxHeld int64
	for _, p := range points {
		if p.Marginal != nil {
			maxHeld = max(maxHeld, *p.Marginal)
		}
	}
	if len(d.Snapshots) == 0 {
		if d.SnapsPending {
			switch {
			case m.loading:
				return []string{"Loading snapshots…"}
			case m.loadFailed:
				return []string{"Snapshot load failed (reopen to retry)"}
			default:
				return []string{"Snapshots not loaded (reopen to load)"}
			}
		}
		return []string{"No snapshots in inventory"}
	}
	first, last := d.Snapshots[0].Creation, d.Snapshots[len(d.Snapshots)-1].Creation
	var lines []string
	for i, s := range d.Snapshots {
		held := points[i+1].Marginal
		name := "@" + report.Text(s.ShortName())
		if s.UserRefs == nil {
			name = "[holds ?] " + name
		} else if *s.UserRefs > 0 {
			name = "[hold " + number(s.UserRefs, "") + "] " + name
		}
		axis := pad("?", 10)
		if first != nil && last != nil && s.Creation != nil && *first <= *s.Creation && *s.Creation <= *last {
			at := int(math.Round(8 * float64(*s.Creation-*first) / float64(max(1, *last-*first))))
			axis = strings.Repeat("─", at) + "●" + strings.Repeat("─", 8-at) + " "
		}
		lines = append(lines, axis+pad(creation(s.Creation, false), 17)+cell(m.size(s.Used), 11)+cell(m.size(held), 11)+bar(held, &maxHeld, 6)+"  "+name)
		for _, clone := range s.Clones {
			lines = append(lines, "                   └ clone → "+known(clone))
		}
	}
	return lines
}

func (m *browser) blockBands(d *model.Dataset) []string {
	if m.meta.data == nil {
		if m.active != nil {
			return nil
		}
		if m.metadata.Replay {
			return []string{"Host captures unavailable during replay."}
		}
		return []string{"No local metadata capture. Open M separately to review a plan."}
	}
	hist := m.meta.data.Blocks.Histogram
	limit := d.Props.Number("special_small_blocks")
	var lines []string
	value := func(x zfs.Distribution) int64 {
		switch m.bandMode {
		case 1:
			return x.Count
		case 2:
			return x.Cumulative
		}
		return x.Size
	}
	var peak int64
	for _, b := range hist {
		peak = max(peak, value(b.Physical), value(b.Logical), value(b.Allocated))
	}
	for _, b := range hist {
		mark := "  "
		if limit != nil && *limit >= b.Size && *limit < b.Size*2 {
			mark = "▶ "
		}
		row := mark + cell(m.size(&b.Size), 11)
		for _, dist := range []zfs.Distribution{b.Physical, b.Logical, b.Allocated} {
			v := value(dist)
			str := m.size(&v)
			if m.bandMode == 1 {
				str = fmt.Sprint(v)
			}
			row += cell(str, 11) + bar(&v, &peak, m.bandWidth()) + " "
		}
		lines = append(lines, row)
	}
	return lines
}

func (m *browser) bandWidth() int { return max(1, min(18, (m.width-55)/3)) }
