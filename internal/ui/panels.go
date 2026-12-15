package ui

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/charmbracelet/lipgloss"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

func localStamp(t time.Time) string { return t.Local().Format("2006-01-02 15:04:05 MST") }

func creation(seconds *int64, full bool) string {
	if seconds == nil {
		return "?"
	}
	t := time.Unix(*seconds, 0)
	if full {
		return localStamp(t) + " / " + t.UTC().Format("2006-01-02 15:04:05 UTC")
	}
	return t.Local().Format("2006-01-02 15:04")
}

func (m *browser) panelLines() {
	switch m.panel {
	case "Evidence":
		m.lines = m.evidenceLines()
	case "Live":
		m.lines = m.meterLines()
	case "waterfall":
		m.lines = m.waterfall(m.selectedPool(), m.selected())
	case "topology":
		p := m.selectedPool()
		m.lines = m.topology(p)
		if e := m.configs[p]; e != nil && m.prefs.ShowZDB {
			m.lines = append(m.lines, "")
			m.lines = append(m.lines, topologyEvidence(e)...)
		}
	case "timeline":
		m.lines = m.timeline(m.selected())
	case "bands":
		m.lines = m.blockBands(m.selected())
	case "Metadata":
		w := max(66, m.width-2)
		if m.meta.placement.open {
			m.lines = m.placementLines(w)
		} else {
			m.lines = m.meta.lines(w)
		}
	case "Properties":
		m.lines = m.properties(m.selected(), max(38, m.width-2))
	case "Snapshots":
		m.snapNameWidth = 10
		for _, snap := range m.selected().Snapshots {
			m.snapNameWidth = max(m.snapNameWidth, lipgloss.Width(report.Text(snap.DisplayName()))+2)
			if m.snapNameWidth >= 48 {
				m.snapNameWidth = 48
				break
			}
		}
	case "Ancestry":
		m.lines = ancestryLines(m.inv, m.selected(), m.loading, m.loadFailed)
	case "ARC":
		m.lines = m.arc(m.inv.ARC)
	}
}

func (m *browser) textView() string {
	start := m.detail.at
	end := min(len(m.lines), start+m.page())
	title := m.panel
	if label, ok := panelLabels[m.panel]; ok {
		title = label
	}
	if m.panel == "topology" {
		title += "  /  " + known(m.selectedPool().Name)
	} else if m.panel != "ARC" {
		title += "  /  " + report.Text(m.selected().Name)
	}
	subtitle := "Origin snapshots and dependent datasets"
	header := ""
	note := ""
	switch m.panel {
	case "waterfall":
		subtitle = "Normal geometry · pool vs root · selected dataset"
		note = "~ Estimate only · gap is not parity · reservation settings are not charges"
	case "topology":
		subtitle = "Kernel inventory · Δ pp vs capacity-weighted class average"
		header = pad("CLASS", 9) + pad("VDEV", m.vdevWidth()) + cell("HEALTH", 9) + cell("SIZE", 11) + cell("ALLOC", 11) + cell("USED", 7) + cell("Δ pp", 7)
		note = "Top-level usage only · per-vdev ashift and errors not in inventory"
		if m.prefs.ShowZDB {
			note = "E → c for separate MOS geometry · never joined by display order"
		}
	case "timeline":
		subtitle = "Oldest first · HELD = cached adjacent reclaim difference"
		header = pad("TIME", 10) + pad("CREATED (local)", 17) + cell("UNIQUE", 11) + cell("HELD", 11) + "        SNAPSHOT"
		note = "● relative creation time  ·  ? unknown / sampled gap  ·  cached only"
	case "bands":
		subtitle = "Pool-wide · ▶ dataset special_small_blocks " + m.size(m.selected().Props.Number("special_small_blocks"))
		if m.meta.data != nil {
			subtitle += " · " + localStamp(m.meta.end)
		}
		header = pad("BUCKET ≥", 14)
		for _, key := range []string{"PSIZE", "LSIZE", "ASIZE"} {
			header += cell(key, 11) + strings.Repeat(" ", 1+m.bandWidth())
		}
		note = []string{"Bytes", "Count", "Cumulative bytes"}[m.bandMode] + " · Tab cycle · ▶ policy, not placement"
	case "Properties":
		d := m.selected()
		if d.TextWithheld {
			note = warning.Render(zfs.TextWarning)
		}
		count := fmt.Sprintf("%d properties", len(d.Props))
		if m.dir == "" {
			if n := len(m.selectedPool().UserProperties()); n > 0 {
				count = fmt.Sprintf("%d pool + %d dataset properties", n, len(d.Props))
			}
		}
		if d.PartialProps {
			count += " (partial)"
		}
		subtitle = fmt.Sprintf("%s   ·   %s", count, known(d.DisplayName()))
		if comment := description(d); comment != "" {
			subtitle += dim.Render("  · " + report.Text(comment))
		}
		key, val := propWidths(m.width - 2)
		header = pad("PROPERTY", key) + pad("VALUE", val) + "SOURCE"
	case "ARC":
		subtitle = "Adaptive replacement cache   ·   host-wide"
	}
	pos := fmt.Sprintf("Lines %d–%d of %d", start+1, end, len(m.lines))
	if len(m.lines) == 0 {
		pos = ""
		if m.panel == "Properties" {
			pos = "No properties"
		}
	}
	return m.screen(title, subtitle, header, m.lines[start:end], note, dim.Render(pos), "↑↓ scroll", "PgUp PgDn page", "Esc close", "g G first/last")
}

