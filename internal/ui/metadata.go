package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zdbcache"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

type MetadataOptions struct {
	Host         string
	Sudo, Replay bool
}

type metadataPanel struct {
	placement    placementPanel
	pool         *model.Pool
	plan         *zfs.MetadataPlan
	progress     *runner.BlockProgress
	cacheNote    string
	data         *report.MetadataReport
	end, started time.Time
	armed, how   bool
	tab          string
	units        report.Units
}

func (m *browser) selectedPool() *model.Pool {
	name, _, _ := strings.Cut(m.dir, "/")
	if name == "" {
		name = m.focusID()
	}
	for _, p := range m.inv.Pools {
		if p.Name == name {
			return p
		}
	}
	return nil
}

func (m *browser) openMetadata() tea.Cmd {
	p := m.selectedPool()
	if p == nil {
		m.notice = "No pool selected"
		return nil
	}
	m.setPanel("Metadata")
	m.meta.pool = p
	m.meta.units = report.Units(m.prefs.Units)
	if m.prefs.Advanced {
		m.meta.tab = "observed"
	}
	return m.planMetadata(true)
}

// Only read an existing capture or query zpool. A cached command is
// evidence, never a plan for execution.
func (m *browser) planMetadata(useCache bool) tea.Cmd {
	panel, opt, c := m.meta, m.metadata, m.collector
	cacheOnly := m.panel == "bands"
	panel.plan = nil
	panel.how = false
	panel.armed = false
	return m.background(func(ctx context.Context) result {
		out := result{job: ctx, meta: &panel}
		p := panel.pool
		if useCache && !opt.Replay {
			capture, err := zfs.LatestCapture(p.GUID, opt.Host)
			if err != nil {
				out.err = fmt.Errorf("cache: %w", err)
				return out
			}
			if capture != nil {
				out.err = panel.analyze(capture, "cache")
				return out
			}
		}
		if cacheOnly {
			return out
		}
		plan, err := c.PlanMetadata(ctx, p.Name, opt.Sudo)
		if err != nil {
			out.err = err
			return out
		}
		if plan.GUID != p.GUID {
			out.err = fmt.Errorf("pool GUID changed; press R to refresh")
			return out
		}
		panel.plan = &plan
		return out
	})
}

func (p *metadataPanel) analyze(capture *zfs.Capture, source string) error {
	r := report.MetadataReport{Pool: p.pool.Name, Source: source}
	if err := r.Analyze(capture); err != nil {
		return err
	}
	if note := r.Blocks.AllocationWarning(); note != "" {
		r.Warnings = append(r.Warnings, note)
	}
	p.data, p.end, p.plan = &r, capture.End, nil
	p.cacheNote = ""
	return nil
}

// Only the second Enter reaches this path. Revalidate both identity and
// argv before committing to the expensive read.
func (m *browser) runMetadata() tea.Cmd {
	m.meta.armed = false
	m.meta.started = time.Now()
	m.meta.progress = new(runner.BlockProgress)
	panel, opt, c := m.meta, m.metadata, m.collector
	return m.background(func(ctx context.Context) result {
		panel.started = time.Time{}
		out := result{job: ctx, meta: &panel}
		plan, err := c.PlanMetadata(ctx, panel.pool.Name, opt.Sudo)
		if err != nil {
			out.err = err
			return out
		}
		if plan.GUID != panel.plan.GUID || !slices.Equal(plan.Argv, panel.plan.Argv) {
			panel.plan = nil
			out.err = fmt.Errorf("pool or command changed; press R to refresh")
			return out
		}
		capture, err := c.RunMetadata(runner.WithBlockProgress(ctx, panel.progress), plan, opt.Host)
		if err != nil {
			out.err = err
			return out
		}
		source := "live"
		if opt.Replay {
			source = "replay"
		}
		if err = panel.analyze(capture, source); err != nil {
			out.err = err
			return out
		}
		if !opt.Replay && ctx.Err() == nil {
			if err = capture.Save(plan.GUID); err != nil {
				out.err = fmt.Errorf("result not cached: %w", err)
			} else {
				panel.cacheNote = zdbcache.SudoNote()
			}
		}
		return out
	})
}

func (m *browser) metadataKey(k string) tea.Cmd {
	p := &m.meta
	if p.placement.open {
		return m.placementKey(k)
	}
	switch {
	case k == "M" || k == "q" || k == "left" || k == "backspace":
		m.setPanel("")
	case k == "esc":
		switch {
		case m.active != nil:
			m.stop()
			p.started = time.Time{}
			m.notice = "Metadata request canceled"
		case p.plan != nil && p.data != nil:
			m.notice = ""
			p.plan = nil
			m.panelLines()
		default:
			m.setPanel("")
		}
	case m.active != nil:
		return nil
	case k == "p":
		return m.planPlacement(true)
	case k == "r":
		return m.planMetadata(false)
	case k == "?" && (p.plan != nil || p.data == nil):
		m.help = true
		m.helpScroll = cursor{}
	case p.plan != nil:
		if k != "enter" || len(p.plan.Argv) == 0 || !m.planFits() {
			return nil
		}
		if p.armed {
			return m.runMetadata()
		}
		m.notice = ""
		p.armed = true
	case p.data != nil:
		if k == "tab" && p.tab != "" {
			if p.tab == "observed" {
				p.tab = "sizing"
			} else {
				p.tab = "observed"
			}
			p.how = false
			m.detail = cursor{}
			m.panelLines()
		} else if k == "h" || k == "?" {
			p.how = !p.how
			m.detail = cursor{}
			m.panelLines()
		} else {
			m.detail.move(k, max(1, len(m.lines)-m.page()+1), m.page())
		}
	}
	return nil
}

