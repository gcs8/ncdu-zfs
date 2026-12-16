package report

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

const NoSpecial = "No active special class; no datasets traversed."

type PlacementReport struct {
	*zfs.Placement
	recorded    bool
	Traversal   *int64     `json:"traversal_metadata"`
	TraversalAt *time.Time `json:"traversal_finished_at"`
	Coverage    *float64   `json:"coverage_pct"`
	Warning     string     `json:"warning,omitempty"`
}

// Resolve the latest comparable full traversal at display time, including
// when viewing an older placement cache. Do not start one implicitly.
func Placement(v *zfs.Placement, guid, host string) PlacementReport {
	r := PlacementReport{Placement: v}
	if len(v.SpecialIDs) == 0 {
		r.Warning = NoSpecial
		return r
	}
	c, err := zfs.LatestCapture(guid, host)
	if err == nil && c == nil {
		return r
	}
	var m MetadataReport
	if err != nil || m.Analyze(c) != nil {
		r.Warning = "Cannot read cached metadata traversal"
		return r
	}
	return PlacementWithTraversal(v, &m)
}

// PlacementWithTraversal never looks outside the supplied results.
func PlacementWithTraversal(v *zfs.Placement, m *MetadataReport) PlacementReport {
	r := PlacementReport{Placement: v}
	if m == nil {
		return r
	}
	r.recorded = m.Source == "replay"
	r.Traversal = &m.Bytes
	r.TraversalAt = &m.FinishedAt
	if m.Bytes > 0 && v.Bytes != nil {
		r.Coverage = new(100 * float64(v.Bytes.Total) / float64(m.Bytes))
	}
	return r
}

type PlacementOptions struct {
	Detail, All bool
	Timeout     time.Duration // live limit; not recorded in the cache
}

func (r PlacementReport) Write(w io.Writer, asJSON bool, opt PlacementOptions) error {
	if asJSON {
		return json.NewEncoder(w).Encode(r)
	}
	_, err := fmt.Fprintln(w, strings.Join(r.Table("iec", 100, opt).Lines, "\n"))
	return err
}

// PlacementTable maps contiguous dataset lines starting at First to Rows.
// Keep this separate from the wire report: rendering must not reorder JSON.
type PlacementTable struct {
	Lines []string
	First int
	Rows  []zfs.DatasetPlacement
}

func accuracy(estimated, partial bool) string {
	label := "exact"
	if estimated {
		label = "estimated"
	}
	if partial {
		label += " (partial)"
	}
	return label
}

func datasetCount(n int) string {
	if n == 1 {
		return "1 dataset"
	}
	return fmt.Sprintf("%d datasets", n)
}

// Keep sizes with their units and names intact, even when they contain spaces.
func placementFields(width int, fields ...string) []string {
	var lines []string
	line := fields[0]
	for _, field := range fields[1:] {
		if width > 0 && ansi.StringWidth(line)+1+ansi.StringWidth(field) > width {
			lines = append(lines, strings.TrimRight(line, " "))
			line = field
		} else {
			line += " " + field
		}
	}
	return append(lines, line)
}

