package report

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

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

func (r PlacementReport) Write(w io.Writer, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(w).Encode(r)
	}
	_, err := fmt.Fprintln(w, strings.Join(r.Lines("iec"), "\n"))
	return err
}

func (r PlacementReport) Lines(u Units) []string {
	lines := []string{"Metadata placement / " + Text(r.Pool)}
	if len(r.SpecialIDs) == 0 {
		return append(lines, NoSpecial)
	}
	txg := "unknown"
	if r.Created != 0 {
		txg = fmt.Sprint(r.Created)
	}
	lines = append(lines, fmt.Sprintf("Special vdevs %v, earliest create_txg %s", r.SpecialIDs, txg),
		fmt.Sprintf("%d datasets, finished %s in %s", len(r.Datasets), r.FinishedAt.Format(time.RFC3339), Duration(r.Duration)),
		"ASIZE per reference, including copies. No snapshot-only blocks or pool internals.",
		"Exact counts: sampled/eligible. Largest by dsize plus a seeded sample of the rest.")
	accuracy := func(estimated, partial bool) string {
		label := "exact"
		if estimated {
			label = "estimated"
		}
		if partial {
			label += " (partial)"
		}
		return label
	}
	split := func(s *block.Split, estimated, partial bool) string {
		if s == nil {
			return "unavailable"
		}
		text := fmt.Sprintf("%s: %s total, %s special, %s normal", accuracy(estimated, partial), u.Size(&s.Total), u.Size(&s.Special), u.Size(&s.Normal))
		if r.Created == 0 {
			text += " (birth split unknown)"
		} else {
			text += fmt.Sprintf(" (%s before, %s since)", u.Size(&s.Before), u.Size(&s.Since))
		}
		if s.Other > 0 {
			text += ", " + u.Size(&s.Other) + " other/unresolved vdev"
		}
		return text
	}
	lines = append(lines, "Pool live subtotal "+split(r.Bytes, r.Estimated, r.Partial))
	if r.Partial {
		lines = append(lines, "Incomplete: unavailable datasets and groups excluded.")
	}
	if r.Bytes != nil && r.Bytes.Since > 0 {
		lines = append(lines, "Normal metadata at or after special creation: check for spill.")
	}
	if r.Traversal != nil {
		source := "Cached"
		if r.recorded {
			source = "Recorded"
		}
		text := source + " metadata traversal (exact): " + u.Size(r.Traversal) + " at " + r.TraversalAt.Format(time.RFC3339)
		if r.Coverage != nil {
			text += fmt.Sprintf("; %s live coverage %.2f%% (different scopes and times)", accuracy(r.Estimated, r.Partial), *r.Coverage)
		}
		lines = append(lines, text)
	} else if r.Warning != "" {
		lines = append(lines, r.Warning)
	} else {
		lines = append(lines, "Coverage unknown: no cached metadata traversal.")
	}
	for _, d := range r.Datasets {
		lines = append(lines, "", strings.TrimRight(Text(d.Name)+"  "+split(d.Bytes, d.Estimated, d.Partial)+" "+Text(d.Unavailable), " "))
		for _, g := range d.Types {
			line := fmt.Sprintf("  %s %d/%d  %s %s", Text(g.Type), g.Sampled, g.Population, split(g.Bytes, g.Estimated, false), Text(g.Unavailable))
			lines = append(lines, strings.TrimRight(line, " "))
		}
	}
	return lines
}
