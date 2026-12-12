package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/scan"
)

type filePanel struct {
	plan            scan.Plan
	tree            *scan.Tree
	dir             *scan.Node
	parents         []*scan.Node
	start           time.Time
	apparent, armed bool
}

// Drop the previous result for this dataset before a rescan, and avoid
// retaining a large tree while building another. Entry cost is approximate.
func (m *browser) trimFiles(guid string, limit int) {
	delete(m.scans, guid)
	for _, tree := range m.scans {
		limit -= 1 + tree.Root.Items
		if limit < 0 {
			clear(m.scans)
			break
		}
	}
}

func (m *browser) cacheFiles(t *scan.Tree) {
	if t.Incomplete {
		return
	}
	if m.scans == nil {
		m.scans = make(map[string]*scan.Tree)
	}
	m.trimFiles(t.GUID, scan.Limit-1-t.Root.Items)
	m.scans[t.GUID] = t
}

func (m *browser) openFiles(refresh bool) tea.Cmd {
	d := m.selected()
	if d == nil || d.Type != "filesystem" {
		m.notice = "Select a mounted filesystem"
		return nil
	}
	m.setPanel("Files")
	guid := d.Props["guid"].Value
	if t := m.scans[guid]; !refresh && t != nil && t.Dataset == d.Name &&
		t.Mount == d.Props["mountpoint"].Value && d.Props["mounted"].Value == "yes" {
		m.files = filePanel{tree: t, dir: t.Root, plan: t.Plan}
		m.files.dir.Sort(false)
		return nil
	}
	return m.background(func(ctx context.Context) result {
		p, err := scan.Prepare(ctx, m.collector.Runner, d.Name)
		if err == nil && p.GUID != guid {
			err = errors.New("dataset changed; refresh inventory first")
		}
		f := filePanel{}
		if err == nil {
			f.plan = p
		}
		return result{job: ctx, files: &f, err: err}
	})
}

func (m *browser) fileKey(k string) tea.Cmd {
	f := &m.files
	if k == "esc" || k == "q" {
		running := m.active != nil
		m.setPanel("")
		if running {
			m.notice = "File scan canceled"
		}
		return nil
	}
	if m.active != nil {
		return nil
	}
	if k == "R" {
		return m.openFiles(true)
	}
	if f.dir == nil {
		if k != "enter" || len(f.plan.Argv) == 0 || !m.filePlanFits() {
			return nil
		}
		m.notice = ""
		if f.plan.Heavy() && !f.armed {
			f.armed = true
			return nil
		}
		f.armed = false
		const budget = 64 << 20
		m.trimFiles(f.plan.GUID, budget/130)
		f.plan.Progress = new(atomic.Int64)
		f.start = time.Now()
		p := f.plan
		return m.background(func(ctx context.Context) result {
			next := filePanel{plan: p}
			tree, err := p.Run(ctx, m.collector.Runner)
			if err == nil {
				next.tree = tree
				next.dir = tree.Root
				next.dir.Sort(false)
			}
			return result{job: ctx, files: &next, err: err}
		})
	}
	var selected *scan.Node
	if m.detail.at > 0 {
		selected = f.dir.Children[m.detail.at-1]
	}
	switch k {
	case "a":
		f.apparent = !f.apparent
	case "enter", "right", "l":
		if selected != nil {
			if !selected.Dir {
				return nil
			}
			f.parents = append(f.parents, f.dir)
			f.dir = selected
			selected = nil
			break
		}
		fallthrough
	case "left", "backspace", "h":
		if len(f.parents) == 0 {
			m.setPanel("")
			return nil
		}
		i := len(f.parents) - 1
		selected = f.dir
		f.dir = f.parents[i]
		f.parents = f.parents[:i]
	default:
		m.detail.move(k, len(f.dir.Children)+1, m.page())
		return nil
	}
	f.dir.Sort(f.apparent)
	m.detail = cursor{}
	for i, n := range f.dir.Children {
		if selected == n {
			m.detail.at = i + 1
			break
		}
	}
	m.fit()
	return nil
}

func (m *browser) fileCommand() []string {
	// Break before the action, preserving every byte of the quoted words.
	a := m.files.plan.Argv
	command := report.Command(a...)
	width := max(1, m.width-2)
	if ansi.StringWidth(command) > width {
		for i, arg := range a {
			if arg == "-printf" || arg == "-exec" {
				command = report.Command(a[:i]...) + "\n" + report.Command(a[i:]...)
				break
			}
		}
	}
	return strings.Split(ansi.Hardwrap(command, width, true), "\n")
}

