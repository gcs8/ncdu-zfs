package ui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/sharing"
)

const sharingKeys = "d DDT   D histogram after d   t BRT   T by vdev"

func (m *browser) sharingInventory() []string {
	p := m.evidence.pool.Props
	ratio := func(k string) string { return report.Ratio(model.Ratio(p[k].Value)) }
	rows := []string{sharingKeys, "Pool only · dedupratio " + ratio("dedupratio")}
	if sharing.Version(m.inv.Version) == 1 {
		rows = append(rows, "BRT unsupported on OpenZFS 2.1")
	} else {
		rows = append(rows, "BRT used "+m.size(p.Number("bcloneused"))+"  saved "+m.size(p.Number("bclonesaved"))+"  ratio "+ratio("bcloneratio"))
	}
	if ds := m.selected(); ds != nil {
		prop := ds.Props
		rows = append(rows, strings.Split(ansi.Hardwrap("Dataset "+known(ds.Name), max(1, m.width-2), true), "\n")...)
		rows = append(rows, "  dedup ?  cloned ? (pool only)",
			"               LOGICAL       REPORTED      COMPRESSION")
		for _, row := range [][]string{{"Referenced", "logicalreferenced", "referenced", "refcompressratio"}, {"Inclusive", "logicalused", "used", "compressratio"}} {
			rows = append(rows, fmt.Sprintf("%-11s %12s   %12s   %12s", row[0], m.size(prop.Number(row[1])), m.size(prop.Number(row[2])), report.Ratio(model.Ratio(prop[row[3]].Value))))
		}
	}
	return rows
}

func (m *browser) sharingRows() []string {
	p := m.evidence
	r := p.data.Sharing
	rows := []string{"Pool only · not dataset savings or reclaimable space"}
	switch {
	case r.Unsupported:
		rows = append(rows, "BRT unsupported on this pool")
	case r.Empty && (p.flag == "-T" || p.flag == "-TT"):
		rows = append(rows, "BRT empty")
	case r.Clone != nil:
		rows = append(rows, fmt.Sprintf("BRT · used %d B  saved %d B  ratio %sx", r.Clone.Used, r.Clone.Saved, r.Clone.Ratio))
		if len(r.Vdevs) == 0 {
			rows = append(rows, "T previews per-vdev references")
		} else {
			for _, v := range r.Vdevs {
				if c := v.Counts; c != nil {
					rows = append(rows, fmt.Sprintf("Vdev %d · refcnt %d  used %d B  saved %d B", v.ID, c.Refs, c.Used, c.Saved))
				} else {
					rows = append(rows, fmt.Sprintf("Vdev %d · empty", v.ID))
				}
			}
		}
	default:
		if r.Empty {
			rows = append(rows, "All DDTs are empty")
			if slices.ContainsFunc(r.Tables, func(t sharing.Table) bool { return !t.LogsNotCreated }) {
				rows = append(rows, "Pending / unflushed metadata · not dedup savings")
			}
		} else {
			a := r.Ratio
			rows = append(rows, fmt.Sprintf("DDT · dedup %sx  compress %sx  copies %sx", a.Dedup, a.Compress, a.Copies))
		}
		for _, t := range r.Tables {
			kind := "legacy"
			if t.Fast {
				kind = "FDT"
			}
			if t.Flat {
				kind += " flat"
			}
			if t.Logged {
				kind += " + log"
			}
			rows = append(rows, fmt.Sprintf("%s · %s", t.Checksum, kind))
			if t.LogsNotCreated {
				rows = append(rows, "  no entries (logs not created)")
				continue
			}
			for _, c := range t.Classes {
				unit, size := "B total", c.Total
				if c.PerEntry != nil {
					unit, size = "B/entry (truncated)", c.PerEntry
				}
				rows = append(rows, fmt.Sprintf("  zap %-9s %d entries", c.Name, c.Entries), fmt.Sprintf("    disk %d  fill %d  %s", size.Disk, size.Fill, unit))
			}
			for i, l := range t.Logs {
				state := ""
				if l.Flushing {
					state = " flushing"
				}
				if l.Checkpoint {
					state += " checkpoint"
				}
				rows = append(rows, fmt.Sprintf("  log %d%s · %d entries  length %d B  TXG %d", i, state, l.Entries, l.Length, l.TXG))
			}
		}
		if r.Empty {
			break
		}
		if p.flag == "-D" {
			switch err := r.Budget(); {
			case err != nil:
				rows = append(rows, "Histogram refused: "+err.Error())
			case p.cached:
				rows = append(rows, "Refresh with r before requesting a histogram")
			default:
				rows = append(rows, "D previews aggregate reference buckets")
			}
		} else {
			rows = append(rows, "Refcnt lower bound · rounded binary units, not exact bytes",
				"             Allocated                   Referenced",
				"refcnt blocks LSIZE PSIZE DSIZE   blocks LSIZE PSIZE DSIZE")
			for _, b := range r.Histogram {
				columns := func(v [4]string) string { return fmt.Sprintf("%6s %5s %5s %5s", v[0], v[1], v[2], v[3]) }
				rows = append(rows, fmt.Sprintf("%6s %s   %s", b.Refcnt, columns(b.Allocated), columns(b.Referenced)))
			}
		}
	}
	var out []string
	for _, line := range rows {
		out = append(out, strings.Split(ansi.Hardwrap(line, max(1, m.width-2), true), "\n")...)
	}
	return out
}
