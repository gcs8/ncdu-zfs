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
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

type MetadataOptions struct {
	Host         string
	Sudo, Replay bool
}

type metadataPanel struct {
	pool         *model.Pool
	plan         *zfs.MetadataPlan
	data         *report.MetadataReport
	end, started time.Time
	armed, how   bool
}

func (m *browser) openMetadata() tea.Cmd {
	name, _, _ := strings.Cut(m.dir, "/")
	if name == "" {
		name = m.focusID()
	}
	for _, p := range m.inv.Pools {
		if p.Name == name {
			m.setPanel("Metadata")
			m.meta.pool = p
			return m.planMetadata(true)
		}
	}
	m.notice = "No pool selected"
	return nil
}

// Only read an existing capture or query zpool. A cached command is
// evidence, never a plan for execution.
func (m *browser) planMetadata(useCache bool) tea.Cmd {
	panel, opt, c := m.meta, m.metadata, m.collector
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
	p.data, p.end, p.plan = &r, capture.End, nil
	return nil
}

// Only the second Enter reaches this path. Revalidate both identity and
// argv before committing to the expensive read.
func (m *browser) runMetadata() tea.Cmd {
	m.meta.armed = false
	m.meta.started = time.Now()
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
		capture, err := c.RunMetadata(ctx, plan, opt.Host)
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
			}
		}
		return out
	})
}

func (m *browser) metadataKey(k string) tea.Cmd {
	p := &m.meta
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
		if k == "h" || k == "?" {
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
	return fmt.Sprintf("Running zdb · elapsed %s · Esc cancels", time.Since(p.started).Truncate(time.Second))
}

func (p metadataPanel) lines(w int) []string {
	if p.plan != nil {
		if p.plan.Unavailable != "" {
			return strings.Split(warning.Render(ansi.Wrap(report.Text(p.plan.Unavailable), w, "")), "\n")
		}
		lines := []string{bold.Render(report.Command(p.plan.Argv...)), "",
			warning.Render("Read-only: reads every block pointer in the pool."),
			"Can take minutes to hours and cause heavy I/O on large pools."}
		if len(p.plan.Argv) > 0 && p.plan.Argv[0] != "sudo" {
			lines = append(lines, "Usually requires root. Use --sudo for non-interactive sudo -n.")
		}
		return lines
	}
	if p.data == nil {
		return nil
	}
	var lines []string
	for _, line := range report.MetadataLines(p.data.Metadata, w, p.how) {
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
	p := m.meta
	title := "Metadata  /  " + report.Text(p.pool.Name)
	summary := "Pool allocated: " + report.Size(p.pool.Allocated)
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
			note = "Traversal in progress. Esc to cancel."
		}
	} else if p.plan == nil && p.data != nil {
		summary = fmt.Sprintf("%s · capture age %s · %s", p.data.Source, time.Since(p.end).Round(time.Second), p.end.Local().Format("2006-01-02 15:04:05 MST"))
		if p.how {
			header = "How these figures are calculated"
		} else {
			header = "Space and allocation classes"
		}
		hints = []string{"r re-run", "↑↓ scroll", "PgUp PgDn page", "Esc back"}
		if m.width < 120 && !p.how {
			note = "Wider terminal shows raw mirror columns"
		}
		detail = dim.Render(fmt.Sprintf("Lines %d–%d of %d", m.detail.at+1, min(len(m.lines), m.detail.at+m.page()), len(m.lines)))
	}
	if m.metadata.Host != "" {
		summary += " · " + report.Text(m.metadata.Host)
	}
	start := min(m.detail.at, len(m.lines))
	return m.screen(title, summary, header, m.lines[start:min(start+m.page(), len(m.lines))], note, detail, hints...)
}
