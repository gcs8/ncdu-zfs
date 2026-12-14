package ui

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

// An overlay owns its own cursor, never the file stack or snapshot marks.
type inspector struct {
	census              censusPanel
	d                   *model.Dataset
	scope               zfs.BlockScope
	label, allocation   string
	tab, reviewed       int
	scroll              cursor
	plan                zfs.BlockPlan
	data                *zfs.BlockReport
	armed, cached, deep bool
}

var inspectorTabs = []string{"Info", "Blocks", "Encoding", "Placement", "Age"}

func (m *browser) openInspector() tea.Cmd {
	d, pool := m.selected(), m.selectedPool()
	if d == nil || pool == nil {
		return nil
	}
	s := zfs.BlockScope{Pool: pool.Name, PoolGUID: pool.GUID, Name: d.Name, GUID: d.Props["guid"].Value,
		Volume: d.Type == "volume", Host: m.metadata.Host, Build: m.inv.Version, Sudo: m.metadata.Sudo}
	label, allocated := d.Name, m.size(d.Props.Number("referenced"))
	switch m.panel {
	case "Snapshots":
		if m.detail.at >= len(d.Snapshots) {
			return nil
		}
		snap := d.Snapshots[m.index(m.detail.at)]
		s.Name = snap.Name
		s.GUID = snap.GUID
		label = s.Name
		allocated = m.size(snap.Referenced)
	case "Files":
		f := m.files
		if f.dir == nil || m.detail.at == 0 || m.detail.at > len(f.dir.Children) {
			return nil
		}
		s.Tree = f.tree
		s.Parents = append(slices.Clone(f.parents), f.dir)
		s.Node = f.dir.Children[m.detail.at-1]
		label = s.Node.Name
		allocated = m.size(&s.Node.Allocated)
	}
	m.notice = ""
	m.inspector = &inspector{d: d, scope: s, label: report.Text(label), allocation: allocated}
	return m.ensureDetails(d, true, false, false)
}

func (m *browser) inspectorKey(k string) tea.Cmd {
	p := m.inspector
	if k == "ctrl+c" {
		m.stop()
		m.inspector = nil
		return tea.Quit
	}
	if k == "esc" || k == "q" || k == "i" {
		m.notice = ""
		if m.active != nil {
			wasLoading := m.loading
			m.stop()
			if wasLoading {
				m.notice = "Load canceled"
			} else if p.tab == censusTab {
				p.census = censusPanel{}
				p.armed = false
				p.scroll = cursor{}
				p.reviewed = 0
				m.notice = "Canceled · no new result"
			} else {
				p.reset()
				m.notice = "Canceled · no new result"
			}
		} else {
			m.inspector = nil
		}
		return nil
	}
	if m.active != nil {
		return nil
	}
	if k != "enter" {
		p.armed = false
	}
	if p.tab == censusTab && (k == "r" || k == "o" || k == "l" || k == "enter") {
		return m.censusKey(k)
	}
	switch k {
	case "r":
		p.reset()
		return m.blockJob(true)
	case "tab", "right", "shift+tab", "left", "1", "2", "3", "4", "5", "6":
		step := 1
		if k == "shift+tab" || k == "left" {
			step = -1
		}
		n := len(p.tabs())
		if k == "6" && n == censusTab {
			return nil
		}
		p.tab = (p.tab + step + n) % n
		if len(k) == 1 {
			p.tab = int(k[0] - '1')
		}
		p.scroll = cursor{}
		p.reviewed = 0
		m.notice = ""
		if p.tab == censusTab {
			if len(p.census.plan.Command()) == 0 {
				return m.censusJob("plan")
			}
			return nil
		}
		if p.tab > 0 && p.data == nil {
			p.tab = 1
			if len(p.plan.Commands) == 0 {
				return m.blockJob(false)
			}
		}
	case "enter":
		if p.tab != 1 || p.data != nil || len(p.plan.Commands) == 0 || m.width < 68 || m.height < 18 {
			return nil
		}
		rows := m.inspectorLines()
		if p.reviewed+m.page() < len(rows) || p.scroll.at+m.page() < len(rows) {
			m.notice = "Page through every command first"
			return nil
		}
		m.notice = ""
		if !p.armed {
			p.armed = true
			return nil
		}
		p.armed = false
		return m.blockJob(false)
	default:
		rows := m.inspectorLines()
		p.scroll.move(k, max(1, len(rows)-m.page()+1), m.page())
		if p.scroll.at <= p.reviewed+m.page() {
			p.reviewed = max(p.scroll.at, p.reviewed)
		}
	}
	return nil
}

func (p *inspector) reset() {
	p.plan = zfs.BlockPlan{}
	p.data = nil
	p.tab = 1
	p.armed = false
	p.cached = false
	p.deep = false
	p.scroll = cursor{}
	p.reviewed = 0
}

