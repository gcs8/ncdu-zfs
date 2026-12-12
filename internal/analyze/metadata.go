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
	Likely    *int64 `json:"likely"`
	Reason    string `json:"likely_unavailable,omitempty"`
	Threshold int64  `json:"threshold"`
	Small     Range  `json:"small"`
	Used      Range  `json:"used"`
	Usable    Range  `json:"usable"`
	Mirror2   Range  `json:"raw_mirror_2"`
	Mirror3   Range  `json:"raw_mirror_3"`
}

type SpecialUsage struct {
	Allocated *int64   `json:"allocated"`
	Size      *int64   `json:"size,omitempty"`
	UsedPct   *float64 `json:"used_pct"`
}

type Metadata struct {
	SpecialSource     string            `json:"special_source,omitempty"`
	Notes             []string          `json:"notes,omitempty"`
	RedundantMetadata string            `json:"redundant_metadata"`
	AssumedPolicy     bool              `json:"redundant_metadata_assumed"`
	Allocated         int64             `json:"allocated"`
	Bytes             int64             `json:"metadata"`
	Percent           *float64          `json:"metadata_pct"`
	ZDB               *int64            `json:"zdb_metadata"`
	Computed          int64             `json:"computed_metadata"`
	Other             *int64            `json:"other_asize"`
	Eligible          Range             `json:"special_metadata_asize"`
	Footprint         Range             `json:"special_metadata_mirror"`
	Warnings          []string          `json:"warnings,omitempty"`
	BySize            []Offender        `json:"types_by_asize"`
	ByCount           []Offender        `json:"types_by_blocks"`
	LevelsBySize      []Offender        `json:"levels_by_asize"`
	LevelsByCount     []Offender        `json:"levels_by_blocks"`
	Special           *SpecialUsage     `json:"special"`
	Ashift            int               `json:"ashift"`
	Assumed           bool              `json:"ashift_assumed"`
	Sizing            []Sizing          `json:"sizing"`
	How               map[string]string `json:"how"`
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
		// Deferred BPs may come from any class. Neither bucket is
		// guaranteed metadata or part of zdb's Metadata Total.
		if r.Type == "other" || r.Type == "deferred free" {
			if r.Type == "other" {
				m.Other = &r.ASize
			} else if r.Count > 0 {
				m.Notes = append(m.Notes, fmt.Sprintf("%d deferred frees pending; recently freed blocks of any type, upper bound only", r.Count))
			}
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
		if nonMetadata(r.Type) {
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

func AnalyzeMetadata(z *zfs.ZDB, capture zfs.Capture, command string) (*Metadata, error) {
	ashift := capture.Ashift
	m := &Metadata{Allocated: z.Total.ASize, Ashift: ashift}
	if ashift == 0 {
		m.Ashift, m.Assumed = 12, true
	}
	if m.Ashift < 9 || m.Ashift > 16 {
		return nil, fmt.Errorf("invalid ashift %d", ashift)
	}
	policy := capture.RedundantMetadata
	switch policy {
	case "all", "most", "some", "none":
	default:
		policy = "all"
		m.AssumedPolicy = true
	}
	m.RedundantMetadata = policy
	plan := mirrorPlan{sector: 1 << m.Ashift, policy: policy, raidzOnly: z.RAIDZOnly}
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
	if capture.Classes != nil {
		m.SpecialSource = "zpool"
		if c, ok := capture.Classes["special"]; ok {
			m.Special = &SpecialUsage{Allocated: c.Allocated, Size: c.Size}
			if c.Allocated != nil && c.Size != nil && *c.Size > 0 {
				m.Special.UsedPct = new(100 * float64(*c.Allocated) / float64(*c.Size))
			}
		}
	} else if c, ok := z.Classes["Special"]; ok {
		m.SpecialSource = "zdb"
		m.Special = &SpecialUsage{Allocated: &c.Allocated, UsedPct: c.UsedPct}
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
		"eligible":  command + ": computed minus ZIL and dedicated Dedup-class DDT; upper also includes deferred free and other (BRT, livelists)",
		"mirror":    command + ": estimate metadata copies by type and root policy, no RAIDZ parity; one copy per type/level: [ceil(PSIZE/S), floor((PSIZE + phys*(S-512))/S)] sectors, S=2^ashift, phys=min(Count,PSIZE/512)",
		"small":     command + ": PSIZE buckets [B,2B); only exact T qualifies at B=T. Low subtracts excluded blocks and one metadata copy; cap high at sector-rounded plain-file L0 PSIZE (one copy), never zvol L0",
		"sizing":    command + ": used = mirror metadata + small file data; usable = ceil(used / 0.75) for recommended metadata-only headroom or default small-block spill reserve; raw = usable * mirror width",
	}
	m.How["likely"] = command + ": max(roundup(PSIZE,S),phys*S) per metadata row x 3 for MOS/other, x 2 for datasets (reduced by root policy); no deferred frees. Estimate bucket padding and exact fits, subtract one metadata copy for rows averaging <= T, clamp to bounds"
	if z.RAIDZOnly {
		m.How["likely"] += "; RAIDZ-only -s footer: cap estimated physical count at ASIZE/(2*S*copies), assuming matching source sectors"
	}
	if m.SpecialSource == "zdb" {
		m.How["special"] = command + ": zdb, may lag live allocation (log spacemap)"
	}
	var priorLow, priorLikely int64
	for _, t := range []int64{0, 4096, 8192, 16384, 32768, 65536, 131072} {
		s, err := plan.size(z.Histogram, t, priorLow)
		if err != nil {
			return nil, err
		}
		// Mean-size overlap can shift a row into the next bucket,
		// but a higher threshold cannot evict already eligible blocks.
		if s.Likely != nil {
			*s.Likely = max(*s.Likely, priorLikely)
			priorLikely = *s.Likely
		}
		m.Sizing = append(m.Sizing, s)
		priorLow = s.Small.Low
	}
	return m, nil
}