func (p metadataPanel) status() string {
	if p.started.IsZero() {
		return "Checking metadata plan and cache…"
	}
	if p.placement.open {
		return fmt.Sprintf("Placement · %s · elapsed %s · Esc cancels", p.placement.progress.Status(), report.Duration(time.Since(p.started)))
	}
	return fmt.Sprintf("Running zdb · elapsed %s · Esc cancels", report.Duration(time.Since(p.started)))
}

func (p metadataPanel) lines(w int) []string {
	if p.placement.open {
		return p.placementLines(w)
	}
	if p.plan != nil {
		if p.plan.Unavailable != "" {
			return strings.Split(warning.Render(ansi.Wrap(report.Text(p.plan.Unavailable), w, "")), "\n")
		}
		lines := []string{bold.Render(report.Command(p.plan.Argv...)), "",
			warning.Render("Read-only: reads every block pointer in the pool."),
			"Can take hours and cause heavy I/O.",
			p.units.SpecialHint(model.ClassSpaceByName(p.pool.Vdevs))}
		lines = append(lines, strings.Split(ansi.Wrap(report.RuntimeHint, w, ""), "\n")...)
		if p.data != nil && p.data.Duration > 0 {
			lines = append(lines, "Previous traversal: "+report.Duration(p.data.Duration))
		}
		if len(p.plan.Argv) > 0 && p.plan.Argv[0] != "sudo" {
			lines = append(lines, "Usually requires root. Use --sudo for non-interactive sudo -n.")
		}
		return lines
	}
	if p.data == nil {
		return nil
	}
	var lines []string
	if p.cacheNote != "" {
		lines = append(lines, strings.Split(ansi.Wrap(report.Text(p.cacheNote), w, ""), "\n")...)
	}
	if p.data.Duration > 0 {
		lines = append(lines, "Traversal duration: "+report.Duration(p.data.Duration))
	}
	if p.tab == "observed" && !p.how {
		z := p.data.Blocks
		lines = append(lines, fmt.Sprintf("Walk: %d BPs · ASIZE %s", z.Total.Count, p.units.Size(&z.Total.ASize)))
		if p.pool.Allocated != nil {
			delta := *p.pool.Allocated - z.Total.ASize
			lines = append(lines, "Pool ALLOC − walk ASIZE: "+p.units.Size(&delta)+" (different scopes and times)")
		}
		classes := report.Allocations(p.pool)
		for _, k := range []string{"normal", "special", "dedup", "logs"} {
			if n, ok := classes[k]; ok {
				lines = append(lines, "  inventory "+k+": "+p.units.Size(n))
			}
		}
	}
	for _, line := range p.units.MetadataLines(p.data.Metadata, w, p.how, p.tab) {
		line = ansi.Wrap(line, w, "")
		switch {
		case strings.HasPrefix(line, "Top metadata"), strings.HasPrefix(line, "Limit "), strings.HasPrefix(line, "Metadata:"):
			line = accent.Render(line)
		case strings.HasPrefix(line, "Warning:"):
			line = warning.Render(line)
		}
		lines = append(lines, strings.Split(line, "\n")...)
	}
	return lines
}

func (m *browser) planFits() bool {
	if m.width < 68 || len(m.lines) > m.page() {
		return false
	}
	for _, line := range m.lines {
		if ansi.StringWidth(line) > m.width-2 {
			return false
		}
	}
	return true
}

func (m *browser) metadataView() string {
	if m.meta.placement.open {
		return m.placementView()
	}
	p := m.meta
	title := "Metadata  /  " + report.Text(p.pool.Name)
	summary := "Pool allocated: " + m.size(p.pool.Allocated)
	header, note, detail := "", "", ""
	hints := []string{"Esc back"}
	if p.plan == nil && p.data == nil && m.active == nil {
		hints = []string{"r plan", "Esc back"}
	}
	if p.plan != nil && len(p.plan.Argv) > 0 {
		header = "Traversal command"
		note = "Press Enter twice to run · Esc to cancel"
		if !m.planFits() {
			note = "Enlarge terminal to see the full plan before confirming"
		} else if p.armed {
			note = warning.Render("Confirm heavy I/O: press Enter again to run · Esc to cancel")
		}
		if !p.started.IsZero() {
			note = p.progress.Status()
		}
	} else if p.plan == nil && p.data != nil {
		summary = fmt.Sprintf("%s · capture age %s · %s", p.data.Source, report.Duration(time.Since(p.end)), localStamp(p.end))
		if p.how {
			header = "How these figures are calculated"
		} else {
			header = "Space and allocation classes"
		}
		hints = []string{"r re-run", "↑↓ scroll", "PgUp PgDn page", "Esc back"}
		if p.tab != "" && !p.how {
			header = "[Observed]     Size a special mirror     Tab switch"
			if p.tab == "sizing" {
				header = " Observed     [Size a special mirror]    Tab switch"
			} else {
				note = "Pool ALLOC " + m.size(p.pool.Allocated) + " · class totals do not measure metadata"
			}
		}
		if m.width < 120 && !p.how && p.tab != "observed" {
			note = "Wider terminal shows raw mirror columns"
		}
		detail = dim.Render(fmt.Sprintf("Lines %d–%d of %d", m.detail.at+1, min(len(m.lines), m.detail.at+m.page()), len(m.lines)))
	}
	if m.metadata.Host != "" {
		summary += " · " + report.Text(m.metadata.Host)
	}
	start := min(m.detail.at, len(m.lines))
	return m.screen(title, summary, header, m.lines[start:min(start+m.page(), len(m.lines))], note, detail, append([]string{"p placement"}, hints...)...)
}
