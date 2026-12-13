package ui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/report"
)

var mapHelp = []string{
	"Treemap  /  Dataset inventory", "",
	"↑ ↓ / k j     Previous / next tile in sort order",
	"Home / End    First / last tile",
	"Enter / →     Open child, or show a group or bucket in the list",
	"Backspace / ← Up one level",
	"Tab           Switch between map and list, keeping focus",
	"s n C         USED area; sort by size, name or compression",
	"S             Snapshot bytes per dataset (not recursive)",
	"F2            Setup     ? close help     q quit from map",
}

func (m *browser) showMap() bool {
	return m.prefs.Treemap && !m.listOnly && m.dir != "" && m.inv != nil && m.panel == "" && m.setup == nil
}

type treemap struct {
	tiles         []tile
	basis         string
	zero, unknown int
	excess        bool
}

func (m *browser) datasetMap() treemap {
	tm := treemap{basis: "USED"}
	if m.order == "S" {
		tm.basis = "SNAP"
	}
	used := m.inv.Datasets[m.dir].Props.Number("used")
	var rest int64
	if used != nil {
		rest = *used
	}
	items := make([]tile, 0, len(m.rows)+1)
	// directoryRows already contains just the immediate children and
	// exclusive buckets. Never count descendants again at this level.
	for i, r := range m.rows {
		size := r.used
		if m.order == "S" {
			if r.part != "" && r.part != snapshots {
				continue
			}
			size = r.snap
		}
		switch {
		case size == nil:
			tm.unknown++
		case *size == 0:
			tm.zero++
		default:
			items = append(items, tile{row: i + 1, size: *size})
			if m.order != "S" && used != nil {
				if *size > rest {
					tm.excess = true
				}
				rest = max(0, rest-*size)
			}
		}
	}
	if m.order != "S" && rest > 0 {
		items = append(items, tile{size: rest})
	}
	tm.tiles = layout(items, m.width-2, m.page(), m.list.at)
	return tm
}

// The list cursor is the sole focus. Grouped rows retain their original
// identity through a sort, resize, descent/ascent or switch back to the list.
func (m *browser) mapKey(k string) bool {
	if m.width < 68 || m.height < 10 {
		return k != "q" && k != "ctrl+c"
	}
	switch k {
	case "?", "q", "ctrl+c", "f2", "s", "S", "n", "C", "R":
		return false // shared browser keys
	}
	m.notice = ""
	switch k {
	case "h", "esc", "left", "backspace":
		m.up()
	case "tab":
		m.listOnly = true
	case "enter", "right", "l", "up", "k", "down", "j", "home", "end", "g", "G", "pgup", "pgdown":
		tiles := m.datasetMap().tiles
		at := slices.IndexFunc(tiles, func(t tile) bool { return t.row == m.list.at })
		if k == "enter" || k == "right" || k == "l" {
			if at < 0 || tiles[at].smaller > 0 || m.list.at == 0 || m.rows[m.list.at-1].part != "" {
				m.listOnly = true
			} else {
				m.open(m.selected().Name, "")
			}
		} else if len(tiles) > 0 {
			c := cursor{at: at}
			c.move(k, len(tiles), m.page())
			m.list.at = tiles[c.at].row
			m.list.move("", m.count(), m.page())
		}
	default:
		m.notice = "Tab for dataset list and inspection keys"
	}
	return true
}

func (m *browser) tileLabel(t tile) (string, string) {
	name := "[residual]"
	if t.smaller > 0 {
		name = fmt.Sprintf("%d smaller", t.smaller)
	} else if t.row > 0 {
		name = report.Text(m.rows[t.row-1].name)
	}
	if t.size < 0 {
		return name, "overflow"
	}
	return name, m.size(&t.size)
}

func (m *browser) treemapView() string {
	tm := m.datasetMap()
	dir := m.inv.Datasets[m.dir]
	title := "Treemap  /  " + report.Text(m.dir)
	arrow := "↓"
	if m.ascending {
		arrow = "↑"
	}
	summary := fmt.Sprintf("Area: %s   Sort: %s%s   %d zero   %d unknown", tm.basis, sortLabel(m.order), arrow, tm.zero, tm.unknown)
	header := "Children + own buckets   Parent USED " + m.size(dir.Props.Number("used"))
	if tm.excess {
		header = "Rows exceed parent USED; area relative to visible values"
	}
	if m.order == "S" {
		header = "Snapshots per dataset, including this parent (non-recursive)"
	}
	note := "No positive sizes to draw. Tab for the dataset list."
	if len(tm.tiles) > 0 {
		note = "Not sized: " + report.Text(m.focusID())
	}
	detail := "Tab for list and inspection   s n S C sort   R refresh"
	lines := make([]strings.Builder, m.page())
	// Left subtree before right means each scanline is built left to right,
	// even when adjacent tiles have different heights.
	for _, t := range tm.tiles {
		name, size := m.tileLabel(t)
		selected := m.list.at == t.row
		border := "─"
		mark := " "
		if selected {
			border, mark = "═", "▶"
			note = "▶ " + size + "  " + name
			if t.smaller > 0 {
				detail = "Enter locates in list: " + report.Text(m.focusID())
			}
		}
		w := t.box.Dx() - 2
		edge := strings.Repeat(border, w)
		for y := t.box.Min.Y; y < t.box.Max.Y; y++ {
			var line string
			switch y - t.box.Min.Y {
			case 0:
				line = "┌" + edge + "┐"
			case 1:
				line = "│" + mark + pad(name, w-1) + "│"
			case 2:
				line = "│ " + pad(size, w-1) + "│"
			case t.box.Dy() - 1:
				line = "└" + edge + "┘"
			default:
				line = "│" + strings.Repeat(" ", w) + "│"
			}
			lines[y].WriteString(line)
		}
	}
	rows := make([]string, len(lines))
	for i := range lines {
		rows[i] = lines[i].String()
	}
	return m.screen(title, summary, header, rows, note, detail)
}
