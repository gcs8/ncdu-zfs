package ui

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

type poolPanel struct {
	slabPage, group                 int
	pool                            *model.Pool
	plan                            zfs.EvidencePlan
	data                            *zfs.Evidence
	flag                            string
	ordinal                         int
	armed, running, cached, refresh bool
	status                          []string
}

var evidenceKeys = map[string]string{
	"z": "-i", "Z": "-ii", "H": block.CommandHistory, "I": "-h",
	"c": "-C", "u": "-u", "l": "-l", "b": "-lu", "f": "-dddd",
	"1": "-m", "2": "-mm", "d": "-D", "D": "-DD", "t": "-T", "T": "-TT",
}

func (m *browser) evidenceKey(k string) tea.Cmd {
	p := &m.evidence
	if k != "enter" {
		p.armed = false
	}
	if k == "esc" || k == "q" || k == "E" {
		if m.active != nil {
			m.stop()
			m.notice = "Evidence request canceled"
			*p = poolPanel{pool: p.pool}
			m.detail = cursor{}
			m.panelLines()
		} else {
			m.setPanel("")
		}
		return nil
	}
	if m.active != nil {
		return nil
	}
	if p.data != nil && p.data.Allocator != nil && (k == "tab" || k == "shift+tab" || k == "[" || k == "]" || k == "left" || k == "right") {
		if k == "tab" || k == "shift+tab" {
			step := 1
			if k == "shift+tab" {
				step = -1
			}
			p.slabPage = (p.slabPage + step + len(slabPages)) % len(slabPages)
			// Only the selected vdev has reconstructed bins.
			if p.flag == "-mmm" && p.slabPage == 2 {
				p.slabPage += step
			}
		} else {
			n := len(p.data.Allocator.Vdevs)
			step := 1
			if k == "[" || k == "left" {
				step = -1
			}
			p.group = (p.group + step + n) % n
		}
		m.notice = ""
		m.detail = cursor{}
		m.panelLines()
		return nil
	}
	if flag := evidenceKeys[k]; flag != "" {
		if flag == "-h" && p.flag != block.CommandHistory {
			m.notice = "Open command history (H) first"
			return nil
		}
		if flag == "-ii" && (p.flag != "-i" || p.data == nil || p.cached) {
			m.notice = "Read a live header first (z, then r if cached)"
			return nil
		}
		if flag == "-DD" && (p.flag != "-D" || p.data == nil) {
			m.notice = "Run d for a fresh DDT summary first"
			return nil
		}
		return m.prepareEvidence(flag, 0, true)
	}
	switch k {
	case "3":
		if p.data == nil || p.flag != "-m" && p.flag != "-mm" {
			m.notice = "Select a vdev in a fresh 1 or 2 summary first"
			return nil
		}
		if p.data.At.Before(m.summarySince) {
			m.notice = "Older than inventory; refresh this summary with r"
			return nil
		}
		return m.prepareEvidence("-mmm", p.group, true)
	case "s":
		// The existing bounded status reader reports the kernel view. Never
		// infer active removal from an enabled feature or a historical uberblock.
		panel := poolPanel{pool: p.pool}
		*p = panel
		m.detail = cursor{}
		m.lines = nil
		c := m.collector
		return m.background(func(ctx context.Context) result {
			sample, err := c.Meter(ctx, zfs.Maintenance, panel.pool.Name, false)
			if err == nil {
				panel.status = sample.Status
			}
			return result{job: ctx, evidence: &panel, err: err}
		})
	case "r":
		if p.flag != "" {
			return m.prepareEvidence(p.flag, p.ordinal, false)
		}
	case "[", "]":
		if n := len(p.plan.Leaves); n > 1 {
			step := 1
			if k == "[" {
				step = -1
			}
			return m.prepareEvidence(p.flag, (p.ordinal+step+n)%n, true)
		}
	case "enter":
		if p.running || p.data != nil || p.plan.Query.Flag == "" || !m.planFits() {
			return nil
		}
		if p.armed {
			return m.runEvidence()
		}
		m.notice = ""
		p.armed = true
	default:
		if p.data != nil && p.data.Allocator != nil && p.slabPage == 0 {
			m.detail.move(k, len(p.data.Allocator.Vdevs[p.group].Slabs), m.slabHeight())
		} else if p.data != nil || p.flag == "" {
			m.detail.move(k, max(1, len(m.lines)-m.page()+1), m.page())
		}
	}
	return nil
}

