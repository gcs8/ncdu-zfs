package analyze

import (
	"cmp"
	"fmt"
	"math"
	"slices"

	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

type Offender struct {
	Type   string `json:"type"`
	Level  string `json:"level,omitempty"`
	ASize  int64  `json:"asize"`
	Blocks int64  `json:"blocks"`
}

type Range struct {
	Low  int64 `json:"low"`
	High int64 `json:"high"`
}

type Sizing struct {
	Threshold int64 `json:"threshold"`
	Small     int64 `json:"small"`
	Used      Range `json:"used"`
	Usable    Range `json:"usable"`
	Mirror2   Range `json:"raw_mirror_2"`
	Mirror3   Range `json:"raw_mirror_3"`
}

type Metadata struct {
	Allocated     int64             `json:"allocated"`
	Bytes         int64             `json:"metadata"`
	Percent       *float64          `json:"metadata_pct"`
	ZDB           *int64            `json:"zdb_metadata"`
	Computed      int64             `json:"computed_metadata"`
	BySize        []Offender        `json:"types_by_asize"`
	ByCount       []Offender        `json:"types_by_blocks"`
	LevelsBySize  []Offender        `json:"levels_by_asize"`
	LevelsByCount []Offender        `json:"levels_by_blocks"`
	Special       *zfs.ClassUsage   `json:"special"`
	Ashift        int               `json:"ashift"`
	Assumed       bool              `json:"ashift_assumed"`
	Sizing        []Sizing          `json:"sizing"`
	How           map[string]string `json:"how"`
}

func top(rows []Offender, key func(Offender) int64) []Offender {
	sorted := slices.Clone(rows)
	slices.SortStableFunc(sorted, func(a, b Offender) int { return cmp.Compare(key(b), key(a)) })
	return sorted[:min(len(sorted), 5)]
}

// Rank types independently of their levels so children don't compete
// with their own aggregates. A type without a breakdown is entirely L0.
func (m *Metadata) offenders(types []zfs.BlockType) error {
	var totals, levels []Offender
	remaining := m.Allocated
	m.Computed = m.Allocated
	for _, r := range types {
		if r.ASize > remaining {
			return fmt.Errorf("inconsistent ASIZE for %q", r.Type)
		}
		remaining -= r.ASize
		// Exclude the whole catch-all, not similarly named types like other ZAP.
		if r.Type == "other" {
			m.Computed -= r.ASize
			continue
		}
		total := Offender{Type: r.Type, ASize: r.ASize, Blocks: r.Count}
		if len(r.Levels) == 0 {
			leaf := r.TypeRow
			leaf.Level = "L0"
			r.Levels = []zfs.TypeRow{leaf}
		}
		for _, row := range r.Levels {
			if row.Level == "L0" && (r.Type == "ZFS plain file" || r.Type == "zvol object") {
				if row.ASize > total.ASize || row.Count > total.Blocks {
					return fmt.Errorf("inconsistent L0 for %q", r.Type)
				}
				m.Computed -= row.ASize
				total.ASize -= row.ASize
				total.Blocks -= row.Count
			} else if row.Count > 0 {
				levels = append(levels, Offender{row.Type, row.Level, row.ASize, row.Count})
			}
		}
		if total.Blocks > 0 {
			totals = append(totals, total)
		}
	}
	if remaining != 0 {
		return fmt.Errorf("incomplete zdb type totals")
	}
	size := func(o Offender) int64 { return o.ASize }
	count := func(o Offender) int64 { return o.Blocks }
	m.BySize, m.ByCount = top(totals, size), top(totals, count)
	m.LevelsBySize, m.LevelsByCount = top(levels, size), top(levels, count)
	return nil
}

func AnalyzeMetadata(z *zfs.ZDB, ashift int, command string) (*Metadata, error) {
	m := &Metadata{Allocated: z.Total.ASize, Ashift: ashift}
	if err := m.offenders(z.Types); err != nil {
		return nil, err
	}
	m.Bytes = m.Computed
	if z.Metadata != nil {
		m.ZDB = &z.Metadata.ASize
		m.Bytes = *m.ZDB
	}
	if m.Allocated > 0 {
		m.Percent = new(100 * float64(m.Bytes) / float64(m.Allocated))
	}
	if c, ok := z.Classes["Special"]; ok {
		m.Special = &c
	}
	if ashift == 0 {
		m.Ashift, m.Assumed = 12, true
	}
	if m.Ashift < 9 || m.Ashift > 16 {
		return nil, fmt.Errorf("invalid ashift %d", ashift)
	}
	m.How = map[string]string{
		"metadata":  command + ": Metadata Total ASIZE if present; computed = Total ASIZE - L0 ZFS plain file - L0 zvol object - other; % = 100 * metadata / Total ASIZE",
		"offenders": command + ": top types and levels by ASIZE and Blocks excluding data L0 (file/zvol) and other; unsplit types are L0",
		"sizing":    command + ": small = sum(max(psize Size, Count * 2^ashift)) for buckets <= threshold; used = [max(metadata, small), metadata + small]; usable = ceil(used / 0.75); raw = usable * mirror width",
	}
	if m.Special != nil {
		m.How["special"] = command + ": Special class bytes and used %"
	}
	for _, t := range []int64{0, 4096, 8192, 16384, 32768, 65536, 131072} {
		s, err := sizeSpecial(z.Histogram, m.Bytes, m.Ashift, t)
		if err != nil {
			return nil, err
		}
		m.Sizing = append(m.Sizing, s)
	}
	return m, nil
}

func sizeSpecial(hist []zfs.Bucket, meta int64, ashift int, t int64) (Sizing, error) {
	s := Sizing{Threshold: t}
	// The largest result is 3 * ceil(4 * high / 3). Bound the
	// accumulation before multiplying, including the sector floor.
	const limit = math.MaxInt64 / 4
	if meta > limit {
		return s, fmt.Errorf("metadata exceeds sizing range")
	}
	for _, b := range hist {
		if b.Size > t {
			continue
		}
		p := b.Physical
		left := limit - meta - s.Small
		if p.Count > left>>ashift || p.Size > left {
			return s, fmt.Errorf("special vdev estimate exceeds sizing range")
		}
		s.Small += max(p.Size, p.Count<<ashift)
	}
	s.Used = Range{max(meta, s.Small), meta + s.Small}
	s.Usable = Range{(4*s.Used.Low + 2) / 3, (4*s.Used.High + 2) / 3}
	s.Mirror2 = Range{2 * s.Usable.Low, 2 * s.Usable.High}
	s.Mirror3 = Range{3 * s.Usable.Low, 3 * s.Usable.High}
	return s, nil
}
