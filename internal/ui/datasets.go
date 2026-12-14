package ui

import (
	"cmp"
	"fmt"
	"math"
	"path"
	"slices"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

func compare[T int64 | float64](a, b *T, asc bool) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return 1
	}
	if b == nil {
		return -1
	}
	if asc {
		return cmp.Compare(*a, *b)
	}
	return cmp.Compare(*b, *a)
}

const (
	own         = "[own data]"
	snapshots   = "[snapshots]"
	reservation = "[refreservation]"
)

// A part row points at the open dataset, not a fictitious child. Cache
// sort keys for this directory until navigation or inventory refresh.
type datasetRow struct {
	dataset    *model.Dataset
	name, part string
	used, snap *int64
	ratio      *float64
}

func (r datasetRow) id() string {
	if r.part != "" {
		return r.part
	}
	return r.dataset.Name
}

func directoryRows(d *model.Dataset) []datasetRow {
	rows := make([]datasetRow, 0, len(d.Children)+3)
	for _, child := range d.Children {
		p := child.Props
		rows = append(rows, datasetRow{dataset: child, name: child.DisplayName(),
			used: p.Number("used"), snap: p.Number("usedbysnapshots"), ratio: model.Ratio(p["compressratio"].Value)})
	}
	s := analyze.Breakdown(d.Props)
	rows = append(rows, datasetRow{dataset: d, name: own, part: own, used: s.Dataset})
	if s.Snapshots == nil || *s.Snapshots != 0 || len(d.Snapshots) > 0 || d.SnapsPending {
		rows = append(rows, datasetRow{dataset: d, name: snapshots, part: snapshots, used: s.Snapshots, snap: s.Snapshots})
	}
	if s.Reservation != nil && *s.Reservation > 0 {
		rows = append(rows, datasetRow{dataset: d, name: reservation, part: reservation, used: s.Reservation})
	}
	return rows
}

func (m *browser) sortRows(focus string) {
	slices.SortFunc(m.rows, func(a, b datasetRow) int {
		var order int
		switch m.order {
		case "n":
			order = strings.Compare(a.name, b.name)
			if !m.ascending {
				order = -order
			}
		case "C":
			order = compare(a.ratio, b.ratio, m.ascending)
		case "S":
			order = compare(a.snap, b.snap, m.ascending)
		default:
			order = compare(a.used, b.used, m.ascending)
		}
		if order == 0 {
			return strings.Compare(a.id(), b.id())
		}
		return order
	})
	m.list.at = 0
	if focus != m.dir {
		m.list.at = 1
		for j, r := range m.rows {
			if r.id() == focus {
				m.list.at = j + 1
				break
			}
		}
	}
	m.list.move("", m.count(), m.page())
}

var bands = []struct {
	mark, label string
	style       lipgloss.Style
}{
	{"█", "dataset", ink("6")}, {"▓", "snapshots", ink("5")}, {"▒", "children", ink("2")}, {"░", "refreservation", ink("3")},
}

func barWidth(w int) int { return min(28, max(10, (w-80)/3+10)) }

// Round cumulative endpoints, not the four lengths independently.
func stack(space analyze.Space, largest int64, width int) string {
	if space.Used == nil || space.Gap == nil {
		return pad("?", width)
	}
	var b strings.Builder
	var sum float64
	at := 0
	parts := [...]int64{*space.Dataset, *space.Snapshots, *space.Children, *space.Reservation}
	for j, n := range parts {
		sum += float64(n)
		end := min(width, int(math.Round(sum/float64(max(1, largest))*float64(width))))
		if end > at {
			b.WriteString(bands[j].style.Render(strings.Repeat(bands[j].mark, end-at)))
			at = end
		}
	}
	if at == 0 && *space.Used > 0 && width > 0 {
		// When all bands round away, credit the dominant one, not the first.
		if peak := slices.Max(parts[:]); peak > 0 {
			band := bands[slices.Index(parts[:], peak)]
			b.WriteString(band.style.Render(band.mark))
		} else {
			b.WriteString("?")
		}
		at = 1
	}
	b.WriteString(dim.Render(strings.Repeat("·", width-at)))
	return b.String()
}

func kind(d *model.Dataset) string {
	if origin := d.OriginProp(); d.Origin != nil || origin != "" && origin != "-" {
		return "clone"
	}
	switch d.Type {
	case "volume":
		return "vol"
	case "filesystem":
		return "fs"
	}
	return "?"
}

func description(d *model.Dataset) string {
	for _, key := range []string{"org.truenas:description", "org.freenas:description"} {
		p := d.Props[key]
		if strings.HasPrefix(p.Source, "inherited") {
			continue
		}
		if s := strings.TrimSpace(p.Value); s != "" && s != "-" {
			return s
		}
	}
	return ""
}

func sortLabel(order string) string {
	return map[string]string{"s": "USED", "n": "NAME", "S": "SNAP", "C": "COMP"}[order]
}

