package ui

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

var slabPages = []string{"Slabs", "Vdev histogram", "Pool histogram", "Log maps", "Removal"}

func (m *browser) slabHeight() int { return max(1, m.page()-3) }
func slabField(p *uint64) string {
	if p == nil {
		return "?"
	}
	return strconv.FormatUint(*p, 10)
}
func (m *browser) slabBytes(n uint64) string {
	if n > math.MaxInt64 {
		return fmt.Sprintf("%d B", n)
	}
	v := int64(n)
	return m.size(&v)
}

// A cell is one slab. Scroll the common heat-map window with the table
// rather than averaging unrelated or missing fragmentation values.
func heat(slabs []zfs.Metaslab, first, focus, width int, frag bool) string {
	var b strings.Builder
	levels := []rune("·░▒▓█")
	for i := first; i < min(first+width, len(slabs)); i++ {
		s := slabs[i]
		val := 100 * float64(s.Alloc) / float64(s.Size())
		if frag {
			val = -1
			if s.Fragmentation != nil {
				val = float64(*s.Fragmentation)
			}
		}
		ch := "?"
		if val >= 0 {
			idx := min(len(levels)-1, max(0, int(math.Ceil(val/25))))
			ch = string(levels[idx])
		}
		if i == focus {
			ch = "[" + ch + "]"
		}
		if val >= 75 {
			ch = warning.Render(ch)
		} else if val >= 0 {
			ch = accent.Render(ch)
		}
		b.WriteString(ch)
	}
	return b.String()
}

func epoch(pending bool) string {
	if pending {
		return "F: flushed only   U: flushed + unflushed"
	}
	return "No pending TXG reported · F: map / runs   U: stored histogram"
}

func (m *browser) slabView() string {
	p := m.evidence
	a := p.data.Allocator
	v := &a.Vdevs[p.group]
	src := "Observed"
	if p.cached {
		src = "Cached"
	}
	title := fmt.Sprintf("%s %s · %s · %s", src, p.flag, slabPages[p.slabPage], known(p.pool.Name))
	summary := fmt.Sprintf("vdev %d %s · %d slabs · %s", v.ID, v.Class, len(v.Slabs), localStamp(p.data.At))
	// Pre-2.3 dumps omit the shift. A separately observed -C tree can
	// annotate the nominal geometry but must never override free + alloc.
	if v.Shift != nil {
		summary += fmt.Sprintf(" · shift %d", *v.Shift)
	} else if config := m.configs[p.pool]; config != nil {
		for _, node := range config.Nodes {
			if node.Depth == 1 && node.ID == v.ID && node.MetaslabShift > 0 {
				ref := fmt.Sprintf("-C %d @%s", node.MetaslabShift, localStamp(config.At))
				if len(summary)+len(ref)+7 <= m.width {
					summary += " · " + ref
				} else if p.slabPage == 0 {
					// Keep the observation source and the distinct config timestamp.
					title = src + " " + p.flag + " · " + ref
				}
				break
			}
		}
	}
	pending := v.Pending()
	if p.slabPage == 2 || (p.slabPage == 3 && p.flag != "-mmm") {
		n := 0
		for i := range a.Vdevs {
			n += len(a.Vdevs[i].Slabs)
			pending = pending || a.Vdevs[i].Pending()
		}
		summary = fmt.Sprintf("Pool · %d vdevs · %d slabs · %s", len(a.Vdevs), n, localStamp(p.data.At))
	}
	if p.flag == "-mmm" && p.slabPage == 3 {
		summary = "Pool-wide logs · slab TXGs for selected vdev only"
	}
	badge := epoch(pending)
	if a.Stats == nil {
		badge = "Unflushed TXG unavailable"
	}
	if p.slabPage == 0 {
		return m.slabTable(title, summary, badge, v)
	}
	start := min(m.detail.at, len(m.lines))
	end := min(len(m.lines), start+m.page())
	detail := fmt.Sprintf("Lines %d–%d / %d", start+1, end, len(m.lines))
	return m.screen(title, summary, badge, m.lines[start:end], "1 summary   2 stored bins   Tab next page", detail)
}

func fragLabel(s zfs.Metaslab) string {
	if s.Fragmentation == nil {
		return "?"
	}
	return slabField(s.Fragmentation) + "%"
}

func (m *browser) slabTable(title, summary, badge string, v *zfs.SlabGroup) string {
	if len(v.Slabs) == 0 {
		return m.screen(title, summary, badge, []string{"No slab rows. See Removal for indirect mappings."}, "", "")
	}
	c := m.detail
	w := max(1, m.width-26)
	first := min(max(c.top, c.at-w+1), max(0, len(v.Slabs)-w))
	rows := []string{
		fmt.Sprintf("Occupancy F %6d  %s", first, heat(v.Slabs, first, c.at, w, false)),
		fmt.Sprintf("Fragment U  %6d  %s", first, heat(v.Slabs, first, c.at, w, true)),
	}
	wide := m.width >= 112
	header := "    ID      OFFSET HEX        SIZE      ALLOC F       FREE F  FRAG U     MAP"
	if wide {
		header += "     LENGTH    RUNS F    LARGEST F"
	}
	rows = append(rows, header)
	for i := c.top; i < min(len(v.Slabs), c.top+m.slabHeight()); i++ {
		s := v.Slabs[i]
		frag := fragLabel(s)
		line := marker(i == c.at) + fmt.Sprintf("%4d %15x %11s %12s %12s %7s %7d",
			i, s.Offset, m.slabBytes(s.Size()), m.slabBytes(s.Alloc), m.slabBytes(s.Free), frag, s.Map)
		if wide {
			line += fmt.Sprintf(" %10s  %s", m.slabBytes(s.Length), m.runFields(s))
		}
		rows = append(rows, line)
	}
	s := v.Slabs[c.at]
	txg := slabField(s.Unflushed)
	note := fmt.Sprintf("unflushed txg %s  ·  map %d length %s  ·  weight ?", txg, s.Map, m.slabBytes(s.Length))
	if m.width < 80 {
		frag := fragLabel(s)
		note = fmt.Sprintf("FRAG U %s · unflushed txg %s · map %d %s", frag, txg, s.Map, m.slabBytes(s.Length))
	}
	detail := fmt.Sprintf("0x%x..0x%x  runs F / max: %s", s.Offset, s.Offset+s.Size()-1, m.runFields(s))
	return m.screen(title, summary, badge, rows, note, detail)
}
func (m *browser) runFields(s zfs.Metaslab) string {
	if s.Runs == nil {
		return "       ?            ?"
	}
	return fmt.Sprintf("%8d %12s", s.Runs.Segments, m.slabBytes(s.Runs.Largest))
}

