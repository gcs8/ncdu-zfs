package zfs

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/model"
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
	BP        BlockStats
	Classes   map[string]ClassUsage
	Types     []BlockType
	Levels    []TypeRow // L<n> Total rows.
	Total     TypeRow
	Metadata  *TypeRow // absent before OpenZFS 2.2
	Histogram []Bucket
}

// ParseObjectCount reads the header from zdb -d DATASET, regardless of
// spaces in the name or of the units used for the preceding size.
func ParseObjectCount(data []byte) (int64, error) {
	for raw := range strings.Lines(string(data)) {
		line := trimLine(raw)
		if strings.HasPrefix(line, "Dataset ") && strings.HasSuffix(line, " objects") {
			if i := strings.LastIndex(line, ", "); i >= 0 {
				if n := model.Number(strings.TrimSuffix(line[i+2:], " objects")); n != nil {
					return *n, nil
				}
			}
		}
	}
	return 0, fmt.Errorf("missing zdb dataset object count")
}

// A dash is an explicit empty cell. Reject scaled or malformed numbers
// rather than silently counting them as zero in capacity estimates.
func numbers(fields []string, dst ...*int64) error {
	for i, p := range dst {
		if fields[i] == "-" {
			*p = 0
			continue
		}
		n := model.Number(fields[i])
		if n == nil {
			return fmt.Errorf("invalid zdb number %q (use -P)", fields[i])
		}
		*p = *n
	}
	return nil
}

func (z *ZDB) summary(header string) error {
	bp := map[string]*int64{"count:": &z.BP.Count, "logical:": &z.BP.LSize, "physical:": &z.BP.PSize, "allocated:": &z.BP.ASize}
	for raw := range strings.Lines(header) {
		f := strings.Fields(raw)
		if len(f) >= 3 && f[0] == "bp" && bp[f[1]] != nil {
			if err := numbers(f[2:], bp[f[1]]); err != nil {
				return err
			}
			delete(bp, f[1])
		}
		// Normal class has a colon; Special, Dedup and Embedded log may not.
		if name, rest, ok := strings.Cut(strings.TrimSpace(raw), " class"); ok {
			v := strings.Fields(strings.TrimPrefix(rest, ":"))
			if len(v) != 3 || v[1] != "used:" {
				return fmt.Errorf("invalid zdb class: %q", raw)
			}
			var c ClassUsage
			if err := numbers(v, &c.Allocated); err != nil {
				return err
			}
			c.UsedPct = model.Ratio(strings.TrimSuffix(v[2], "%"))
			z.Classes[name] = c
		}
	}
	if len(bp) > 0 {
		return fmt.Errorf("incomplete zdb bp summary")
	}
	return nil
}

func parseType(f []string) (TypeRow, error) {
	var r TypeRow
	if len(f) < 8 {
		return r, fmt.Errorf("short zdb type row")
	}
	if err := numbers(f, &r.Count, &r.LSize, &r.PSize, &r.ASize, &r.Average); err != nil {
		return r, err
	}
	r.Compression, r.Percent = model.Ratio(f[5]), model.Ratio(f[6])
	name := f[7:]
	if len(name) > 1 && strings.HasPrefix(name[0], "L") {
		if _, err := strconv.ParseUint(name[0][1:], 10, 8); err == nil {
			r.Level, name = name[0], name[1:]
		}
	}
	r.Type = strings.Join(name, " ")
	return r, nil
}

var typeHeader = regexp.MustCompile(`(?m)^\s*Blocks\s+LSIZE\s+PSIZE\s+ASIZE\s+avg\s+comp\s+%Total\s+Type[ \t\r]*$`)

// ParseZDB handles the unscaled -P -Lbbbs tables, not the unrelated
// non-pointer histogram before them or the -s device report after them.
func ParseZDB(data []byte) (*ZDB, error) {
	loc := typeHeader.FindIndex(data)
	if loc == nil {
		return nil, fmt.Errorf("missing zdb block table (use -P -Lbbbs)")
	}
	z := &ZDB{Classes: make(map[string]ClassUsage)}
	if err := z.summary(string(data[:loc[0]])); err != nil {
		return nil, err
	}
	body := string(data[loc[1]:])
	types, hist, ok := strings.Cut(body, "Block Size Histogram")
	if !ok {
		return nil, fmt.Errorf("missing zdb block size histogram")
	}
	var levels []TypeRow
	for raw := range strings.Lines(types) {
		f := strings.Fields(raw)
		if len(f) == 0 {
			continue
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
		if len(levels) > 0 && levels[len(levels)-1].Level != "L0" {
			return nil, fmt.Errorf("missing L0 for %q", r.Type)
		}
		switch r.Type {
		case "Metadata Total":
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
	for raw := range strings.Lines(hist) {
		f := strings.Fields(raw)
		if len(f) == 0 && len(z.Histogram) > 0 {
			break
		}
		if len(f) == 0 || f[0] == "block" || f[0] == "size" {
			continue
		}
		var b Bucket
		if len(f) != 10 {
			return nil, fmt.Errorf("invalid zdb histogram row %q", raw)
		}
		p, l, a := &b.Physical, &b.Logical, &b.Allocated
		if err := numbers(f, &b.Size, &p.Count, &p.Size, &p.Cumulative,
			&l.Count, &l.Size, &l.Cumulative, &a.Count, &a.Size, &a.Cumulative); err != nil {
			return nil, err
		}
		if b.Size <= 0 || b.Size != 512<<len(z.Histogram) {
			return nil, fmt.Errorf("unexpected zdb bucket %d", b.Size)
		}
		z.Histogram = append(z.Histogram, b)
	}
	if len(z.Histogram) == 0 || z.Histogram[len(z.Histogram)-1].Size < 128<<10 {
		return nil, fmt.Errorf("incomplete zdb histogram through 128K")
	}
	return z, nil
}