func (m *browser) datasetsView() string {
	d := m.inv.Datasets[m.dir]
	order := sortLabel(m.order)
	arrow := "↓"
	if m.ascending {
		arrow = "↑"
	}
	title := strings.ReplaceAll(report.Text(m.dir), "/", " / ")
	summary := fmt.Sprintf("Used %s  Avail %s  Snap %s  %d children  %s%s",
		m.size(d.Props.Number("used")), m.size(d.Props.Number("available")), m.size(d.Props.Number("usedbysnapshots")), len(d.Children), order, arrow)
	width := barWidth(m.width)
	cols := m.prefs.Columns.Datasets
	// Drop REFER first on narrow terminals to retain room for names.
	widths := map[string]int{"used": 11, "refer": 11, "snap": 11, "comp": 7, "type": 5}
	nameWidth := m.width - 2 - 3 - width
	lastVisible := ""
	for _, id := range cols {
		if id == "refer" && m.width < 104 {
			continue
		}
		lastVisible = id
		if id != "name" {
			nameWidth -= widths[id] + 1
		}
	}
	if lastVisible != "name" { // leave a gutter before the next visible field
		nameWidth--
	}
	fields := func(name, used, refer, snap, ratio, kind string) string {
		vals := map[string]string{"name": name, "used": used, "refer": refer, "snap": snap, "comp": ratio, "type": kind}
		var b strings.Builder
		for _, id := range cols {
			if id == "name" {
				if lastVisible == "name" {
					b.WriteString(name)
				} else {
					b.WriteString(pad(name, nameWidth))
					b.WriteByte(' ')
				}
			} else if id != "refer" || m.width >= 104 {
				b.WriteString(cell(vals[id], widths[id]))
			}
		}
		return b.String()
	}
	header := "  " + pad("SPACE", width) + " " + fields("NAME", "USED", "REFER", "SNAP", "COMP", "TYPE")
	var rows []string
	for j := m.list.top; j < min(m.count(), m.list.top+m.page()); j++ {
		selected := j == m.list.at
		if j == 0 {
			rows = append(rows, marker(selected)+strings.Repeat(" ", width+1)+fields(nameCell("/..", "", "", nameWidth, selected), "", "", "", "", ""))
			continue
		}
		row := m.rows[j-1]
		child := row.dataset
		title, raw, comment := row.name, "", ""
		refer, snap, ratio, typ := "—", "—", "—", "—"
		var graph string
		if row.part == "" {
			graph = stack(analyze.Breakdown(child.Props), m.largest, width)
			refer = m.size(child.Props.Number("referenced"))
			snap, ratio, typ = m.size(row.snap), report.Ratio(row.ratio), kind(child)
			raw, comment = path.Base(child.Name), description(child)
			if len(child.Children) > 0 {
				title += "/"
				raw += "/"
			}
		} else {
			graph = row.partBar(m.largest, width)
			if row.part == snapshots {
				snap = m.size(row.snap)
			}
		}

		name := nameCell(title, raw, comment, nameWidth, selected)
		rows = append(rows, marker(selected)+graph+" "+fields(name, m.size(row.used), refer, snap, ratio, typ))
	}
	note, detail := m.datasetFooter()
	if d.TextWithheld || m.selected() != nil && m.selected().TextWithheld {
		note = warning.Render(zfs.TextWarning)
	}
	return m.screen(title, summary, header, rows, note, detail,
		"← up  → open", "f files", "n s S C sort", "i info", "t snaps", "M metadata", "R refresh", "↑↓ move", "o tree", "A ARC")
}

func (r datasetRow) partBar(largest int64, width int) string {
	if r.used == nil {
		return pad("?", width)
	}
	b := bands[map[string]int{own: 0, snapshots: 1, reservation: 3}[r.part]]
	n := int(math.Round(float64(*r.used) / float64(max(1, largest)) * float64(width)))
	if *r.used > 0 {
		n = max(n, 1)
	}
	n = min(width, n)
	return b.style.Render(strings.Repeat(b.mark, n)) + dim.Render(strings.Repeat("·", width-n))
}

func (m *browser) limit(d *model.Dataset, key string) string {
	p := d.Props
	if d.Type == "volume" && (key == "quota" || key == "refquota") {
		return "—"
	}
	n := p.Number(key)
	if p[key].Value == "-" {
		return "-"
	}
	if p[key].Value == "none" || n != nil && *n == 0 {
		return dim.Render("none")
	}
	return m.size(n)
}

func (m *browser) datasetFooter() (string, string) {
	d := m.selected()
	p := d.Props
	var legend []string
	for j, b := range bands {
		label := b.label
		if m.width < 116 {
			label = []string{"data", "snap", "kids", "res"}[j]
		}
		legend = append(legend, b.style.Render(b.mark)+" "+label)
	}
	usage := fmt.Sprintf("Used %s  Avail %s  Ref %s", m.size(p.Number("used")), m.size(p.Number("available")), m.size(p.Number("referenced")))
	if lipgloss.Width(usage)+lipgloss.Width(strings.Join(legend, " "))+4 > m.width {
		usage = fmt.Sprintf("U %s A %s Ref %s", m.size(p.Number("used")), m.size(p.Number("available")), m.size(p.Number("referenced")))
	}
	labels := []string{"Quota", "Refquota", "Reservation", "Refreservation"}
	if m.width < 94 {
		labels = []string{"Quota", "Refquota", "Res", "Refres"}
	}
	var limits []string
	for j, k := range []string{"quota", "refquota", "reservation", "refreservation"} {
		limits = append(limits, labels[j]+" "+m.limit(d, k))
	}
	return strings.Join(legend, " ") + "  " + usage, strings.Join(limits, "  ")
}
