package report

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/runner"
)

// Command renders an argv for the shell on the inspected host.
func Command(argv ...string) string {
	words := slices.Clone(argv)
	for i, arg := range words {
		if !shellSafe.MatchString(arg) {
			words[i] = runner.Quote(arg)
		}
	}
	return strings.Join(words, " ")
}

type MetadataReport struct {
	Pool     string         `json:"pool"`
	Host     string         `json:"host,omitempty"`
	Command  string         `json:"command,omitempty"`
	Warning  string         `json:"warning,omitempty"`
	Source   string         `json:"source"`
	CacheAge *time.Duration `json:"cache_age_ns,omitempty"`
	*analyze.Metadata
}

func (r MetadataReport) Write(w io.Writer, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(w).Encode(r)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Pool %s (%s)\n", Text(r.Pool), Text(r.Source))
	if r.Host != "" {
		fmt.Fprintln(&b, "Host:", Text(r.Host))
	}
	if r.Command != "" {
		fmt.Fprintln(&b, "Command:", r.Command)
	}
	if r.Warning != "" {
		fmt.Fprintln(&b, "Warning:", Text(r.Warning))
	}
	if r.CacheAge != nil {
		fmt.Fprintln(&b, "Cache age:", r.CacheAge.Round(time.Second))
	}
	if r.Metadata != nil {
		writeMetadata(&b, r.Metadata)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func percent(v *float64) string {
	if v == nil {
		return "?"
	}
	return fmt.Sprintf("%.2f%%", *v)
}

func interval(r analyze.Range) string {
	if r.Low == r.High {
		return Size(&r.Low)
	}
	return Size(&r.Low) + " .. " + Size(&r.High)
}

func writeMetadata(b *strings.Builder, m *analyze.Metadata) {
	source := "computed (no Metadata Total)"
	if m.ZDB != nil {
		source = "zdb Metadata Total; computed " + Size(&m.Computed)
	}
	fmt.Fprintf(b, "Metadata: %s, %s of %s allocated (%s)\n", Size(&m.Bytes), percent(m.Percent), Size(&m.Allocated), source)
	for _, note := range m.Notes {
		fmt.Fprintln(b, Text(note))
	}
	if m.Other != nil && *m.Other > 0 {
		fmt.Fprintf(b, "Other: %s ASIZE omitted by zdb Metadata Total (may include BRT and livelists)\n", Size(m.Other))
	}
	fmt.Fprintf(b, "Special-eligible metadata: %s current ASIZE; %s estimated on mirror\n", interval(m.Eligible), interval(m.Footprint))
	for _, warning := range m.Warnings {
		fmt.Fprintln(b, "Warning:", Text(warning))
	}
	if c := m.Special; c != nil {
		label := "Current special class (zpool, at capture)"
		if m.SpecialSource == "zdb" {
			label = "Special class (zdb, may lag live allocation (log spacemap))"
		}
		fmt.Fprintf(b, "%s: %s (%s used)\n", label, Size(c.Allocated), percent(c.UsedPct))
	} else if m.SpecialSource == "zpool" {
		fmt.Fprintln(b, "Current special class (zpool, at capture): none")
	}
	for _, list := range []struct {
		title string
		rows  []analyze.Offender
	}{
		{"types by ASIZE", m.BySize}, {"types by blocks", m.ByCount},
		{"levels by ASIZE", m.LevelsBySize}, {"levels by blocks", m.LevelsByCount},
	} {
		fmt.Fprintln(b, "Top metadata", list.title)
		for _, o := range list.rows {
			name := strings.TrimSpace(o.Level + " " + o.Type)
			fmt.Fprintf(b, "  %-32s %12s  %d blocks\n", Text(name), Size(&o.ASize), o.Blocks)
		}
	}
	fmt.Fprintf(b, "Special vdev estimates (ashift %d", m.Ashift)
	if m.Assumed {
		fmt.Fprint(b, " assumed")
	}
	fmt.Fprintf(b, ", redundant_metadata=%s", m.RedundantMetadata)
	if m.AssumedPolicy {
		fmt.Fprint(b, " assumed")
	}
	fmt.Fprintln(b, "); 25% recommended headroom for metadata only; 25% default spill reserve for small data")
	table := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "Threshold\tSmall file data\tUsed\tLikely\tUsable at 75%\tRaw 2-way\tRaw 3-way")
	var reason string
	for _, s := range m.Sizing {
		threshold := Size(&s.Threshold)
		if s.Threshold == 0 {
			threshold = "metadata only"
		}
		likely := Size(s.Likely)
		if s.Likely == nil {
			likely = "—"
			reason = s.Reason
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", threshold, interval(s.Small), interval(s.Used), likely,
			interval(s.Usable), interval(s.Mirror2), interval(s.Mirror3))
	}
	table.Flush()
	if reason != "" {
		fmt.Fprintln(b, "— Likely unavailable:", reason)
	}
	for _, key := range slices.Sorted(maps.Keys(m.How)) {
		fmt.Fprintf(b, "How (%s): %s\n", key, Text(m.How[key]))
	}
}