var groups = []struct{ name, keys string }{
	{"Space", "used available referenced logicalused logicalreferenced usedbydataset usedbysnapshots usedbychildren usedbyrefreservation written volsize"},
	{"Compression", "compression compressratio refcompressratio"},
	{"Snapshots", "origin clones snapshot_count snapshot_limit snapdir snapdev userrefs defer_destroy"},
	{"Layout", "special_small_blocks recordsize volblocksize copies dedup sync primarycache secondarycache"},
	{"Quota & reservation", "quota refquota reservation refreservation"},
	{"Identity", "name type guid objsetid createtxg creation mountpoint"},
	{"User properties", ""}, {"Other", ""},
}

func propWidths(w int) (int, int) {
	k := min(32, w/3)
	return k, min(80, w-k-min(44, w/4))
}

func propText(s string) string {
	if s == "" {
		return "?"
	}
	return report.Text(s)
}

func (m *browser) propertyValue(p model.Properties, key string) string {
	v := p[key].Value
	if v == "-" {
		return v
	}
	switch key {
	case "creation":
		seconds := model.Number(v)
		if m.inspector != nil && seconds != nil {
			return localStamp(time.Unix(*seconds, 0))
		}
		return creation(seconds, true)
	case "compressratio", "refcompressratio":
		return report.Ratio(model.Ratio(v))
	case "quota", "refquota", "reservation", "refreservation":
		if v == "none" || v == "0" {
			return dim.Render("none")
		}
		fallthrough
	case "recordsize", "volblocksize", "special_small_blocks":
	default:
		if !slices.Contains(strings.Fields(groups[0].keys), key) {
			return propText(v)
		}
	}
	if n := model.Number(v); n != nil {
		return m.size(n) + " (" + v + ")"
	}
	return "?"
}

func (m *browser) properties(d *model.Dataset, width int) []string {
	sections := make([][]string, len(groups))
	for key := range d.Props {
		section := len(groups) - 1
		if strings.Contains(key, ":") {
			section--
		} else {
			for j, g := range groups {
				if slices.Contains(strings.Fields(g.keys), key) {
					section = j
					break
				}
			}
		}
		sections[section] = append(sections[section], key)
	}
	var lines []string
	if m.dir == "" && m.inv != nil && len(m.inv.Pools) > 0 {
		p := m.selectedPool()
		if props := p.UserProperties(); len(props) > 0 {
			lines = append(lines, accent.Render("Pool user properties"))
			lines = append(lines, m.propertyRows(props, slices.Sorted(maps.Keys(props)), width)...)
		}
	}
	for i, keys := range sections {
		if len(keys) == 0 {
			continue
		}
		lines = append(lines, accent.Render(groups[i].name))
		if groups[i].name == "Layout" {
			priority := strings.Fields(groups[i].keys)
			slices.SortFunc(keys, func(a, b string) int { return slices.Index(priority, a) - slices.Index(priority, b) })
		} else {
			slices.Sort(keys)
		}
		lines = append(lines, m.propertyRows(d.Props, keys, width)...)
	}
	return lines
}

