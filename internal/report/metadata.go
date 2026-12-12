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
	"github.com/gcs8/ncdu-zfs/internal/zfs"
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

// Analyze interprets live and cached results identically in both interfaces.
func (r *MetadataReport) Analyze(capture *zfs.Capture) error {
	z, err := zfs.ParseZDB(capture.Stdout)
	if err != nil {
		return err
	}
	r.Metadata, err = analyze.AnalyzeMetadata(z, *capture, Command(capture.Argv...))
	if err != nil {
		return err
	}
	how := Command("zpool", "get", "-Hp", "-o", "value", "ashift", r.Pool)
	if r.Assumed {
		how += ": 0 (auto); assumed 12"
	}
	r.How["ashift"] = how
	if !r.CopiesAssumed {
		r.How["copies"] = zfs.CopiesCommand + " " + Command(r.Pool) + ": maximum at capture, not historical settings"
	}
	if capture.Classes != nil {
		r.How["special"] = Command("zpool", "list", "-vp", r.Pool) + ": sum top-level special ALLOC at capture; % = 100 * ALLOC / SIZE; zdb -L can lag with log_spacemap"
	}
	return nil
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
		writeSummary(&b, r.Metadata)
		writeRankings(&b, r.Metadata)
		writeSizing(&b, r.Metadata, 0)
		writeHow(&b, r.Metadata)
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

func writeSummary(b *strings.Builder, m *analyze.Metadata) {
	source := "computed, no Metadata Total"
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
}

func writeRankings(b *strings.Builder, m *analyze.Metadata) {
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
}

func writeSizing(b *strings.Builder, m *analyze.Metadata, width int) {
	fmt.Fprintf(b, "Special vdev estimates (ashift %d", m.Ashift)
	if m.Assumed {
		fmt.Fprint(b, " assumed")
	}
	fmt.Fprintf(b, "; %s); 25%% recommended headroom for metadata only; 25%% default spill reserve for small data\n", m.CopiesLabel())
	// On a terminal compact the ranges before dropping the raw columns.
	columns, padding := 6, 2
	header := "Threshold"
	if width > 0 {
		padding = 1
		header = "Limit"
		if width < 118 {
			columns = 5
		}
		if width < 96 {
			columns = 4
		}
		if width < 78 {
			columns = 3
		}
	}
	table := tabwriter.NewWriter(b, 0, 0, padding, ' ', 0)
	labels := []string{header, "Small file data", "Used", "Usable at 75%", "Raw 2-way", "Raw 3-way"}
	fmt.Fprintln(table, strings.Join(labels[:columns], "\t"))
	for _, s := range m.Sizing {
		threshold := Size(&s.Threshold)
		if s.Threshold == 0 {
			threshold = "metadata only"
		}
		row := []string{threshold, interval(s.Small), interval(s.Used), interval(s.Usable), interval(s.Mirror2), interval(s.Mirror3)}
		if width > 0 {
			if s.Threshold == 0 {
				row[0] = "Meta"
			} else {
				row[0] = fmt.Sprintf("%d KiB", s.Threshold>>10)
			}
			for i := 1; i < columns; i++ {
				row[i] = strings.ReplaceAll(strings.ReplaceAll(row[i], " .. ", "–"), " ", "")
			}
		}
		fmt.Fprintln(table, strings.Join(row[:columns], "\t"))
	}
	table.Flush()
}

// MetadataLines puts the sizing table above the longer rankings in a TUI.
func MetadataLines(m *analyze.Metadata, width int, how bool) []string {
	var b strings.Builder
	if how {
		writeHow(&b, m)
	} else {
		writeSummary(&b, m)
		writeSizing(&b, m, width)
		writeRankings(&b, m)
	}
	return strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
}

func writeHow(b *strings.Builder, m *analyze.Metadata) {
	for _, key := range slices.Sorted(maps.Keys(m.How)) {
		fmt.Fprintf(b, "How (%s): %s\n", key, Text(m.How[key]))
	}
}