func (m *browser) blockJob(refresh bool) tea.Cmd {
	next, c := *m.inspector, m.collector
	next.scroll = cursor{}
	next.reviewed = 0
	return m.background(func(ctx context.Context) result {
		out := result{job: ctx, inspector: &next}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		switch {
		case len(next.plan.Commands) == 0:
			next.plan, out.err = c.PlanBlocks(ctx, next.scope)
			if out.err == nil && !refresh {
				next.data, out.err = next.plan.CachedBlocks()
				next.cached = next.data != nil
			}
		case !next.deep:
			next.plan, out.err = c.SizeBlocks(ctx, next.plan)
			next.deep = out.err == nil
		default:
			next.data, out.err = c.ReadBlocks(ctx, next.plan)
			if out.err == nil && ctx.Err() == nil {
				if err := next.plan.SaveBlocks(next.data); err != nil {
					out.err = fmt.Errorf("not cached: %w", err)
				}
			}
		}
		if out.err != nil && next.data == nil {
			next.plan = zfs.BlockPlan{}
			next.deep = false
		}
		return out
	})
}

func (m *browser) inspectorView() string {
	p := m.inspector
	rows := m.inspectorLines()
	start := min(p.scroll.at, len(rows))
	end := min(len(rows), start+m.page())
	var tabs []string
	for i, k := range p.tabs() {
		if i == p.tab {
			k = "[" + k + "]"
		}
		tabs = append(tabs, k)
	}
	title := "Inspect / " + p.label
	header := "Current properties · Tab to preview block reads"
	if p.scope.Node == nil {
		header = "Current properties · 2 blocks · 6 object counts and lists"
	}
	note := "Read only · no implicit zdb"
	detail := fmt.Sprintf("Lines %d–%d / %d", min(start+1, end), end, len(rows))
	if p.tab == censusTab {
		header, note = m.censusHeading(len(rows), end)
	} else if p.tab > 0 && p.data == nil {
		header = "Sizing · object rows + MOS topology"
		if p.deep {
			header = "Block pointers · selected object batches"
		}
		note = "Enter twice to run · Esc cancels"
		if len(p.plan.Commands) == 0 {
			note = "r to prepare a new plan"
		} else if m.height < 18 {
			note = "Enlarge terminal to confirm"
		} else if end < len(rows) || p.reviewed+m.page() < len(rows) {
			note = "Review every command · Page Down"
		} else if p.armed {
			note = warning.Render("Confirm read-only I/O: press Enter again")
		}
	} else if p.data != nil && p.tab > 0 {
		d := p.data
		src := "Observed"
		if p.cached {
			src = "Cached"
		}
		coverage := "selected"
		if d.Selected < d.Eligible {
			coverage = "SAMPLE"
		}
		header = fmt.Sprintf("%s %s · %s %d/%d · %d BPs", src, localStamp(d.At),
			coverage, d.Selected, d.Eligible, d.Summary.Pointers)
		note = "Observed references · not exclusive ownership or reclaim"
	}
	return m.screen(title, strings.Join(tabs, "  "), header, rows[start:end], note, detail)
}

func (m *browser) inspectorLines() []string {
	p := m.inspector
	s := p.scope
	if p.tab == censusTab {
		return m.censusLines()
	}
	if p.tab == 0 {
		rows := []string{report.Text(s.Name) + " · " + p.allocation, "GUID " + report.Text(s.GUID)}
		if n := s.Node; n != nil {
			rows = append(rows, fmt.Sprintf("Object %d · device %d · %d descendants", n.Inode, n.Device, n.Items))
		}
		if s.Volume {
			rows = append(rows, "Zvol payload object 1 · volsize "+m.size(p.d.Props.Number("volsize")))
		}
		if s.Name != p.d.Name || s.Node != nil {
			rows = append(rows, "Current dataset properties (not snapshot settings)")
		}
		return append(rows, m.properties(p.d, m.width-2)...)
	}
	if p.data != nil {
		return m.blockRows(p)
	}
	if len(p.plan.Commands) == 0 {
		return []string{"No inspection result."}
	}
	host := s.Host
	if host == "" {
		host = "local"
	}
	rows := []string{"Host: " + report.Text(host), "Pool GUID " + report.Text(s.PoolGUID) + " · target GUID " + report.Text(s.GUID),
		"Target: " + p.label + " · referenced/allocated " + p.allocation}
	if p.deep {
		n, _ := p.plan.Table.Estimate()
		label := "Selected"
		if len(p.plan.Table.Rows) < p.plan.Eligible {
			label = "SAMPLE"
		}
		rows = append(rows, fmt.Sprintf("%s %d/%d objects · estimate ≤ %d pointers", label, len(p.plan.Table.Rows), p.plan.Eligible, n))
	} else {
		rows = append(rows, "First: verify top IDs and size objects. No full BP read yet.")
		switch {
		case s.Node != nil:
			rows = append(rows, fmt.Sprintf("Eligible: %d · select up to 1,024 by size stratum", p.plan.Eligible))
		case s.Volume:
			rows = append(rows, "Zvol payload: object 1")
		default:
			rows = append(rows, "Objset table: up to 65,536 file/directory candidates")
		}
	}
	rows = append(rows,
		"Read-only · live state can change · heavy I/O and RAM possible.",
		"Private names, xattrs and targets discarded. No raw recording.",
		"30 s · 64 MiB · 250,000 pointers · Esc cancels.")
	for _, argv := range p.plan.Commands {
		rows = append(rows, "", report.Command(argv...))
	}
	var lines []string
	for _, l := range rows {
		lines = append(lines, strings.Split(ansi.Hardwrap(l, max(1, m.width-2), true), "\n")...)
	}
	return lines
}