func (m *browser) prepareEvidence(flag string, ordinal int, cache bool) tea.Cmd {
	previous := m.evidence
	ds := m.selected()
	if flag == "-i" && ds == nil {
		m.notice = "Select a dataset first"
		return nil
	}
	panel := poolPanel{pool: previous.pool, flag: flag, ordinal: ordinal, refresh: !cache}
	if (flag != "-DD" && flag != "-ii") || previous.data == nil {
		m.evidence = panel
		m.detail = cursor{}
		m.lines = nil
	}
	m.notice = ""
	opts, c, build := m.metadata, m.collector, m.inv.Version
	return m.background(func(ctx context.Context) result {
		out := result{job: ctx, evidence: &panel}
		p := panel.pool
		request := zfs.EvidencePlan{
			Host: opts.Host, Build: build,
			DedupRatio: p.Props["dedupratio"].Value, TableSize: p.Props["dedup_table_size"].Value,
			Query: runner.Inspection{Pool: p.Name, GUID: p.GUID, Sudo: opts.Sudo, Flag: flag},
		}
		var plan zfs.EvidencePlan
		var err error
		switch {
		case flag == "-i":
			request.Dataset, request.DatasetGUID, request.Volume = ds.Name, ds.Props["guid"].Value, ds.Type == "volume"
			plan, err = c.PlanEvidence(ctx, request, 0)
		case flag == "-ii":
			if previous.plan.Query.Flag == "-ii" {
				plan, err = c.PlanEvidence(ctx, previous.plan, 0)
				if err == nil {
					err = plan.Query.CheckIntentCounts()
				}
			} else {
				plan, err = c.PlanIntentCounts(ctx, previous.plan, previous.data)
			}
			if err != nil && previous.data != nil {
				out.evidence = &previous
			}
		case flag == "-DD":
			switch {
			case previous.flag == "-D":
				plan, err = c.PlanHistogram(ctx, previous.plan, previous.data)
			case previous.plan.Query.Flag == "-DD":
				plan, err = c.PlanEvidence(ctx, previous.plan, 0)
				if err == nil {
					err = plan.Query.CheckHistogram()
				}
			default:
				err = fmt.Errorf("run d for a fresh summary first")
			}
			if err != nil && previous.data != nil {
				out.evidence = &previous
			}
		case flag == "-mmm" && previous.flag == "-mmm":
			if previous.plan.Query.Flag != "-mmm" {
				out.err = fmt.Errorf("return to summary 1 or 2 and select a vdev")
				return out
			}
			plan, err = c.PlanEvidence(ctx, previous.plan, ordinal)
			if err == nil {
				err = plan.Query.CheckBudget()
			}
		case flag == "-mmm":
			plan, err = c.PlanRebuild(ctx, previous.plan, previous.data.At, ordinal)
			if err != nil {
				out.evidence = &previous
			}
		default:
			plan, err = c.PlanEvidence(ctx, request, ordinal)
		}
		if err != nil {
			if (flag == "-D" || flag == "-T" || flag == "-TT") && (previous.flag == "" || previous.data != nil) {
				out.evidence = &previous
			}
			out.err = err
			return out
		}
		panel.plan = plan
		if cache && flag != "-dddd" {
			panel.data, out.err = plan.Cached()
			panel.cached = panel.data != nil
		}
		return out
	})
}

func (m *browser) runEvidence() tea.Cmd {
	m.evidence.armed = false
	m.evidence.running = true
	panel, c := m.evidence, m.collector
	return m.background(func(ctx context.Context) result {
		panel.running = false
		out := result{job: ctx, evidence: &panel}
		data, objects, err := c.RunEvidence(ctx, panel.plan)
		if err != nil {
			panel.plan = zfs.EvidencePlan{}
			out.err = err
			return out
		}
		if len(objects.IDs()) > 0 {
			// Directory lookup is not consent for the resolved objects. Never
			// authorize an object read from cached IDs, even after a restart.
			panel.plan.Query.Objects = objects
			if panel.refresh {
				return out
			}
			panel.data, out.err = panel.plan.Cached()
			panel.cached = panel.data != nil
			return out
		}
		panel.data = data
		if ctx.Err() == nil {
			if err := panel.plan.Save(data); err != nil {
				out.err = fmt.Errorf("not cached: %w", err)
			}
		}
		return out
	})
}

