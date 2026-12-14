package zfs

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
)

type BlockStats struct {
	Count, LSize, PSize, ASize int64
}

type TypeRow struct {
	BlockStats
	Type, Level          string // Empty level means the aggregate for this type.
	Average              int64
	Compression, Percent *float64
}

type BlockType struct {
	TypeRow
	Levels []TypeRow
}

type Distribution struct{ Count, Size, Cumulative int64 }

type Bucket struct {
	Size                         int64
	Physical, Logical, Allocated Distribution
}

type ClassUsage struct {
	Allocated int64    `json:"allocated"`
	UsedPct   *float64 `json:"used_pct"`
}

type ZDB struct {
	BP                      BlockStats
	Ganged, Deduped, Cloned *int64
	Classes                 map[string]ClassUsage
	Types                   []BlockType
	Levels                  []TypeRow // L<n> Total rows.
	Total                   TypeRow
	Metadata                *TypeRow // absent before OpenZFS 2.2
	Histogram               []Bucket
	UnbinnedAllocated       int64
}

var objectCount = regexp.MustCompile(`(?m)^Dataset [^\n]*, ([0-9]+) objects\b`)

// ParseObjectCount accepts dataset headers with or without a root BP.
func ParseObjectCount(data []byte) (int64, error) {
	if match := objectCount.FindSubmatch(data); match != nil {
		return strconv.ParseInt(string(match[1]), 10, 64)
	}
	return 0, fmt.Errorf("missing zdb dataset object count")
}

// Reject scaled and missing readings instead of counting them as zero.
func numbers(fields []string, dst ...*int64) error {
	for i, p := range dst {
		n := model.Number(fields[i])
		if n == nil {
			return fmt.Errorf("invalid zdb number %q (use -P)", fields[i])
		}
		*p = *n
	}
	return nil
}

var classLine = regexp.MustCompile(`^(Normal|Special|Dedup|Embedded log|Log) class:?\s+(\S+)\s+used:\s+(\S+)$`)

func (z *ZDB) summary(header string) error {
	bp := map[string]*int64{"bp count": &z.BP.Count, "bp logical": &z.BP.LSize, "bp physical": &z.BP.PSize, "bp allocated": &z.BP.ASize}
	optional := map[string]**int64{"ganged count": &z.Ganged, "bp deduped": &z.Deduped, "bp cloned": &z.Cloned}
	for raw := range strings.Lines(header) {
		line := strings.TrimSpace(raw)
		key, value, _ := strings.Cut(line, ":")
		if bp["bp count"] != nil && key != "bp count" {
			continue
		}
		if dst := bp[key]; dst != nil || optional[key] != nil {
			f := strings.Fields(value)
			var n *int64
			if len(f) > 0 {
				n = model.Number(f[0])
			}
			if n == nil {
				return fmt.Errorf("invalid zdb %s (use -P)", key)
			}
			if dst != nil {
				*dst = *n
				delete(bp, key)
			} else {
				*optional[key] = n
			}
		}
		if match := classLine.FindStringSubmatch(line); match != nil {
			var c ClassUsage
			if err := numbers(match[2:], &c.Allocated); err != nil {
				return err
			}
			c.UsedPct = model.Ratio(strings.TrimSuffix(match[3], "%"))
			z.Classes[match[1]] = c
		}
	}
	if len(bp) != 0 {
		return fmt.Errorf("incomplete zdb bp summary")
	}
	return nil
}

func parseType(f []string) (TypeRow, error) {
	var r TypeRow
	if len(f) < 8 {
		return r, fmt.Errorf("short zdb type row")
	}
	// Only a fully empty type row uses dashes for all seven cells.
	if strings.Join(f[:7], " ") != "- - - - - - -" {
		if err := numbers(f, &r.Count, &r.LSize, &r.PSize, &r.ASize, &r.Average); err != nil {
			return r, err
		}
		r.Compression, r.Percent = model.Ratio(f[5]), model.Ratio(f[6])
	}
	name := f[7:]
	if len(name) > 1 && strings.HasPrefix(name[0], "L") {
		if _, err := strconv.ParseUint(name[0][1:], 10, 8); err == nil {
			r.Level, name = name[0], name[1:]
		}
	}
	r.Type = strings.Join(name, " ")
	return r, nil
}

// ParseZDB handles the unscaled -P -Lbbbs tables, not the unrelated
// non-pointer histogram before them or individual -s devices.
func ParseZDB(data []byte) (*ZDB, error) {
	lines, err := runner.BlockLines(data)
	if err != nil {
		return nil, err
	}
	return parseBlocks(lines)
}