func (m *browser) blockRows(p *inspector) []string {
	d := p.data
	s := d.Summary
	size := m.slabBytes
	var rows []string
	add := func(format string, args ...any) { rows = append(rows, fmt.Sprintf(format, args...)) }
	switch p.tab {
	case 1:
		rows = append(rows, "LEVEL    COUNT       LOGICAL      PHYSICAL     DVA ASIZE")
		total := func(name string, t block.Totals) {
			if t.Count > 0 {
				add("%-6s %7d %13s %13s %13s", name, t.Count, size(t.Logical), size(t.Physical), size(t.Allocated))
			}
		}
		for i, v := range s.Levels {
			total(fmt.Sprintf("L%d", i), v.Totals)
		}
		total("Dir", s.Directories)
		total("Spill", s.Spill)
		add("Embedded %d · hole BPs %d · redacted %d · gang %d", s.Embedded, s.Holes, s.Redacted, s.Gang)
		if p.scope.Volume {
			add("Zvol capacity %s · data object 1", m.size(p.d.Props.Number("volsize")))
		} else if s.FileBytes == 0 && s.Generations == 0 {
			add("File lengths / logical gaps: unavailable")
		} else {
			add("Known lengths %s · inferred gaps ≥ %s", size(s.FileBytes), size(s.GapBytes))
		}
		add("Objects %d · generations printed %d · skipped %d", s.Objects, s.Generations, s.Skipped)
		add("Other objset bookkeeping excluded: %d", d.Other)
		prop := "recordsize"
		if p.scope.Volume {
			prop = "volblocksize"
		}
		add("L0 payload sizes vs current %s %s", prop, m.size(p.d.Props.Number(prop)))
		for i, n := range s.Sizes {
			if n > 0 {
				add("≤ %12s  %9d", size(1<<i), n)
			}
		}
	case 2:
		for i, l := range s.Levels {
			if l.Count == 0 {
				continue
			}
			add("L%d · aggregate L/P %.2f×", i, float64(l.Logical)/float64(l.Physical))
			for _, key := range slices.Sorted(maps.Keys(l.Codecs)) {
				add("  %-19s %d", report.Text(key), l.Codecs[key])
			}
			for j, n := range l.Ratios {
				if n > 0 {
					add("  %-19s %d", []string{"<1×", "1–<2×", "2–<4×", "4–<8×", "8–<16×", "16–<32×", "32–<64×", "≥64×"}[j], n)
				}
			}
		}
		if len(rows) == 0 {
			add("No observed payload or indirect codecs")
		}
	case 3:
		add("TOP  CLASS        L0 DVAs      ASIZE   META DVAs      ASIZE")
		for _, id := range slices.Sorted(maps.Keys(s.Top)) {
			v := s.Top[id]
			class := d.Classes[id]
			if class == "" {
				class = "unresolved"
			}
			add("%3d  %-11s %8d %11s %9d %11s", id, report.Text(class),
				v.Data.Count, size(v.Data.Allocated), v.Metadata.Count, size(v.Metadata.Allocated))
		}
		add("Copies: single %d · double %d · triple %d", s.Copies[1], s.Copies[2], s.Copies[3])
		add("Same-top ditto %d · gang %d · embedded %d", s.Ditto, s.Gang, s.Embedded)
		add("BP dedup set %d · clear %d · BRT shared ?", s.Dedup, s.Unique)
		origin := ""
		if p.d.Origin != nil {
			origin = p.d.Origin.Name
		} else if v := p.d.Props["origin"].Value; v != "" && v != "-" {
			origin = v
		}
		if origin != "" {
			add("Dataset clone of %s", report.Text(origin))
		}
		add("Metadata = indirect, directory and spill. No mirror expansion.")
		add("A clear dedup bit does not establish exclusive ownership.")
	case 4:
		add("L0 logical birth TXG · not time or ownership")
		if s.Boundary == 0 {
			add("No verified newest snapshot TXG")
		} else {
			add("Newest snapshot TXG %d", s.Boundary)
			for i, name := range []string{"Before", "At", "After"} {
				add("%-8s %10d %14s", name, s.Relative[i].Count, size(s.Relative[i].Logical))
			}
			if n := s.Levels[0].Logical; n != 0 {
				add("Before: %.2f%% of observed L0 bytes · sharing indicator", 100*float64(s.Relative[0].Logical)/float64(n))
			}
		}
		for i, t := range s.Birth {
			if t.Count > 0 {
				add("TXG %d…%d   %d   %s", uint64(1)<<i, (uint64(2)<<i)-1, t.Count, size(t.Logical))
			}
		}
	}
	return rows
}