func (m *browser) evidenceLines() []string {
	p := m.evidence
	if p.pool == nil {
		return nil
	}
	if p.status != nil {
		rows := []string{poolState(p.pool, m.size), "Kernel status · absent lines are not proof of completion"}
		for _, line := range p.status {
			rows = append(rows, strings.Split(ansi.Wrap(report.Text(line), max(1, m.width-2), ""), "\n")...)
		}
		return rows
	}
	if p.flag == "" {
		rows := []string{"Kernel inventory · no device read", poolState(p.pool, m.size), "1 slabs   2 stored histogram   Select a vdev before 3", logKeys}
		rows = append(rows, m.sharingInventory()...)
		if p.pool.Props["cachefile"].Value == "none" {
			rows = append(rows, "cachefile=none: zdb unavailable; device discovery disabled.")
		}
		return append(rows, featureRows(p.pool, nil)...)
	}
	if p.data != nil {
		if p.data.Allocator != nil {
			return m.slabLines()
		}
		if p.data.Logs != nil {
			return m.logRows()
		}
		if p.data.Sharing != nil {
			return m.sharingRows()
		}
		return p.rows()
	}
	if p.plan.Query.Flag == "" {
		return nil
	}
	q := p.plan.Query
	a, err := q.Argv()
	if err != nil {
		return []string{"Cannot validate plan"}
	}
	host := p.plan.Host
	if host == "" {
		host = "local"
	}
	rows := []string{"Host: " + report.Text(host), "Pool GUID " + q.GUID + "  ·  ALLOC " + m.size(p.pool.Allocated)}
	if q.Logs() {
		rows = append(rows, "Build: "+report.Text(p.plan.Build))
		if p.plan.Dataset != "" {
			rows = append(rows, "Dataset GUID "+p.plan.DatasetGUID)
		}
	}
	if len(p.plan.Leaves) > 0 {
		rows = append(rows, fmt.Sprintf("Data leaf %d/%d · GUID %s · [ ] select", p.ordinal+1, len(p.plan.Leaves), q.Leaf.GUID))
		rows = append(rows, p.leafNotes()...)
	}
	rows = append(rows, "", "Exact command:")
	rows = append(rows, report.Command(a...))
	if q.Flag != block.CommandHistory {
		rows = append(rows, "", "Read-only raw devices · active pool state can change.")
	}
	if q.Allocator() || q.Sharing() {
		rows = append(rows, "zdb may use GiB of source RAM. Output limits do not cap RAM.")
	}
	switch q.Flag {
	case block.CommandHistory:
		rows = append(rows, "", "Command history · 60 s max (--timeout applies) · Esc cancels.",
			"64 MiB · 1,000,000 lines · 4 KiB per line · newest 16,384",
			"Keep counts, host times and categories only. No command text.",
			"Press I for a separate internal events (TXG) plan.")
	case "-i", "-ii", "-h":
		rows = append(rows, "Source I/O and RAM may be high. Esc cancels.")
		if q.Flag == "-h" {
			rows = append(rows, "Internal events (TXG) · 60 s max · 64 MiB · 4 KiB lines",
				"Sensitive pool history: discard commands and ioctl payloads.",
				"Keep counts, times, TXGs and categories · newest 16,384.")
		} else {
			rows = append(rows, "30 s · 4 MiB · 4 KiB lines · 16,384 records", "Sensitive dataset log: no names or record details saved.")
			if q.Flag == "-i" {
				rows = append(rows, "Header only. Z requests counts with separate consent.")
			}
		}
	case "-D", "-DD", "-T", "-TT":
		rows = append(rows, "Pool open may be expensive · 30 s, 64 KiB · Esc cancels.", "Kernel dedupratio "+known(p.plan.DedupRatio)+" · DDT bytes "+known(p.plan.TableSize))
		if q.Flag == "-D" || q.Flag == "-DD" {
			rows = append(rows, "Histogram limits: 65,536 entries, 32 MiB disk/log and fill.")
		}
	case "-m", "-mm":
		rows = append(rows, "Pool-wide slab, log and removal reads · 30 s, 64 MiB limit.")
	case "-mmm":
		v := q.Budget()
		rows = append(rows, fmt.Sprintf("Vdev %d · %d slabs · %d space-map bytes", v.ID, v.Slabs, v.Bytes),
			"Heavy I/O: selected slabs plus pool-wide log maps.",
			"Estimate only. Concurrent map changes can abort zdb.",
			"64 MiB output · --zdb-timeout applies. Esc cancels.")
	default:
		rows = append(rows, "May cause I/O · 30 s, 4 MiB · sensitive fields discarded.")
	}
	if q.Flag == "-dddd" && len(q.Objects.IDs()) == 0 {
		rows = append(rows, "Step 1: resolve MOS keys. Counts need separate consent.")
	}
	var wrapped []string
	for _, row := range rows {
		wrapped = append(wrapped, strings.Split(ansi.Hardwrap(row, max(1, m.width-2), true), "\n")...)
	}
	return wrapped
}

