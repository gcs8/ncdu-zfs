package zfs

import (
	"bytes"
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
	BP                      BlockStats
	Ganged, Deduped, Cloned *int64
	Classes                 map[string]ClassUsage
	Types                   []BlockType
	Levels                  []TypeRow // L<n> Total rows.
	Total                   TypeRow
	Metadata                *TypeRow // absent before OpenZFS 2.2
	Histogram               []Bucket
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

var typeHeader = regexp.MustCompile(`(?m)^\s*Blocks\s+LSIZE\s+PSIZE\s+ASIZE\s+avg\s+comp\s+%Total\s+Type[ \t\r]*$`)

// A PTY emits CRLF and redraws progress with bare CR. Preserve only the
// final version of each line. Discard the login/sudo preamble, never skip
// unexpected lines inside a table to make an incomplete capture parse.
func zdbOutput(data []byte) []byte {
	if bytes.IndexByte(data, '\r') >= 0 {
		var clean bytes.Buffer
		for line := range bytes.Lines(data) {
			line = bytes.TrimSuffix(line, []byte("\r\n"))
			line = bytes.TrimSuffix(line, []byte("\n"))
			clean.Write(line[bytes.LastIndexByte(line, '\r')+1:])
			clean.WriteByte('\n')
		}
		data = clean.Bytes()
	}
	for len(data) > 0 {
		line, rest, _ := bytes.Cut(data, []byte("\n"))
		line = bytes.TrimSpace(line)
		if bytes.HasPrefix(line, []byte("Traversing all blocks")) || bytes.HasPrefix(line, []byte("bp count:")) {
			return data
		}
		data = rest
	}
	return nil
}

// ParseZDB handles the unscaled -P -Lbbbs tables, not the unrelated
// non-pointer histogram before them or individual -s devices.
func ParseZDB(data []byte) (*ZDB, error) {
	data = zdbOutput(data)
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
		if z.Total.Type != "" && (len(f) != 9 || f[7] != "Metadata" || f[8] != "Total") {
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