func (m *browser) propertyRows(props model.Properties, keys []string, width int) []string {
	keyWidth, valWidth := propWidths(width)
	var lines []string
	for _, key := range keys {
		p := props[key]
		value := m.propertyValue(props, key)
		// Preserve complete long values and sources on continuation lines.
		wrap := func(s string, w int) []string { return strings.Split(lipgloss.NewStyle().Width(w-1).Render(s), "\n") }
		names, vals, sources := wrap(report.Text(key), keyWidth), wrap(value, valWidth), wrap(propText(p.Source), width-keyWidth-valWidth)
		part := func(xs []string, j int) string {
			if j >= len(xs) {
				return ""
			}
			return xs[j]
		}
		for j := range max(len(names), len(vals), len(sources)) {
			lines = append(lines, pad(part(names, j), keyWidth)+pad(part(vals, j), valWidth)+dim.Render(part(sources, j)))
		}
	}
	return lines
}

func snapPendingLabel(loading, failed bool, reopen string) string {
	switch {
	case loading:
		return "Loading snapshots…"
	case failed:
		if reopen != "" {
			return "Snapshot load failed (" + reopen + " to retry)"
		}
		return "Snapshot load failed"
	default:
		if reopen != "" {
			return "Snapshots not loaded (" + reopen + " to load)"
		}
		return "Snapshots not loaded"
	}
}

func ancestryLines(i *model.Inventory, d *model.Dataset, loading, failed bool) []string {
	lines := []string{accent.Render("Origin chain"), report.Text(d.Name)}
	for _, s := range i.OriginChain(d) {
		lines = append(lines, "  ← "+report.Text(s.Name))
		name, _, _ := strings.Cut(s.Name, "@")
		dParent := i.Datasets[name]
		if dParent == nil {
			break
		}
		if dParent.Origin == nil {
			lines = append(lines, "  ← "+report.Text(name))
		}
	}
	if d.Origin == nil {
		origin := d.OriginProp()
		if origin == "-" {
			origin = "not a clone"
		}
		lines = append(lines, "  "+known(origin))
	}
	lines = append(lines, "", accent.Render("Clones by snapshot"))
	if d.SnapsPending {
		return append(lines, snapPendingLabel(loading, failed, "reopen o"))
	}
	if len(d.Snapshots) == 0 {
		lines = append(lines, "No snapshots")
	}
	free := 0
	for _, s := range d.Snapshots {
		if len(s.Clones) == 0 {
			free++
			continue
		}
		lines = append(lines, "  @"+report.Text(s.ShortName()))
		for _, clone := range s.Clones {
			lines = append(lines, "    ↳ "+report.Text(clone))
		}
	}
	if free == 1 {
		lines = append(lines, dim.Render("1 snapshot without clones"))
	} else if free > 1 {
		lines = append(lines, dim.Render(fmt.Sprintf("%d snapshots without clones", free)))
	}
	return lines
}

func (m *browser) arc(stats map[string]int64) []string {
	var lines []string
	for _, row := range []struct{ key, label string }{
		{"size", "Current size"}, {"c", "Target"}, {"c_max", "Maximum"},
		{"data_size", "Data"}, {"metadata_size", "Metadata"}, {"dnode_size", "Dnodes"},
	} {
		lines = append(lines, pad(row.label, 24)+cell(m.size(report.Counter(stats, row.key)), 12))
	}
	lines = append(lines, "", accent.Render("Demand hit rates"))
	for _, key := range []string{"data", "metadata"} {
		rate := "?"
		if r := report.HitRate(stats, key); r != nil {
			rate = fmt.Sprintf("%.2f%%", 100*(*r))
		}
		lines = append(lines, pad("Demand "+key, 24)+cell(rate, 12))
	}
	return lines
}