func (r PlacementReport) Table(u Units, width int, opt PlacementOptions) PlacementTable {
	var t PlacementTable
	add := func(line string) { t.Lines = append(t.Lines, strings.Split(ansi.Wrap(line, width, ""), "\n")...) }
	fields := func(parts ...string) { t.Lines = append(t.Lines, placementFields(width, parts...)...) }
	title := "Metadata placement: " + Text(r.Pool)
	if len(r.SpecialIDs) == 0 {
		fields(title)
		add(NoSpecial)
		return t
	}
	label := accuracy(r.Estimated, false)
	if r.Partial {
		label = "partial"
		if r.Estimated {
			label = "estimated, partial"
		}
	}
	fields(title, fmt.Sprintf("  (%s in %s, %s)", datasetCount(len(r.Datasets)), Duration(r.Duration), label))
	add("")
	b := r.Bytes
	since := b != nil && b.Since > 0
	if b == nil {
		add("Live metadata subtotal unavailable.")
	} else {
		subtotal := "Live metadata"
		if r.Partial {
			subtotal = "Live metadata (partial subtotal)"
		}
		fields(subtotal+":", u.Size(&b.Normal)+" on normal vdevs,", u.Size(&b.Special)+" on special.")
		if b.Other > 0 {
			add(u.Size(&b.Other) + " is on other or unresolved vdevs.")
		}
		switch {
		case since:
			fields("Possible spill: "+u.Size(&b.Since)+" on normal", fmt.Sprintf("since special creation (TXG %d),", r.Created), u.Size(&b.Before)+" before.")
		case b.Normal > 0 && (r.Created == 0 || b.Unknown > 0):
			add("Special creation TXG unknown; cannot date the metadata on normal vdevs.")
		case b.Normal > 0:
			add(fmt.Sprintf("All measured metadata on normal predates special creation (TXG %d).", r.Created))
		}
		if b.Normal > 0 {
			add("Metadata moves to special only when its data is rewritten.")
		}
	}
	if r.Traversal != nil {
		source := "Cached"
		if r.recorded {
			source = "Recorded"
		}
		fields(source+" metadata traversal (exact): "+u.Size(r.Traversal), "at "+r.TraversalAt.Format(time.RFC3339))
		if r.Coverage != nil {
			add(fmt.Sprintf("%s live coverage %.2f%% (different scopes and times)", accuracy(r.Estimated, r.Partial), *r.Coverage))
		}
	} else if r.Warning != "" {
		add(Text(r.Warning))
	}
	if opt.Detail {
		add(fmt.Sprintf("Special vdevs %v, finished %s", r.SpecialIDs, r.FinishedAt.Format(time.RFC3339)))
		add("ASIZE per reference, including copies. No snapshot-only blocks or pool internals.")
		add("Exact counts: sampled/eligible. Largest by dsize plus a seeded sample of the rest.")
		t.Lines = append(t.Lines, "Pool live subtotal "+r.split(u, b, r.Estimated, r.Partial))
		for _, d := range r.Datasets {
			t.Lines = append(t.Lines, "")
			t.Lines = append(t.Lines, r.Breakdown(u, d, 0)...)
		}
	} else {
		r.summary(&t, u, width, opt.All, since)
		add("")
		hint := "Per-type detail: placement --detail."
		if r.Estimated {
			hint = "~ estimated from a sample. " + hint
		}
		if r.Partial {
			add("! partial: missing datasets and groups excluded.")
		}
		add(hint)
	}
	if r.Partial {
		add("")
		t.Lines = append(t.Lines, r.incomplete(opt.Timeout, width)...)
	}
	return t
}

func (r PlacementReport) datasetName(name string) string {
	if name == r.Pool {
		return "/"
	}
	return Text(strings.TrimPrefix(name, r.Pool+"/"))
}

func (r PlacementReport) summary(t *PlacementTable, u Units, width int, all, since bool) {
	rows := slices.Clone(r.Datasets)
	zfs.SortPlacement(rows)
	var small, special, neither int
	var rest int64
	for _, d := range rows {
		b := d.Bytes
		switch {
		case all || d.Partial || b == nil:
			// A partial measurement cannot establish an upper bound.
		case b.Normal == 0 && b.Special == 0:
			neither++
			continue
		case b.Normal == 0 && b.Special == b.Total:
			special++
			continue
		case b.Normal > 0 && len(t.Rows) >= 25 && b.Normal < 100<<20:
			small++
			rest += b.Normal
			continue
		}
		t.Rows = append(t.Rows, d)
	}
	if len(t.Rows) > 0 {
		header := placementPrefix("NORMAL", "SPECIAL", "NORMAL%", "SINCE", "MOSTLY", since, width)
		t.Lines = append(t.Lines, "", header+"  DATASET")
		t.First = len(t.Lines)
		for _, d := range t.Rows {
			normal, special, pct, recent, mostly := "?", "?", "?", "?", "-"
			if b := d.Bytes; b != nil {
				normal, special, recent = u.Size(&b.Normal), u.Size(&b.Special), u.Size(&b.Since)
				if b.Total > 0 {
					pct = fmt.Sprintf("%.0f%%", 100*float64(b.Normal)/float64(b.Total))
					switch {
					case pct == "100%" && (b.Special > 0 || b.Other > 0):
						pct = ">99%"
					case pct == "0%" && b.Normal > 0:
						pct = "<1%"
					}
				}
				var largest int64
				for _, g := range d.Types {
					if g.Bytes != nil && g.Bytes.Normal > largest {
						largest = g.Bytes.Normal
						mostly = strings.ReplaceAll(Text(g.Type), "_", " ")
					}
				}
			}
			prefix := placementPrefix(normal, special, pct, recent, mostly, since, width)
			marks := ""
			if d.Estimated {
				marks += "~"
			}
			if d.Partial {
				marks += "!"
			}
			name := shortDataset(r.datasetName(d.Name), width-ansi.StringWidth(prefix)-2)
			t.Lines = append(t.Lines, prefix+fmt.Sprintf("%-2s", marks)+name)
		}
	}
	if small > 0 {
		t.Lines = append(t.Lines, fmt.Sprintf("%s under 100 MiB on normal vdevs: %s total", datasetCount(small), u.Size(&rest)))
	}
	if special > 0 {
		t.Lines = append(t.Lines, datasetCount(special)+" entirely on special")
	}
	if neither > 0 {
		t.Lines = append(t.Lines, datasetCount(neither)+" with no measured metadata on normal or special")
	}
}