// Only build text for the selected page. The table itself renders just
// the visible rows and never materializes a second copy of every row.
func (m *browser) slabLines() []string {
	p := m.evidence
	a := p.data.Allocator
	v := &a.Vdevs[p.group]
	switch p.slabPage {
	case 1:
		return m.freeHistogram(v.Stored, v.Rebuilt, len(v.Slabs))
	case 2:
		stored, rebuilt := a.Histograms()
		total := 0
		for i := range a.Vdevs {
			total += len(a.Vdevs[i].Slabs)
		}
		return m.freeHistogram(stored, rebuilt, total)
	case 3:
		if a.Stats == nil {
			return []string{"No log spacemap summary in this capture."}
		}
		st := a.Stats
		lines := []string{
			fmt.Sprintf("%d logs · %d entries · %d valid · %d obsolete", len(a.Logs), st.Total, st.Valid, st.Total-st.Valid),
			"VDEV     UNFLUSHED OBJECT   FIRST UNFLUSHED TXG"}
		for _, g := range a.Vdevs {
			var first *uint64
			for _, s := range g.Slabs {
				if s.Unflushed != nil && *s.Unflushed != 0 && (first == nil || *s.Unflushed < *first) {
					first = s.Unflushed
				}
			}
			lines = append(lines, fmt.Sprintf("%4d %20s %21s", g.ID, slabField(g.FlushObject), slabField(first)))
		}
		lines = append(lines, "", "     LOG TXG       OBJECT       LENGTH        VALID     OBSOLETE")
		for _, l := range a.Logs {
			valid, obsolete := "?", "?"
			if x := l.Stats; x != nil {
				valid = fmt.Sprint(x.Valid)
				obsolete = fmt.Sprint(x.Total - x.Valid)
			}
			lines = append(lines, fmt.Sprintf("%12d %12d %12s %12s %12s", l.TXG, l.Object, m.slabBytes(l.Length), valid, obsolete))
		}
		return lines
	case 4:
		x := v.Indirect
		if x == nil {
			return []string{"No indirect mapping printed for this vdev.", "s shows kernel status; absence here does not prove completion."}
		}
		lines := []string{
			fmt.Sprintf("Mapped %s · %d mappings · object %d", m.slabBytes(x.Bytes), x.Count, x.MappingObject),
			fmt.Sprintf("Max offset 0x%x · %d births · object %d", x.MaxOffset, len(x.BirthTXGs), x.BirthObject),
			"Physical birth TXGs in source order (extent addresses discarded)"}
		for i, n := range x.BirthTXGs {
			lines = append(lines, fmt.Sprintf("%8d   TXG %d", i, n))
		}
		return lines
	}
	return nil
}

func (m *browser) freeHistogram(stored, rebuilt zfs.Histogram, total int) []string {
	lines := []string{
		"Free segment counts · lower bound inclusive, upper exclusive",
		fmt.Sprintf("Stored U: %d/%d slabs     Reconstructed F: %d/%d slabs", stored.Covered, total, rebuilt.Covered, total),
	}
	if stored.Covered == 0 {
		msg := "No stored histogram in this capture."
		if total > 0 && m.evidence.flag == "-m" {
			msg += " 2 requests -mm."
		}
		lines = append(lines, msg)
	}
	if rebuilt.Covered == 0 {
		msg := "No reconstructed histogram in this capture."
		available := total > 0 && m.evidence.flag != "-mmm"
		if p := m.evidence; p.slabPage == 2 && p.data != nil {
			available = available && len(p.data.Allocator.Vdevs[p.group].Slabs) > 0
		}
		if available {
			msg += " 3 requests -mmm for one vdev."
		}
		lines = append(lines, msg)
	}
	if stored.Covered+rebuilt.Covered == 0 {
		return lines
	}
	w := max(1, min(30, (m.width-44)/2))
	lines = append(lines, cell("BYTES ≥", 12)+cell("STORED U", 12)+pad("", w)+cell("REBUILT F", 12))
	left, right := slices.Max(stored.Bins[:]), slices.Max(rebuilt.Bins[:])
	column := func(n, peak uint64, coverage int) string {
		if coverage == 0 {
			return cell("?", 12) + pad("", w)
		}
		bars := int(math.Ceil(float64(n) / float64(max(1, peak)) * float64(w)))
		return cell(fmt.Sprint(n), 12) + strings.Repeat("█", bars) + strings.Repeat("·", w-bars)
	}
	for i, n := range stored.Bins {
		b := rebuilt.Bins[i]
		if n == 0 && b == 0 {
			continue
		}
		lines = append(lines, cell(m.slabBytes(1<<i), 12)+column(n, left, stored.Covered)+column(b, right, rebuilt.Covered))
	}
	return append(lines, "Independent peaks · zero rows omitted · coverage excludes absent maps")
}