func poolState(p *model.Pool, size func(*int64) string) string {
	checkpoint := size(p.Checkpoint)
	if p.Props["checkpoint"].Value == "-" {
		checkpoint = "none"
	}
	return "Checkpoint: " + checkpoint + "   device_removal feature: " + known(p.Props["feature@device_removal"].Value)
}

func featureRows(pool *model.Pool, data *zfs.Evidence) []string {
	// Join ZAP GUID suffixes to kernel feature names; a missing key is
	// different from a recorded refcount of zero.
	type row struct{ state, group, refs, txg string }
	entries := map[string]row{}
	for k, v := range pool.Props {
		if name, ok := strings.CutPrefix(k, "feature@"); ok {
			entries[name] = row{state: v.Value}
		}
		if guid, ok := strings.CutPrefix(k, "unsupported@"); ok {
			_, name, valid := strings.Cut(guid, ":")
			if !valid {
				name = guid
			}
			entries[name] = row{state: "unsupported"}
		}
	}
	if data != nil {
		for i, table := range data.Features {
			for guid, n := range table {
				_, name, ok := strings.Cut(guid, ":")
				if !ok {
					continue
				}
				r := entries[name]
				if i == 2 {
					r.txg = strconv.FormatUint(n, 10)
				} else {
					r.group = []string{"read", "write"}[i]
					r.refs = strconv.FormatUint(n, 10)
				}
				entries[name] = r
			}
		}
	}
	rows := []string{bold.Render("FEATURE                     KERNEL      ZAP        REFS    ENABLE TXG")}
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		r := entries[name]
		rows = append(rows, pad(known(name), 28)+pad(known(r.state), 12)+pad(known(r.group), 7)+cell(known(r.refs), 8)+cell(known(r.txg), 13))
	}
	if len(entries) == 0 {
		rows = append(rows, "No kernel feature inventory")
	}
	return rows
}

func (p poolPanel) leafNotes() []string {
	var notes []string
	if p.plan.Notice != "" {
		notes = append(notes, p.plan.Notice)
	}
	if counters := p.plan.Counters[p.plan.Query.Leaf.GUID]; counters != "" {
		notes = append(notes, "ONLINE · READ WRITE CKSUM: "+counters)
	}
	return notes
}

