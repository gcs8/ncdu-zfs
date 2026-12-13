package ui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/report"
)

type setup struct {
	preferences
	cursor
	message string
}

var panelKeys = map[string]string{"W": "waterfall", "V": "topology", "T": "timeline", "B": "bands"}
var panelLabels = map[string]string{
	"waterfall": "W  Space waterfall", "topology": "V  Vdev topology",
	"timeline": "T  Snapshot timeline", "bands": "B  Block-size bands", "arc": "A  ARC",
}

func (p preferences) enabled(id string) bool {
	return (p.Advanced || id == "arc") && slices.Contains(p.Panels, id) && (id != "bands" || p.ShowZDB)
}

func (m *browser) loadPreferences() {
	p, err := loadConfig()
	m.prefs = p
	m.configError = ""
	if err != nil {
		m.configError = "F2: " + err.Error()
	}
}

func (m *browser) openSetup() {
	p := m.prefs
	p.Panels = slices.Clone(p.Panels)
	p.Columns.Datasets = slices.Clone(p.Columns.Datasets)
	m.setup = &setup{preferences: p, message: m.configError}
}

func toggle(ids []string, id string) []string {
	if i := slices.Index(ids, id); i >= 0 {
		return slices.Delete(ids, i, i+1)
	}
	return append(ids, id)
}

// Show every choice even when hidden, keeping the selected item fixed while
// its position in the table changes.
func (s *setup) rows() []string {
	check := func(on bool) string {
		if on {
			return "[x]"
		}
		return "[ ]"
	}
	rows := []string{
		"Advanced views      " + check(s.Advanced),
		"Show opt-in zdb     " + check(s.ShowZDB),
		"Units               " + strings.ToUpper(s.Units),
		"Theme               " + s.Theme,
		fmt.Sprintf("Refresh interval    %d s   (1–60 seconds)", s.Refresh),
		"Live meters (L)     " + check(s.Live) + "   requires advanced views",
		"Treemap             " + check(s.Treemap) + "   Tab switches to the dataset list",
	}
	for _, id := range panelIDs {
		label := panelLabels[id]
		if id == "bands" && !s.ShowZDB {
			label = "Block-size bands (zdb hidden)"
		}
		rows = append(rows, "Panel               "+check(slices.Contains(s.Panels, id))+"  "+label)
	}
	for _, id := range columnIDs {
		i := slices.Index(s.Columns.Datasets, id)
		pos := "off"
		if i >= 0 {
			pos = fmt.Sprintf("%3d", i+1)
		}
		if id == "name" {
			pos += " (required)"
		}
		rows = append(rows, fmt.Sprintf("Dataset column      %-6s %s", strings.ToUpper(id), pos))
	}
	return rows
}

const firstPanel = 7

func (s *setup) section() int {
	if s.at < firstPanel {
		return 0
	}
	if s.at < firstPanel+len(panelIDs) {
		return 1
	}
	return 2
}

func (m *browser) setupKey(k string) {
	s := m.setup
	switch k {
	case "esc", "q":
		m.setup = nil
		return
	case "s", "enter":
		if k == "s" {
			if err := s.save(); err != nil {
				s.message = err.Error()
				return
			}
			m.configError = ""
		}
		if m.prefs.Treemap != s.Treemap {
			m.listOnly = false
		}
		m.prefs = s.preferences
		m.setup = nil
		m.notice = m.configError
		return
	case "d":
		p := defaults()
		switch s.section() {
		case 0:
			p.Panels, p.Columns = s.Panels, s.Columns
			s.preferences = p
		case 1:
			s.Panels = p.Panels
		case 2:
			s.Columns = p.Columns
		}
		return
	case "left", "right":
		step := 1
		if k == "left" {
			step = -1
		}
		starts := [...]int{0, firstPanel, firstPanel + len(panelIDs)}
		s.at = starts[(s.section()+step+len(starts))%len(starts)]
		return
	case " ", "+", "-":
	default:
		s.move(k, len(s.rows()), m.page())
		return
	}
	delta := 1
	if k == "-" {
		delta = -1
	}
	switch s.at {
	case 0:
		s.Advanced = !s.Advanced
	case 1:
		s.ShowZDB = !s.ShowZDB
	case 2:
		if s.Units == "iec" {
			s.Units = "si"
		} else {
			s.Units = "iec"
		}
	case 3:
		s.Theme = themes[(slices.Index(themes, s.Theme)+delta+len(themes))%len(themes)]
	case 4:
		s.Refresh = min(60, max(1, s.Refresh+delta))
	case 5:
		s.Live = !s.Live
	case 6:
		s.Treemap = !s.Treemap
	default:
		i := s.at - firstPanel
		if i < len(panelIDs) {
			s.Panels = toggle(s.Panels, panelIDs[i])
			return
		}
		id := columnIDs[i-len(panelIDs)]
		cols := s.Columns.Datasets
		if k == "+" || k == "-" {
			j := slices.Index(cols, id)
			next := j + delta
			if j >= 0 && next >= 0 && next < len(cols) {
				cols[j], cols[next] = cols[next], cols[j]
			}
		} else if id != "name" {
			s.Columns.Datasets = toggle(cols, id)
		}
	}
}

func (m *browser) setupView() string {
	s := m.setup
	rows := s.rows()
	s.move("", len(rows), m.page())
	for i := range rows {
		if i != s.at {
			rows[i] = "  " + rows[i]
		}
	}
	rows[s.at] = "▶ " + focus.Render(rows[s.at])
	rows = rows[s.top:min(len(rows), s.top+m.page())]
	note := "Local only  ·  d reset section  ·  +/- reorder  ·  Esc discard"
	if s.message != "" {
		note = warning.Render(report.Text(s.message))
	}
	sections := []string{"Display", "Panels", "Columns"}
	i := s.section()
	sections[i] = "[" + sections[i] + "]"
	return m.screen("F2  /  Setup", "← → section    ↑ ↓ field    Space or +/- change", strings.Join(sections, "    "), rows, note, "Preview: "+report.Units(s.Units).Size(new(int64(1<<30)))+"    Settings never authorize a traversal.")
}
