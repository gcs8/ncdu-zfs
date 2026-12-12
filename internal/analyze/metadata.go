package analyze

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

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
	Small     Range `json:"small"`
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
	Other         *int64            `json:"other_asize"`
	Eligible      Range             `json:"special_metadata_asize"`
	Footprint     Range             `json:"special_metadata_mirror"`
	Warnings      []string          `json:"warnings,omitempty"`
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

func nonMetadata(t string) bool {
	switch t {
	case "ZFS plain file", "zvol object", "other uint8[]", "other uint64[]", "other ZAP":
		return true
	}
	return false
}

// Partition each type once. A type with no breakdown is all L0; a
// breakdown may omit L0 if all the leaf blocks are embedded.
func (m *Metadata) classify(z *zfs.ZDB, plan *mirrorPlan) error {
	var totals, levels []Offender
	_, dedup := z.Classes["Dedup"]
	remaining := m.Allocated
	m.Computed = m.Allocated
	for _, r := range z.Types {
		if r.ASize > remaining {
			return fmt.Errorf("inconsistent ASIZE for %q", r.Type)
		}
		remaining -= r.ASize
		// OpenZFS 2.2 also omits the synthetic deferred-free row from
		// Metadata Total. It still consumes special-class space.
		if r.Type == "deferred free" {
			m.Computed -= r.ASize
			m.Eligible.Low += r.ASize
			m.Eligible.High += r.ASize
			if err := plan.account(r.TypeRow, specialMetadata); err != nil {
				return err
			}
			continue
		}
		if r.Type == "other" {
			m.Other = &r.ASize
			m.Computed -= r.ASize
			m.Eligible.High += r.ASize
			if err := plan.account(r.TypeRow, possibleMetadata); err != nil {
				return err
			}
			continue
		}
		total := Offender{Type: r.Type, ASize: r.ASize, Blocks: r.Count}
		if len(r.Levels) == 0 {
			leaf := r.TypeRow
			leaf.Level = "L0"
			r.Levels = []zfs.TypeRow{leaf}
		}
		if r.Type == "ZFS plain file" || r.Type == "zvol object" {
			total.Type += " (indirect)"
		}
		eligible := r.Type != "ZIL intent log" && !(dedup && (strings.HasPrefix(r.Type, "DDT") || strings.HasPrefix(r.Type, "FDT")))
		for _, row := range r.Levels {
			kind := specialMetadata
			switch {
			case row.Level == "L0" && nonMetadata(row.Type):
				if row.ASize > total.ASize || row.Count > total.Blocks {
					return fmt.Errorf("inconsistent L0 for %q", r.Type)
				}
				m.Computed -= row.ASize
				total.ASize -= row.ASize
				total.Blocks -= row.Count
				kind = notSpecial
				if row.Type == "ZFS plain file" {
					kind = fileData
				}
				if row.Type == "zvol object" && row.Count > 0 {
					m.Warnings = append(m.Warnings, "Zvol L0 never qualifies. Mixed histogram buckets can widen the file-data range.")
				}
			default:
				if !eligible {
					kind = notSpecial
				}
				if row.Count > 0 {
					levels = append(levels, Offender{total.Type, row.Level, row.ASize, row.Count})
				}
			}
			if err := plan.account(row, kind); err != nil {
				return err
			}
		}
		if eligible {
			m.Eligible.Low += total.ASize
			m.Eligible.High += total.ASize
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
	if ashift == 0 {
		m.Ashift, m.Assumed = 12, true
	}
	if m.Ashift < 9 || m.Ashift > 16 {
		return nil, fmt.Errorf("invalid ashift %d", ashift)
	}
	plan := mirrorPlan{sector: 1 << m.Ashift}
	if err := m.classify(z, &plan); err != nil {
		return nil, err
	}
	m.Footprint = plan.metadata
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
	if z.Ganged != nil && *z.Ganged > 0 {
		m.Warnings = append(m.Warnings, "Ganged blocks: extra headers and padding may increase allocation.")
	}
	if z.Deduped != nil && *z.Deduped > 0 {
		m.Warnings = append(m.Warnings, "Deduped blocks may be counted more than once.")
	}
	if z.Cloned != nil && *z.Cloned > 0 {
		m.Warnings = append(m.Warnings, "Cloned blocks may be counted more than once.")
	}
	m.How = map[string]string{
		"metadata":  command + ": Metadata Total or computed = Total ASIZE minus other, deferred free and L0 of plain file, zvol, other uint8[], other uint64[], other ZAP; % of Total ASIZE",
		"offenders": command + ": top metadata types and levels by ASIZE and Blocks; unsplit types are L0",
		"eligible":  command + ": computed + deferred free minus ZIL and dedicated Dedup-class DDT; upper includes other (e.g. BRT, livelists)",
		"mirror":    command + ": estimate 2-3 metadata copies, no RAIDZ parity; one copy per type/level: [ceil(PSIZE/S), floor((PSIZE + Count*(S-512))/S)] sectors, S=2^ashift",
		"small":     command + ": PSIZE buckets [B,2B); only exact T qualifies at B=T. Low subtracts excluded blocks and one metadata copy; cap high at sector-rounded plain-file L0 PSIZE (one copy), never zvol L0",
		"sizing":    command + ": used = mirror metadata + small file data; usable = ceil(used / 0.75) for recommended metadata-only headroom or default small-block spill reserve; raw = usable * mirror width",
	}
	if m.Special != nil {
		m.How["special"] = command + ": Special class bytes and used % (may lag live allocation)"
	}
	var priorLow int64
	for _, t := range []int64{0, 4096, 8192, 16384, 32768, 65536, 131072} {
		s, err := plan.size(z.Histogram, t, priorLow)
		if err != nil {
			return nil, err
		}
		m.Sizing = append(m.Sizing, s)
		priorLow = s.Small.Low
	}
	return m, nil
}