func (p poolPanel) rows() []string {
	e := p.data
	switch p.flag {
	case "-C":
		return topologyEvidence(e)
	case "-dddd":
		return append([]string{"MOS objects (read, write, optional enable TXG): " + report.Text(strings.Join(e.Objects, ", "))}, featureRows(p.pool, e)...)
	}
	var lines []string
	if len(e.Labels) > 0 {
		lines = append(lines, "Data leaf GUID "+p.plan.Query.Leaf.GUID)
		lines = append(lines, p.leafNotes()...)
		for _, l := range e.Labels {
			status := "checksum not independently verified"
			if l.Bad {
				status = "BAD label checksum"
			}
			lines = append(lines, fmt.Sprintf("Labels %s · config TXG %d · %s", report.Text(l.Copies), l.TXG, status))
		}
	}
	if p.flag == "-lu" {
		lines = append(lines, "Ring entries (not the active uberblock)")
	}
	for _, ub := range e.Uber {
		stamp := localStamp(time.Unix(int64(ub.Timestamp), 0))
		if p.flag == "-lu" {
			lines = append(lines, fmt.Sprintf("%3d  TXG %-12d  %s  copies %s", ub.Slot, ub.TXG, stamp, report.Text(ub.Copies)))
			continue
		}
		lines = append(lines, fmt.Sprintf("Selected uberblock · TXG %d · %s", ub.TXG, stamp), fmt.Sprintf("Checkpoint TXG field: %d (not proof of active checkpoint)", ub.Checkpoint))
		if ub.Delay != nil {
			lines = append(lines, fmt.Sprintf("MMP delay %d ns", *ub.Delay))
		}
		if ub.Valid != nil {
			lines = append(lines, fmt.Sprintf("MMP valid mask 0x%x", *ub.Valid))
		}
		if ub.Reflow != nil {
			lines = append(lines, fmt.Sprintf("RAIDZ reflow state %d", *ub.Reflow))
		}
	}
	return lines
}

func topologyEvidence(e *zfs.Evidence) []string {
	rows := []string{fmt.Sprintf("MOS config · TXG %d · %s", e.ConfigTXG, localStamp(e.At)), "VDEV                 ASHIFT  CREATE TXG   GUID"}
	for _, v := range e.Nodes {
		label := fmt.Sprintf("%s%s-%d", strings.Repeat("  ", min(v.Depth, 8)), report.Text(v.Kind), v.ID)
		shift := "—"
		if v.Ashift != 0 {
			shift = fmt.Sprint(v.Ashift)
		}
		born := "?"
		if v.Created != 0 {
			born = fmt.Sprint(v.Created)
		}
		rows = append(rows, pad(label, 22)+cell(shift, 5)+cell(born, 12)+"  "+report.Text(v.GUID))
		if v.Parity > 0 {
			rows = append(rows, fmt.Sprintf("    parity %d · ASIZE %d B", v.Parity, v.ASize))
		}
		if v.DTL != nil {
			rows = append(rows, fmt.Sprintf("    DTL object %d", *v.DTL))
		}
		if v.Removing || v.Kind == "indirect" {
			rows = append(rows, "  Removal / indirect mapping · current physical target unknown")
		}
	}
	return rows
}

func (m *browser) evidenceView() string {
	p := m.evidence
	header := "Kernel features · f resolves MOS reference counts"
	if p.data != nil && p.data.Allocator != nil {
		return m.slabView()
	}
	summary := "c config  u uber  l labels  b ring  f flags  s status  1/2 slabs"
	if p.plan.Query.Sharing() {
		summary = sharingKeys
	} else if p.plan.Query.Logs() {
		summary = logKeys
	}
	note := "No implicit zdb reads · choose a source to preview"
	detail := "↑↓ scroll   Esc close"
	if p.status != nil {
		header = "Kernel status · checkpoint and removal"
		note = "s refresh · ↑↓ scroll"
	}
	if p.flag != "" {
		header = "Inspection " + p.flag
		note = "r replan   Esc close"
	}
	if p.data != nil {
		kind := "Observed"
		if p.cached {
			kind = "Cached"
		}
		header = kind + "  " + p.flag + "  " + localStamp(p.data.At)
		note = "r refresh plan · ↑↓ scroll"
	} else if p.plan.Query.Flag != "" {
		header = "Read plan"
		note = "Enter twice to run · Esc cancel"
		if !m.planFits() {
			note = "Enlarge terminal to see full plan before confirming"
		} else if p.armed {
			action := "device I/O"
			if p.flag == block.CommandHistory {
				action = "history read"
			}
			note = warning.Render("Confirm " + action + ": press Enter again · Esc cancel")
		}
	}
	if len(p.plan.Leaves) > 0 {
		detail = "[ ] select data leaf · ↑↓ scroll · Esc close"
	}
	start := min(m.detail.at, len(m.lines))
	end := min(start+m.page(), len(m.lines))
	return m.screen("Evidence  /  "+known(p.pool.Name), summary, header, m.lines[start:end], note, detail, "Esc close")
}
