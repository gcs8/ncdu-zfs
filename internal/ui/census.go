package ui

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

const censusTab = 5

func (p *inspector) tabs() []string {
	if p.scope.Node != nil {
		return inspectorTabs
	}
	return append(slices.Clone(inspectorTabs), "Objects")
}

type censusPanel struct {
	plan            zfs.CensusPlan
	report          *zfs.CensusReport
	cached, confirm bool
}

func (m *browser) censusKey(k string) tea.Cmd {
	p := m.inspector
	c := &p.census
	switch k {
	case "r":
		return m.censusJob("refresh")
	case "o", "l":
		if c.plan.Header.Creation == 0 {
			m.notice = "Confirm the count first (r for a new plan)"
			return nil
		}
		next, err := c.plan.Detail(k == "l")
		if err != nil {
			m.notice = err.Error()
			return nil
		}
		*c = censusPanel{plan: next, confirm: true}
		p.scroll = cursor{}
		p.reviewed = 0
		m.notice = ""
	case "enter":
		if !c.confirm || len(c.plan.Command()) == 0 || m.width < 68 || m.height < 18 {
			return nil
		}
		rows := m.censusLines()
		if p.reviewed+m.page() < len(rows) || p.scroll.at+m.page() < len(rows) {
			m.notice = "Review the full command first"
			return nil
		}
		m.notice = ""
		if !p.armed {
			p.armed = true
			return nil
		}
		p.armed = false
		if c.plan.Header.Creation == 0 {
			return m.censusJob("count")
		}
		return m.censusJob("read")
	}
	return nil
}

func (m *browser) censusJob(action string) tea.Cmd {
	next, c := *m.inspector, m.collector
	next.scroll = cursor{}
	next.reviewed = 0
	next.armed = false
	return m.background(func(ctx context.Context) result {
		out := result{job: ctx, inspector: &next}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		v := &next.census
		v.confirm = false
		switch action {
		case "plan", "refresh":
			*v = censusPanel{}
			v.plan, out.err = c.PlanCensus(ctx, next.scope)
			if out.err == nil && action == "plan" {
				for _, lists := range []bool{true, false} {
					var saved *zfs.CensusReport
					saved, out.err = v.plan.Cached(lists)
					if out.err != nil {
						break
					}
					if saved != nil && (v.report == nil || saved.At.After(v.report.At)) {
						v.report = saved
						v.cached = true
					}
				}
			}
			v.confirm = out.err == nil && v.report == nil
		case "count":
			v.plan, out.err = c.CountCensus(ctx, v.plan)
		case "read":
			v.report, out.err = c.RunCensus(ctx, v.plan)
			if out.err == nil && ctx.Err() == nil {
				if err := v.plan.Save(v.report); err != nil {
					out.err = fmt.Errorf("not cached: %w", err)
				}
			}
		}
		return out
	})
}

func (m *browser) censusHeading(total, end int) (string, string) {
	p := m.inspector
	c := p.census
	if c.confirm {
		title := "Count only · no object walk"
		if c.plan.Header.Creation != 0 {
			title = "Read object table"
			a := c.plan.Command()
			if a[len(a)-2] == "-ddd" {
				title += " and list summaries"
			}
		}
		switch {
		case m.height < 18:
			return title, "Enlarge terminal to confirm"
		case end < total || p.reviewed+m.page() < total:
			return title, "Review every line · Page Down"
		case p.armed:
			return title, warning.Render("Confirm device I/O: press Enter again")
		}
		return title, "Enter twice to run · Esc cancels"
	}
	if c.report != nil {
		src := "Observed"
		if c.cached {
			src = "Cached"
		}
		mode := "-dd"
		if c.report.Lists {
			mode = "-ddd"
		}
		return fmt.Sprintf("%s %s · %s", src, mode, localStamp(c.report.At)),
			"List bytes are not reclaim. Use Snapshots → r for a dry run."
	}
	if c.plan.Header.Objects > block.MaxCensus {
		return "Dataset evidence", "Object walk refused · r to recount"
	}
	if c.plan.Header.Creation != 0 {
		return "Dataset evidence · " + localStamp(c.plan.Counted), "o: ranked objects   l: objects + lists   r: recount"
	}
	return "Dataset evidence", "r: retry count plan"
}