func placementPrefix(normal, special, pct, recent, mostly string, since bool, width int) string {
	gap := "  "
	if width < 80 {
		gap = " "
	}
	prefix := fmt.Sprintf("%11s%s%11s%s%7s%s", normal, gap, special, gap, pct, gap)
	if since {
		prefix += fmt.Sprintf("%11s%s", recent, gap)
	}
	size := min(13, width-len(prefix)-len(gap)-9)
	return prefix + fmt.Sprintf("%-*s", size, ansi.Truncate(mostly, size, "…")) + gap
}

func shortDataset(name string, width int) string {
	n := ansi.StringWidth(name)
	if n <= width {
		return name
	}
	leaf := name[strings.LastIndex(name, "/")+1:]
	left := max(1, min(width/2, width-2-ansi.StringWidth(leaf)))
	// A cut through a wide glyph can keep the whole glyph. Give the
	// suffix priority, then fit the prefix in the remaining cells.
	suffix := ansi.TruncateLeft(name, n-width+left+1, "")
	return ansi.Truncate(name, width-1-ansi.StringWidth(suffix), "") + "…" + suffix
}

// Group identical failures without turning a failed type into a zero or
// attributing the current invocation's deadline to a cached result.
func (r PlacementReport) incomplete(limit time.Duration, width int) []string {
	names := map[string][]string{}
	var reasons []string
	add := func(name, kind, reason string) {
		if strings.HasPrefix(reason, "output limit (") {
			reason += "; raise --zdb-output-limit"
		}
		if reason == "timeout" {
			reason = "timed out"
			if limit > 0 {
				reason += " after " + limit.String()
			}
			reason += "; raise --zdb-timeout"
		}
		key := Text(kind) + " " + Text(reason)
		if names[key] == nil {
			reasons = append(reasons, key)
		}
		names[key] = append(names[key], r.datasetName(name))
	}
	for _, d := range r.Datasets {
		if d.Unavailable != "" {
			add(d.Name, "dataset", d.Unavailable)
		}
		for _, g := range d.Types {
			if g.Unavailable != "" {
				add(d.Name, strings.ReplaceAll(g.Type, "_", " "), g.Unavailable)
			}
		}
	}
	var lines []string
	for _, key := range reasons {
		heading := "Incomplete (" + datasetCount(len(names[key])) + ","
		lines = append(lines, placementFields(width, heading, key+"):")...)
		for _, name := range names[key] {
			lines = append(lines, "  "+name)
		}
	}
	return lines
}

func (r PlacementReport) split(u Units, s *block.Split, estimated, partial bool) string {
	if s == nil {
		return "unavailable"
	}
	text := fmt.Sprintf("%s: %s total, %s special, %s normal", accuracy(estimated, partial), u.Size(&s.Total), u.Size(&s.Special), u.Size(&s.Normal))
	if s.Normal > 0 {
		if r.Created == 0 {
			text += " (birth split unknown)"
		} else {
			text += fmt.Sprintf(" (%s before, %s since)", u.Size(&s.Before), u.Size(&s.Since))
		}
	}
	if s.Other > 0 {
		text += ", " + u.Size(&s.Other) + " other/unresolved vdev"
	}
	return text
}

// Breakdown uses width zero for unwrapped CLI detail.
func (r PlacementReport) Breakdown(u Units, d zfs.DatasetPlacement, width int) []string {
	var lines []string
	add := func(label, split, reason string) {
		parts := []string{label + " "}
		for field := range strings.SplitAfterSeq(split, ",") {
			parts = append(parts, strings.TrimPrefix(field, " "))
		}
		if reason != "" {
			parts = append(parts, Text(reason))
		}
		lines = append(lines, placementFields(width, parts...)...)
	}
	name := r.datasetName(d.Name)
	if width > 0 {
		name = shortDataset(name, width)
	}
	add(name, r.split(u, d.Bytes, d.Estimated, d.Partial), d.Unavailable)
	for _, g := range d.Types {
		if g.Bytes != nil && g.Bytes.Total == 0 && g.Unavailable == "" {
			continue
		}
		label := fmt.Sprintf("  %s %d/%d", Text(g.Type), g.Sampled, g.Population)
		add(label, r.split(u, g.Bytes, g.Estimated, false), g.Unavailable)
	}
	return lines
}
