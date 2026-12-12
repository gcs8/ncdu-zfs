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

func sortChildren(children []*model.Dataset, key string, ascending bool) {
	slices.SortFunc(children, func(a, b *model.Dataset) int {
		var order int
		switch key {
		case "n":
			order = strings.Compare(a.DisplayName(), b.DisplayName())
			if !ascending {
				order = -order
			}
		case "C":
			order = compare(model.Ratio(a.Props["compressratio"].Value), model.Ratio(b.Props["compressratio"].Value), ascending)
		default:
			prop := "used"
			if key == "S" {
				prop = "usedbysnapshots"
			}
			order = compare(a.Props.Number(prop), b.Props.Number(prop), ascending)
		}
		if order == 0 {
			return strings.Compare(a.Name, b.Name)
		}
		return order
	})
}

var bands = []struct {
	mark, label string
	style       lipgloss.Style
}{
	{"█", "dataset", ink("6")}, {"▓", "snapshots", ink("5")}, {"▒", "children", ink("2")}, {"░", "refreservation", ink("3")},
}

func barWidth(w int) int { return max(6, (w-50)*2/5) }

// Round cumulative endpoints, not the four lengths independently.
func stack(space analyze.Space, largest int64, width int) string {
	if space.Used == nil || space.Gap == nil {
		return pad("?", width)
	}
	var b strings.Builder
	var sum float64
	at := 0
	for j, n := range []*int64{space.Dataset, space.Snapshots, space.Children, space.Reservation} {
		sum += float64(*n)
		end := min(width, int(math.Round(sum/float64(max(1, largest))*float64(width))))
		if sum > 0 && end == 0 && sum == float64(*space.Used) {
			end = 1
		}
		if end > at {
			b.WriteString(bands[j].style.Render(strings.Repeat(bands[j].mark, end-at)))
			at = end
		}
	}
	b.WriteString(dim.Render(strings.Repeat("·", width-at)))
	return b.String()
}

func kind(d *model.Dataset) string {
	if origin := d.Props["origin"].Value; d.Origin != nil || origin != "" && origin != "-" {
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
		if s := strings.TrimSpace(d.Props[key].Value); s != "" && s != "-" {
			return s
		}
	}
	return ""
}

func (m *browser) datasetsView() string {
	d := m.inv.Datasets[m.dir]
	order := map[string]string{"s": "USED", "n": "NAME", "S": "SNAP", "C": "COMP"}[m.order]
	arrow := "↓"
	if m.ascending {
		arrow = "↑"
	}
	title := strings.ReplaceAll(report.Text(m.dir), "/", " / ")
	summary := fmt.Sprintf("Used %s  Avail %s  Snap %s  %d children  %s%s",
		report.Size(d.Props.Number("used")), report.Size(d.Props.Number("available")), report.Size(d.Props.Number("usedbysnapshots")), len(m.children), order, arrow)
	width := barWidth(m.width)
	fields := func(used, refer, snap, ratio, kind string) string {
		return cell(used, 11) + cell(refer, 11) + cell(snap, 11) + cell(ratio, 7) + cell(kind, 5)
	}
	header := "  " + pad("SPACE", width) + " " + fields("USED", "REFER", "SNAP", "COMP", "TYPE")
	nameWidth := m.width - 2 - lipgloss.Width(header)
	var rows []string
	for j := m.list.top; j < min(m.count(), m.list.top+m.page()); j++ {
		selected := j == m.list.at
		if j == 0 {
			rows = append(rows, marker(selected)+nameCell("..", "", "", width, selected)+dim.Render("  up"))
			continue
		}
		child := m.children[j-1]
		s := analyze.Breakdown(child.Props)
		stats := fields(report.Size(s.Used), report.Size(child.Props.Number("referenced")), report.Size(s.Snapshots), report.Ratio(model.Ratio(child.Props["compressratio"].Value)), kind(child))
		name := nameCell(child.DisplayName(), path.Base(child.Name), description(child), nameWidth, selected)
		rows = append(rows, marker(selected)+stack(s, m.largest, width)+" "+stats+name)
	}
	var legend []string
	for _, band := range bands {
		legend = append(legend, band.style.Render(band.mark)+" "+band.label)
	}
	props := m.selected().Props
	labels := []string{"Used", "Avail", "Quota", "Refquota", "Reservation"}
	keys := []string{"used", "available", "quota", "refquota", "reservation"}
	values := make([]string, len(keys))
	for i, key := range keys {
		values[i] = labels[i] + " " + report.Size(props.Number(key))
	}
	detail := strings.Join(values, "  ")
	if len(detail) > m.width-2 {
		for j, label := range []string{"U", "A", "Q", "RQ", "Res"} {
			values[j] = label + " " + report.Size(props.Number(keys[j]))
		}
		detail = strings.Join(values, " ")
	}
	return m.screen(title, summary, header+"NAME", rows, strings.Join(legend, "   "), detail,
		"↑↓ move  ← up  → open  n s S C sort  i info  t snaps  o tree  A ARC  ?  q quit")
}