func (m *browser) censusLines() []string {
	p := m.inspector
	c := p.census
	plan := c.plan
	s := p.scope
	if len(plan.Command()) == 0 {
		return []string{"No new evidence. Press r for a count plan."}
	}
	var rows []string
	add := func(text string) {
		rows = append(rows, strings.Split(ansi.Hardwrap(text, max(1, m.width-2), true), "\n")...)
	}
	if c.confirm {
		host := s.Host
		if host == "" {
			host = "local"
		}
		add("Host: " + report.Text(host))
		add("Pool GUID " + report.Text(s.PoolGUID) + " · target GUID " + report.Text(s.GUID))
		add("Referenced: " + p.allocation)
		if plan.Header.Creation != 0 {
			add(fmt.Sprintf("Preflight: %d objects · 12 MiB stream ceiling", plan.Header.Objects))
		} else {
			add("Count ceiling: 4 KiB · walk limit: 65,536 objects")
		}
		if plan.Edge.Origin != "" {
			add("Clone origin: " + report.Text(plan.Edge.Origin))
		}
		add("Read only · 30 s · live state can change. Esc cancels.")
		add("Even -d can verify a clone's entire livelist and abort.")
		add("Source I/O and RAM may be high. No raw ZIL or names saved.")
		add("")
		add(report.Command(plan.Command()...))
		return rows
	}
	h := plan.Header
	if c.report != nil {
		h = c.report.Data.Header
	}
	if h.Creation == 0 {
		return []string{"No new result. Press r to retry."}
	}
	add(fmt.Sprintf("%d objects · creation TXG %d · referenced %s", h.Objects, h.Creation, m.slabBytes(h.Referenced)))
	edge := plan.Edge
	from := "no preceding snapshot reported"
	if edge.Previous != "" {
		from = fmt.Sprintf("%s (TXG %d)", report.Text(edge.Previous), edge.Start)
	}
	to := "head"
	if edge.End != 0 {
		to = fmt.Sprintf("%s (TXG %d)", report.Text(s.Name), edge.End)
	}
	if edge.Origin != "" && edge.Previous == edge.Origin {
		from = "clone origin " + from
	}
	add("Interval: " + from + " → " + to)
	if edge.Origin != "" && edge.Origin != edge.Previous {
		add("Clone origin: " + report.Text(edge.Origin))
	}
	if c.report == nil {
		if h.Objects > block.MaxCensus {
			add(fmt.Sprintf("Refused: %d exceeds %d objects. Select a smaller objset.", h.Objects, block.MaxCensus))
		} else {
			add("")
			add("o  -dd    rank dsize by object type and show dnode slots")
			add("l  -ddd   include dead, remap and live list summaries")
			add("Each read needs a separate confirmation.")
		}
		return rows
	}
	d := c.report.Data
	if c.report.Lists {
		add("List bytes · entries are TXG keys, not BP counts")
		add("                 USED        COMP       UNCOMP     ENTRIES")
		list := func(name string, v *block.List) {
			if v == nil {
				add(name + ": not reported")
				return
			}
			if v.Legacy {
				add(fmt.Sprintf("%s legacy: %d B · %d BPs", name, v.Used, v.Entries))
				return
			}
			add(fmt.Sprintf("%-9s %11d %11d %12d %11d", name, v.Used, *v.Compressed, *v.Uncompressed, v.Entries))
		}
		list("Deadlist", d.Dead)
		list("Remap", d.Remap)
		list("Livelist", d.Live)
		if d.Live != nil {
			add("Livelist covers the clone head; excludes embedded blocks.")
		}
	} else {
		add("Lists not requested. Use r to recount, then l for -ddd.")
	}
	if edge.End != 0 {
		for i, snap := range p.d.Snapshots {
			if snap.GUID == s.GUID {
				for _, clone := range snap.Clones {
					add("Clone → " + report.Text(clone))
				}
				add("Snapshot unique now: " + m.size(snap.Used) + " (inventory)")
				if m.panel == "Snapshots" {
					if pt := m.points[i+1]; pt.N != 0 {
						add(fmt.Sprintf("Dry run · oldest %d: %s (separate measurement)", pt.N, m.size(&pt.Reclaim)))
					}
				}
				break
			}
		}
	}
	add(fmt.Sprintf("Dnode slots: %d used · max %d · %.2f%% empty", d.Slots, d.MaxSlot, d.EmptyPercent))
	add(fmt.Sprintf("Object 0: %s · %d accounting rows: %s",
		m.slabBytes(d.Dnode.Disk), d.Accounting.Count, m.slabBytes(d.Accounting.Disk)))
	add("Derived ranking · dsize is not exclusive ownership")
	add("TYPE                              COUNT         DSIZE (B)")
	kinds := slices.Sorted(maps.Keys(d.Types))
	slices.SortFunc(kinds, func(a, b string) int {
		return cmp.Or(cmp.Compare(d.Types[b].Disk, d.Types[a].Disk), cmp.Compare(a, b))
	})
	for _, k := range kinds {
		v := d.Types[k]
		add(fmt.Sprintf("%-30s %8d %17d", k, v.Count, v.Disk))
	}
	if c.cached {
		add("r prepares a fresh count before another read.")
	}
	return rows
}