func (m *browser) filePlanFits() bool {
	lines := m.fileCommand()
	if m.width < 68 || m.height < 10 || len(lines)+2 > m.page() {
		return false
	}
	for _, line := range lines {
		if ansi.StringWidth(line) > m.width-2 {
			return false
		}
	}
	return true
}

func fileRatio(n *scan.Node) string {
	r := report.FileRatio(n)
	if r != nil && *r >= 999.995 {
		return ">999x"
	}
	return report.Ratio(r)
}

func (m *browser) filesView() string {
	f := m.files
	title := "Files  /  " + report.Text(m.selected().Name)
	if len(f.plan.Argv) == 0 && f.dir == nil {
		return m.screen(title, "", "", nil, "", "", "R retry", "Esc back")
	}
	if f.dir == nil {
		note := "Enter to scan · Esc back"
		if f.plan.Heavy() {
			note = "Enter twice to scan large or unknown size · Esc back"
		}
		if f.armed {
			note = warning.Render("Press Enter again to confirm · Esc back")
		}
		if !m.filePlanFits() {
			note = "Enlarge terminal to see the entire scan command"
		}
		if m.active != nil {
			note = "Esc back"
		}
		rows := append(m.fileCommand(), "", warning.Render("Read-only metadata walk · heavy I/O possible · 2M entry limit"))
		summary := "Referenced " + report.Size(f.plan.Referenced) + " · one filesystem · skips .zfs"
		return m.screen(title, summary, "SCAN COMMAND", rows[:min(len(rows), m.page())], note, "", "R refresh plan")
	}
	dir := f.dir
	if len(f.parents) > 0 {
		var path strings.Builder
		for _, p := range f.parents[1:] {
			path.WriteString(p.Name)
			path.WriteByte('/')
		}
		title += "/" + report.Text(path.String()+dir.Name)
	}
	summary := fmt.Sprintf("Alloc %s · Apparent %s · ~%s · %d items", report.Size(&dir.Allocated), report.Size(&dir.Apparent), fileRatio(dir), dir.Items)
	alloc, app := "ALLOCATED ↓", "APPARENT"
	if f.apparent {
		alloc, app = "ALLOCATED", "APPARENT ↓"
	}
	width := barWidth(m.width)
	header := "  " + pad("SPACE", width) + " " + cell(alloc, 11) + cell(app, 11) + cell("~RATIO", 7) + cell("ITEMS", 7)
	names := m.width - 2 - ansi.StringWidth(header)
	var rows []string
	detail := report.Text(f.tree.Mount)
	for i := m.detail.top; i < min(m.detail.top+m.page(), len(dir.Children)+1); i++ {
		sel := i == m.detail.at
		if i == 0 {
			rows = append(rows, marker(sel)+".. "+dim.Render("parent"))
			continue
		}
		n := dir.Children[i-1]
		name := report.Text(n.Name)
		if n.Dir {
			name += "/"
		} else if n.Duplicate {
			name += " [hard link]"
		}
		if sel {
			detail = name
			name = focus.Render(clip(name, names))
		}
		size, peak := n.Allocated, dir.Children[0].Allocated
		if f.apparent {
			size, peak = n.Apparent, dir.Children[0].Apparent
		}
		filled := int(float64(size) / float64(max(1, peak)) * float64(width))
		if size > 0 {
			filled = max(1, filled)
		}
		bar := accent.Render(strings.Repeat("█", filled)) + dim.Render(strings.Repeat("·", width-filled))
		items := "—"
		if n.Dir {
			items = fmt.Sprint(n.Items)
		}
		sizes := cell(report.Size(&n.Allocated), 11) + cell(report.Size(&n.Apparent), 11)
		rows = append(rows, marker(sel)+bar+" "+sizes+cell(fileRatio(n), 7)+cell(items, 7)+clip(name, names))
	}
	note := fmt.Sprintf("Scanned %s · %s · ~ratio includes holes", f.tree.Completed.Format("15:04:05 MST"), f.tree.Duration.Round(time.Millisecond))
	if f.tree.Incomplete {
		note = warning.Render(report.ScanWarning(f.tree))
	}
	return m.screen(title, summary, header+"NAME", rows, note, detail, "Enter open", "← up", "a size", "R rescan", "↑↓ move")
}
