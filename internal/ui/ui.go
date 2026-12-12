// Package ui implements the read-only, keyboard-driven ZFS browser.
package ui

import (
	"context"
	"fmt"
	"io"
	"path"
	"slices"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

type browser struct {
	ctx           context.Context
	collector     zfs.Collector
	work          sync.Mutex
	active        context.Context
	cancel        context.CancelFunc
	frame         int
	notice        string
	width, height int
	inv           *model.Inventory
	dir           string // empty at the pool list
	children      []*model.Dataset
	largest       int64
	order         string
	ascending     bool
	list, detail  cursor
	panel         string
	lines         []string
	help          bool
	exact         bool
	curve         *analyze.Curve
	points        map[int]analyze.Point
	peak          int64
}

type result struct {
	job       context.Context
	inventory *model.Inventory
	curve     *analyze.Curve
	err       error
}
type tick struct{ job context.Context }

func Run(ctx context.Context, c zfs.Collector, scope string, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	m := newBrowser(ctx, c, scope)
	_, err := tea.NewProgram(m, tea.WithAltScreen(), tea.WithContext(ctx), tea.WithOutput(out)).Run()
	// Bubble Tea does not join outstanding commands. Drain the active IO
	// before the CLI closes the SSH master or the recording directory.
	cancel()
	m.work.Lock()
	m.work.Unlock()
	return err
}

func newBrowser(ctx context.Context, c zfs.Collector, scope string) *browser {
	return &browser{ctx: ctx, collector: c, dir: scope, order: "s", width: 80, height: 24}
}

func (m *browser) Init() tea.Cmd { return m.start(nil) }

func pulse(ctx context.Context) tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg { return tick{ctx} })
}

func (m *browser) stop() {
	if m.active != nil {
		m.cancel()
		m.active = nil
	}
}

// A nil dataset requests a new inventory. Each command captures its own
// inputs; canceled jobs cannot replace the current view with stale results.
func (m *browser) start(d *model.Dataset) tea.Cmd {
	m.stop()
	ctx, cancel := context.WithCancel(m.ctx)
	m.active, m.cancel = ctx, cancel
	m.notice = ""
	m.curve, m.points, m.peak = nil, nil, 0
	exact := m.exact
	return tea.Batch(pulse(ctx), func() tea.Msg {
		m.work.Lock()
		defer m.work.Unlock()
		if ctx.Err() != nil {
			return nil
		}
		if d == nil {
			i, err := m.collector.Collect(ctx)
			return result{job: ctx, inventory: i, err: err}
		}
		curve, err := analyze.Reclaim(ctx, d, m.collector.DryRun, analyze.Options{Exact: exact})
		return result{job: ctx, curve: &curve, err: err}
	})
}

func (m *browser) finish(r result) {
	if r.job != m.active {
		return
	}
	m.stop()
	if r.err != nil {
		m.notice = r.err.Error()
		return
	}
	if r.curve != nil {
		m.curve = r.curve
		m.points = make(map[int]analyze.Point, len(r.curve.Points))
		for _, p := range r.curve.Points {
			m.points[p.N] = p
			if p.Marginal != nil {
				m.peak = max(m.peak, *p.Marginal)
			}
		}
		return
	}
	var focus string
	if d := m.selected(); d != nil {
		focus = d.Name
	}
	m.inv = r.inventory
	if m.dir != "" && m.inv.Datasets[m.dir] == nil {
		m.notice = fmt.Sprintf("Dataset %q not found", m.dir)
		m.dir = ""
	}
	m.open(m.dir, focus)
}

func (m *browser) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = max(1, v.Width), max(1, v.Height)
		m.panelLines()
		m.fit()
	case result:
		m.finish(v)
	case tick:
		if v.job == m.active {
			m.frame++
			return m, pulse(v.job)
		}
	case tea.KeyMsg:
		// Terminals can coalesce repeated keypresses in a single read.
		if v.Type == tea.KeyRunes && !v.Alt && !v.Paste && len(v.Runes) > 1 {
			var cmds []tea.Cmd
			for _, r := range v.Runes {
				cmds = append(cmds, m.key(string(r)))
				if r == 'q' {
					break
				}
			}
			return m, tea.Batch(cmds...)
		}
		return m, m.key(v.String())
	}
	return m, nil
}