func parseBlocks(data []byte) (*ZDB, error) {
	header, body, ok := strings.Cut(string(data), runner.BlockHeading)
	if !ok {
		return nil, fmt.Errorf("missing zdb block table (use -P -Lbbbs)")
	}
	z := &ZDB{Classes: make(map[string]ClassUsage)}
	if err := z.summary(header); err != nil {
		return nil, err
	}
	types, hist, ok := strings.Cut(body, "Block Size Histogram")
	if !ok {
		return nil, errHistogram
	}
	var levels []TypeRow
	for raw := range strings.Lines(types) {
		f := strings.Fields(raw)
		if len(f) == 0 {
			continue
		}
		if z.Total.Type != "" && (len(f) != 9 || f[7] != "Metadata" || f[8] != "Total" || z.Metadata != nil) {
			return nil, fmt.Errorf("unexpected row after zdb Total")
		}
		r, err := parseType(f)
		if err != nil {
			return nil, err
		}
		if len(levels) > 0 && levels[0].Type != r.Type {
			return nil, fmt.Errorf("missing aggregate for %q", levels[0].Type)
		}
		if r.Level != "" {
			levels = append(levels, r)
			continue
		}
		switch r.Type {
		case "Metadata Total":
			if f[0] == "-" {
				return nil, fmt.Errorf("unknown zdb Metadata Total")
			}
			z.Metadata = &r
		case "Total":
			z.Total, z.Levels = r, levels
		default:
			z.Types = append(z.Types, BlockType{r, levels})
		}
		levels = nil
	}
	if len(levels) != 0 || z.Total.Type == "" || z.Total.BlockStats != z.BP {
		return nil, fmt.Errorf("missing or inconsistent zdb Total")
	}
	if z.Total.ASize > 0 && len(z.Levels) == 0 {
		return nil, fmt.Errorf("missing zdb levels (use -P -Lbbbs, not -bb)")
	}
	// OpenZFS 2.1-2.3 dump_size_histograms prints every power of two
	// from 512 to 16 MiB, even empty bins. There is no trailing total.
	var counts, cumulative [3]int64
	for raw := range strings.Lines(strings.TrimSpace(hist)) {
		f := strings.Fields(raw)
		var b Bucket
		p, l, a := &b.Physical, &b.Logical, &b.Allocated
		if len(f) != 10 || numbers(f, &b.Size, &p.Count, &p.Size, &p.Cumulative,
			&l.Count, &l.Size, &l.Cumulative, &a.Count, &a.Size, &a.Cumulative) != nil ||
			len(z.Histogram) >= 16 || b.Size != 512<<len(z.Histogram) {
			return nil, errHistogram
		}
		for i, d := range []Distribution{*p, *l, *a} {
			// Divide rather than multiply untrusted counts. Blocks are
			// sector-aligned and in [b.Size, 2*b.Size).
			if d.Cumulative-d.Size != cumulative[i] || d.Count > z.BP.Count-counts[i] ||
				d.Size%512 != 0 || d.Count > d.Size/b.Size || d.Size > 0 && (d.Size-1)/(2*b.Size-512) >= d.Count {
				return nil, errHistogram
			}
			counts[i] += d.Count
			cumulative[i] = d.Cumulative
		}
		z.Histogram = append(z.Histogram, b)
	}
	// Embedded BPs contribute to Total count and LSIZE but not to the
	// histogram. Trimmed offline captures can omit their count lines.
	if len(z.Histogram) != 16 || counts[0] != counts[1] ||
		cumulative[0] != z.BP.PSize || cumulative[1] > z.BP.LSize ||
		(counts[0] == z.BP.Count) != (cumulative[1] == z.BP.LSize) {
		return nil, errHistogram
	}
	// OpenZFS 2.1-2.3 zdb_count_block indexes ASIZE by highbit64-1.
	// A 16 MiB record plus parity or copies can exceed the last printed
	// bin. Allow only a matching sector-aligned deficit, never a PSIZE gap.
	z.UnbinnedAllocated = counts[0] - counts[2]
	gap := z.BP.ASize - cumulative[2]
	if z.UnbinnedAllocated < 0 || gap%512 != 0 ||
		z.UnbinnedAllocated == 0 && gap != 0 ||
		z.UnbinnedAllocated > 0 && gap/z.UnbinnedAllocated < 32<<20 {
		return nil, fmt.Errorf("allocated sizes: %w", errHistogram)
	}
	missing := z.BP.Count - counts[0]
	embedded := embeddedCount.FindAllStringSubmatch(header, -1)
	for _, m := range embedded {
		n, ok := model.ParseNumber(m[1])
		if !ok || n > missing {
			return nil, errHistogram
		}
		missing -= n
	}
	if missing != 0 && len(embedded) != 0 {
		return nil, errHistogram
	}
	return z, nil
}

// AllocationWarning applies to the displayed histogram, not PSIZE sizing.
func (z *ZDB) AllocationWarning() string {
	if z.UnbinnedAllocated == 0 {
		return ""
	}
	return fmt.Sprintf("ASIZE histogram: %d missing (average at least 32 MiB).", z.UnbinnedAllocated)
}

var embeddedCount = regexp.MustCompile(`(?m)^additional, non-pointer bps of type \d:\s+(\d+)$`)
var errHistogram = errors.New("incomplete or inconsistent zdb block size histogram (expected 512 B through 16 MiB)")
