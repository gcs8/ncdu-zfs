package ui

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/report"
)

const logKeys = "z intent   Z counts after z   H commands   I internal (TXG) after H"

func (m *browser) logRows() []string {
	p := m.evidence
	log := p.data.Logs
	if v := log.Intent; v != nil {
		rows := strings.Split(ansi.Hardwrap("Intent log · "+report.Text(p.plan.Dataset), max(1, m.width-2), true), "\n")
		rows = append(rows, "A transient view, not a measure of synchronous writes.")
		if h := v.Header; h == nil {
			rows = append(rows, "no log chain present now")
		} else {
			rows = append(rows,
				fmt.Sprintf("Claim TXG        %d", h.ClaimTXG),
				fmt.Sprintf("Claim block seq  %d", h.ClaimBlock),
				fmt.Sprintf("Claim record seq %d", h.ClaimRecord),
				fmt.Sprintf("Replay sequence  %d", h.Replay),
				fmt.Sprintf("Flags            0x%x", h.Flags))
		}
		switch {
		case p.flag == "-i" && p.cached:
			rows = append(rows, "r for a fresh header before requesting counts.")
		case p.flag == "-i":
			rows = append(rows, "Z to plan a second read for surviving record counts.")
		case v.Counts == nil:
			rows = append(rows, "No per-type counts reported.")
		default:
			rows = append(rows, fmt.Sprintf("Records printed: %d · coverage may be partial", v.Counts["Total"]))
			for _, key := range slices.Sorted(maps.Keys(v.Counts)) {
				if key != "Total" {
					rows = append(rows, fmt.Sprintf("  %-24s %6d", key, v.Counts[key]))
				}
			}
		}
		return rows
	}
	h := log.History
	rows := []string{
		fmt.Sprintf("%d events printed · wrap and lost-record count unknown", h.All.Count),
		"Host time (zone unknown) · categories, not proof of success.",
		"Not an audit trail. First and last follow print order.",
	}
	commands := p.flag == block.CommandHistory
	if commands {
		rows = append(rows, "Command history · I to plan internal events (TXG).")
	} else if strings.HasPrefix(p.plan.Build, "zfs-2.1.") {
		rows = append(rows, "2.1 prints only dated commands and legacy internal events.")
	}
	if h.All.Count == 0 {
		return rows
	}
	rows = append(rows, fmt.Sprintf("%-12s %8s  %-19s  %s", "CATEGORY", "COUNT", "FIRST", "LAST"))
	summary := func(name string, s block.EventStats) {
		rows = append(rows, fmt.Sprintf("%-12s %8d  %-19s  %s", name, s.Count, s.First, s.Last))
		if s.FirstTXG != nil {
			rows = append(rows, fmt.Sprintf("  First/last TXG: %d / %d", *s.FirstTXG, *s.LastTXG))
		}
	}
	summary("All", h.All)
	for _, k := range slices.Sorted(maps.Keys(h.ByCategory)) {
		summary(k, h.ByCategory[k])
	}
	if older := h.All.Count - len(log.Events); older > 0 {
		rows = append(rows, fmt.Sprintf("%d older events summarized, not listed", older))
	}
	rows = append(rows, "Newest printed entry first.")
	if commands {
		rows = append(rows, "HOST TIME            CATEGORY")
		for _, e := range slices.Backward(log.Events) {
			rows = append(rows, e.Time+"  "+e.Category)
		}
		return rows
	}
	rows = append(rows, fmt.Sprintf("%-19s  %20s  %s", "HOST TIME", "TXG", "CATEGORY"))
	for _, e := range slices.Backward(log.Events) {
		txg := "?"
		if e.TXG != nil {
			txg = fmt.Sprint(*e.TXG)
		}
		rows = append(rows, fmt.Sprintf("%-19s  %20s  %s", known(e.Time), txg, e.Category))
	}
	return rows
}