func (m *browser) key(k string) tea.Cmd {
	switch k {
	case "q", "ctrl+c":
		m.stop()
		return tea.Quit
	case "?":
		m.help = !m.help
		return nil
	}
	if m.help {
		if k == "esc" {
			m.help = false
		}
		return nil
	}
	if k == "R" {
		m.panel = ""
		return m.start(nil)
	}
	if m.active != nil && m.panel != "Snapshots" {
		return nil
	}
	if m.inv == nil {
		return nil
	}
	if m.panel != "" {
		switch k {
		case "esc", "h", "left", "backspace":
			if k == "esc" && m.active != nil {
				m.stop()
				m.notice = "Dry run canceled"
				return nil
			}
			m.stop()
			m.panel = ""
			m.notice = ""
			m.curve = nil
			m.points = nil
		case "r", "x":
			if m.panel == "Snapshots" {
				if k == "x" {
					m.exact = !m.exact
				}
				return m.start(m.selected())
			}
		default:
			if m.panel == "Snapshots" {
				m.detail.move(k, len(m.selected().Snapshots), m.page())
			} else {
				m.detail.move(k, max(1, len(m.lines)-m.page()+1), m.page())
			}
		}
		return nil
	}
	d := m.selected()
	switch k {
	case "enter", "l", "right":
		if m.dir != "" && m.list.at == 0 {
			m.up()
		} else if d != nil {
			m.open(d.Name, "")
		}
	case "h", "left", "backspace", "esc":
		m.up()
	case "s", "n", "S", "C":
		if m.dir != "" {
			if m.order == k {
				m.ascending = !m.ascending
			} else {
				m.order, m.ascending = k, k == "n"
			}
			m.open(m.dir, d.Name)
		}
	case "i", "o", "t", "A":
		if d == nil && k != "A" {
			return nil
		}
		m.panel = map[string]string{"i": "Properties", "o": "Ancestry", "t": "Snapshots", "A": "ARC"}[k]
		m.detail = cursor{}
		m.notice = ""
		m.exact = false
		m.panelLines()
	default:
		m.list.move(k, m.count(), m.page())
	}
	return nil
}

func (m *browser) count() int {
	if m.dir == "" {
		return len(m.inv.Pools)
	}
	return len(m.children) + 1
}

// On the .. row, details describe the directory itself (including leaves).
func (m *browser) selected() *model.Dataset {
	if m.inv == nil {
		return nil
	}
	if m.dir == "" {
		if len(m.inv.Pools) == 0 {
			return nil
		}
		return m.inv.Pools[m.list.at].Root
	}
	if m.list.at == 0 {
		return m.inv.Datasets[m.dir]
	}
	return m.children[m.list.at-1]
}

func (m *browser) open(dir, focus string) {
	m.dir = dir
	m.list = cursor{}
	m.children = nil
	m.largest = 0
	if dir == "" {
		for j, p := range m.inv.Pools {
			if p.Name == focus {
				m.list.at = j
			}
		}
	} else {
		m.children = slices.Clone(m.inv.Datasets[dir].Children)
		sortChildren(m.children, m.order, m.ascending)
		if len(m.children) > 0 && focus != dir {
			m.list.at = 1
		}
		for j, d := range m.children {
			if d.Name == focus {
				m.list.at = j + 1
			}
			if used := d.Props.Number("used"); used != nil {
				m.largest = max(m.largest, *used)
			}
		}
	}
	m.fit()
}

func (m *browser) up() {
	if m.dir == "" {
		return
	}
	parent := path.Dir(m.dir)
	if m.inv.Datasets[parent] == nil {
		parent = ""
	}
	m.open(parent, m.dir)
}

func (m *browser) page() int { return max(1, m.height-6) }
func (m *browser) fit() {
	if m.inv == nil {
		return
	}
	m.list.move("", m.count(), m.page())
	if m.panel == "Snapshots" {
		m.detail.move("", len(m.selected().Snapshots), m.page())
	} else {
		m.detail.at = min(m.detail.at, max(0, len(m.lines)-m.page()))
	}
}

type cursor struct{ at, top int }

func (c *cursor) move(key string, count, page int) {
	switch key {
	case "up", "k":
		c.at--
	case "down", "j":
		c.at++
	case "pgup":
		c.at -= page
	case "pgdown":
		c.at += page
	case "home", "g":
		c.at = 0
	case "end", "G":
		c.at = count - 1
	}
	c.at = max(0, min(c.at, count-1))
	c.top = max(0, min(c.top, c.at, count-page), c.at-page+1)
}
