// Package ui implements the read-only, keyboard-driven ZFS browser.
package ui

import (
	"context"
	"fmt"
	"io"
	"path"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

type browser struct {
	ctx           context.Context
	collector     zfs.Collector
	idle          chan struct{} // single token: collection and reclaim share the runner
	collecting    bool
	active        context.Context
	cancel        context.CancelFunc
	frame         int
	notice        string
	width, height int
	inv           *model.Inventory
	dir           string // empty at the pool list
	rows          []datasetRow
	largest       int64
	order         string
	ascending     bool
	list, detail  cursor
	panel         string
	lines         []string
	help          bool
	helpScroll    cursor
	exact         bool
	curve         *analyze.Curve
	points        map[int]analyze.Point
	peak          int64
	snapNameWidth int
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
	<-m.idle
	return err
}

func newBrowser(ctx context.Context, c zfs.Collector, scope string) *browser {
	idle := make(chan struct{}, 1)
	idle <- struct{}{}
	return &browser{idle: idle, ctx: ctx, collector: c, dir: scope, order: "s", width: 80, height: 24}
}

func (m *browser) Init() tea.Cmd { return m.start(nil) }

func pulse(ctx context.Context) tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg { return tick{ctx} })
}

func (m *browser) stop() {
	if m.active != nil {
		m.cancel()
		m.active = nil
		m.collecting = false
	}
}

// A nil dataset requests a new inventory. Each command captures its own
// inputs; canceled jobs cannot replace the current view with stale results.
func (m *browser) start(d *model.Dataset) tea.Cmd {
	m.stop()
	ctx, cancel := context.WithCancel(m.ctx)
	m.active, m.cancel = ctx, cancel
	m.notice = ""
	m.collecting = d == nil
	if !m.collecting {
		m.curve, m.points, m.peak = nil, nil, 0
	}
	exact := m.exact
	return tea.Batch(pulse(ctx), func() tea.Msg {
		select {
		case <-ctx.Done():
			return nil
		case <-m.idle:
		}
		defer func() { m.idle <- struct{}{} }()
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
	focus := m.focusID()
	m.inv = r.inventory
	if m.dir != "" && m.inv.Datasets[m.dir] == nil {
		missing := m.dir
		m.open("", "")
		m.setPanel("")
		m.notice = fmt.Sprintf("Dataset %q not found", missing)
		return
	}
	m.open(m.dir, focus)
	// Never silently retarget an open panel if the selected dataset vanished.
	if m.panel != "ARC" && (focus != m.focusID() || m.selected() == nil) {
		m.setPanel("")
	} else {
		m.setPanel(m.panel)
	}
}

func (m *browser) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		reflow := v.Width != m.width && m.panel == "Properties"
		m.width, m.height = max(1, v.Width), max(1, v.Height)
		if reflow {
			m.panelLines()
		}
		m.scrollHelp("")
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
				if r == 'q' && cmds[len(cmds)-1] != nil {
					break
				}
			}
			return m, tea.Batch(cmds...)
		}
		return m, m.key(v.String())
	}
	return m, nil
}

func (m *browser) setPanel(panel string) {
	// Dry runs belong to the panel. Inventory refresh belongs to the browser.
	if !m.collecting {
		m.stop()
	}
	m.panel = panel
	m.detail = cursor{}
	m.exact = false
	m.curve, m.points, m.lines = nil, nil, nil
	m.notice = ""
	m.panelLines()
}

var panels = map[string]string{"i": "Properties", "o": "Ancestry", "t": "Snapshots", "A": "ARC"}

func (m *browser) key(k string) tea.Cmd {
	if k == "ctrl+c" || k == "q" && !m.help && m.panel == "" {
		m.stop()
		return tea.Quit
	}
	if k == "?" {
		m.help = !m.help
		m.helpScroll = cursor{}
		return nil
	}
	if m.help {
		if k == "esc" || k == "q" || m.panel != "" && panels[k] == m.panel {
			m.help = false
			return nil
		}
		if panels[k] == "" {
			m.scrollHelp(k)
			return nil
		}
		m.help = false
	}
	if m.collecting {
		if k == "q" {
			m.setPanel("")
		} else if k == "esc" {
			m.stop()
			m.notice = "Refresh canceled"
		}
		return nil
	}
	if k == "R" {
		return m.start(nil)
	}
	if m.inv == nil {
		return nil
	}
	if k == "esc" && m.active != nil {
		m.stop()
		m.notice = "Dry run canceled"
		return nil
	}
	m.notice = ""
	d := m.selected()
	if panel, ok := panels[k]; ok {
		if panel == m.panel {
			panel = ""
		}
		if d != nil || k == "A" {
			m.setPanel(panel)
		}
		return nil
	}
	if m.panel != "" {
		switch k {
		case "esc", "q", "h", "left", "backspace":
			m.setPanel("")
		case "r", "x":
			if m.panel == "Snapshots" {
				if k == "x" {
					m.exact = !m.exact
				}
				return m.start(d)
			}
		default:
			count := max(1, len(m.lines)-m.page()+1)
			if m.panel == "Snapshots" {
				count = len(d.Snapshots)
			}
			m.detail.move(k, count, m.page())
		}
		return nil
	}
	switch k {
	case "enter", "l", "right":
		switch {
		case m.dir != "" && m.list.at == 0:
			m.up()
		case d == nil:
			return nil
		case m.dir != "" && m.rows[m.list.at-1].part == snapshots:
			m.setPanel("Snapshots")
		case m.dir != "" && (m.rows[m.list.at-1].part != "" || len(d.Children) == 0):
			m.setPanel("Properties")
		default:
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
			m.sortRows(m.focusID())
		}
	default:
		m.list.move(k, m.count(), m.page())
	}
	return nil
}

func (m *browser) count() int {
	if m.dir == "" {
		return len(m.inv.Pools)
	}
	return len(m.rows) + 1
}

// The parent row and the space breakdown rows describe the open dataset.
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
	return m.rows[m.list.at-1].dataset
}

func (m *browser) focusID() string {
	if m.inv == nil {
		return ""
	}
	if m.dir == "" && len(m.inv.Pools) > 0 {
		return m.inv.Pools[m.list.at].Name
	}
	if m.dir != "" && m.list.at > 0 {
		return m.rows[m.list.at-1].id()
	}
	return m.dir
}

func (m *browser) open(dir, focus string) {
	m.dir = dir
	m.list = cursor{}
	m.rows = nil
	m.largest = 0
	if dir == "" {
		for j, p := range m.inv.Pools {
			if p.Name == focus {
				m.list.at = j
				break
			}
		}
		m.list.move("", m.count(), m.page())
		return
	}
	m.rows = directoryRows(m.inv.Datasets[dir])
	for _, row := range m.rows {
		if row.used != nil {
			m.largest = max(m.largest, *row.used)
		}
	}
	m.sortRows(focus)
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
