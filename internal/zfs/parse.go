// Package zfs parses LC_ALL=C output from the OpenZFS command line tools.
package zfs

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
)

func ParseVersion(data []byte) string {
	v, _, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	return strings.TrimSuffix(v, "\r")
}

func trimLine(s string) string { return strings.TrimSuffix(strings.TrimSuffix(s, "\n"), "\r") }

func trimBytes(raw []byte) []byte {
	return bytes.TrimSuffix(bytes.TrimSuffix(raw, []byte("\n")), []byte("\r"))
}

func rows(data []byte, columns int, add func([]string) error) error {
	line := 0
	for raw := range strings.Lines(string(data)) {
		line++
		f := strings.Split(trimLine(raw), "\t")
		if len(f) != columns || f[0] == "" {
			return fmt.Errorf("line %d: expected %d tab-separated columns", line, columns)
		}
		if err := add(f); err != nil {
			return fmt.Errorf("line %d: %w", line, err)
		}
	}
	return nil
}

func ParsePools(data []byte) ([]*model.Pool, error) {
	if strings.TrimSpace(string(data)) == "no pools available" {
		return []*model.Pool{}, nil
	}
	var pools []*model.Pool
	err := rows(data, 11, func(f []string) error {
		pools = append(pools, &model.Pool{
			Name:          f[0],
			Size:          model.Number(f[1]),
			Allocated:     model.Number(f[2]),
			Free:          model.Number(f[3]),
			Checkpoint:    model.Number(f[4]),
			ExpandSize:    model.Number(f[5]),
			Fragmentation: model.Number(f[6]),
			Capacity:      model.Number(f[7]),
			DedupRatio:    model.Ratio(f[8]),
			Health:        f[9],
			GUID:          f[10],
		})
		return nil
	})
	return pools, err
}

func parseNames(data []byte) (map[string]bool, error) {
	// Cap the hint so malformed input full of empty lines stays cheap.
	names := make(map[string]bool, min(16384, bytes.Count(data, []byte("\n"))))
	line := 0
	for raw := range bytes.Lines(data) {
		line++
		name := trimBytes(raw)
		if len(name) == 0 || bytes.IndexByte(name, '\t') >= 0 {
			return names, fmt.Errorf("line %d: expected 1 tab-separated columns", line)
		}
		names[string(name)] = true
	}
	return names, nil
}

// Native properties, pool feature flags, and colon-qualified user properties.
var propertyName = regexp.MustCompile(`^([a-z][a-z0-9_]*|(feature|unsupported)@[a-zA-Z0-9_.:-]+|[a-z0-9_.:-]*:[a-z0-9_.:-]*)$`)

func validSource(name, s string) bool {
	switch s {
	case "-", "default", "local", "temporary", "received":
		return true
	}
	parent, ok := strings.CutPrefix(s, "inherited from ")
	// A delegated dataset may inherit from a parent hidden from zfs list.
	dataset, _, snapshot := strings.Cut(name, "@")
	return ok && parent != "" && (strings.HasPrefix(dataset, parent+"/") || snapshot && dataset == parent)
}

// Between list and get, accept new names only at the first property of
// a block. A targeted get has no such race and passes nil.
type propertyStart func(name, key, value string) bool

func datasetStart(pools map[string]bool) propertyStart {
	return func(name, key, value string) bool {
		pool, _, _ := strings.Cut(name, "/")
		return key == "type" && (value == "filesystem" || value == "volume") &&
			pools[pool] && runner.ValidDataset(name)
	}
}

func poolStart(name, key, value string) bool {
	return key == "size" && model.Number(value) != nil && !strings.Contains(name, "/") && runner.ValidDataset(name)
}

// Keys and sources repeat across datasets. Keep the dictionaries local to
// this listing, so neither user properties nor pool names live past it.
type dictionary map[string]string

func (d dictionary) intern(b []byte) string {
	if s, ok := d[string(b)]; ok {
		return s
	}
	s := string(b)
	d[s] = s
	return s
}

// Share common short values without retaining an unbounded number of
// distinct counters, paths or user properties in the lookup table.
func (d dictionary) value(b []byte) string {
	if len(b) <= 32 {
		if s, ok := d[string(b)]; ok {
			return s
		}
		if len(d) < 512 {
			s := string(b)
			d[s] = s
			return s
		}
	}
	return string(b)
}

// ParseProperties reads name,property,source,value. A value deliberately
// embedding a complete row prefix or block start is indistinguishable from
// real output in the unescaped CLI format.
func ParseProperties(data []byte, names map[string]bool, start propertyStart) (map[string]model.Properties, error) {
	result := make(map[string]model.Properties, len(names))
	keys, sources, values := dictionary{}, dictionary{}, dictionary{}
	var props model.Properties
	var name, key, source string
	var value []byte
	var multi strings.Builder
	flush := func() {
		if props == nil {
			return
		}
		if multi.Len() == 0 {
			props[key] = model.Property{Value: values.value(value), Source: source}
		} else {
			props[key] = model.Property{Value: multi.String(), Source: source}
			multi.Reset()
		}
	}
	for raw := range bytes.Lines(data) {
		line := trimBytes(raw)
		n, rest, _ := bytes.Cut(line, []byte("\t"))
		k, rest, _ := bytes.Cut(rest, []byte("\t"))
		s, v, ok := bytes.Cut(rest, []byte("\t"))
		// Keys need validating only once, but inherited sources depend on
		// the dataset. Do not copy the name on every row of a block.
		same := props != nil && string(n) == name
		row := ok && (keys[string(k)] != "" || propertyName.Match(k)) && validSource(string(n), string(s))
		if row && !same && !names[string(n)] && result[string(n)] == nil {
			row = start != nil && string(s) == "-" && start(string(n), string(k), string(v))
			if !row && string(s) == "-" && (string(k) == "type" || string(k) == "size") {
				return nil, fmt.Errorf("unexpected %s block for %q", k, n)
			}
		}
		if !row {
			if props == nil {
				return nil, fmt.Errorf("invalid initial property row")
			}
			if multi.Len() == 0 {
				multi.Write(value)
			}
			multi.WriteByte('\n')
			multi.Write(line)
			continue
		}
		flush()
		if !same {
			name = string(n)
			props = result[name]
			if props == nil {
				// Reserve for a normal get-all block, not every unlisted
				// block a malformed replay could introduce.
				hint := 0
				if names[name] {
					hint = 90
				}
				props = make(model.Properties, hint)
				result[name] = props
			}
		}
		key, source, value = keys.intern(k), sources.intern(s), v
	}
	flush()
	return result, nil
}

func bookmark(f []string) model.Bookmark {
	return model.Bookmark{Name: f[0], GUID: f[1], CreateTXG: model.Number(f[2]), Creation: model.Number(f[3])}
}

func ParseBookmarks(data []byte) ([]model.Bookmark, error) {
	var marks []model.Bookmark
	err := rows(data, 4, func(f []string) error { marks = append(marks, bookmark(f)); return nil })
	return marks, err
}

// Store scalar values alongside each snapshot in one allocation. The
// existing nullable fields point into the row; nil still means unknown.
type snapshotRow struct {
	model.Snapshot
	txg, creation, used, referenced, written, logical, holds int64
	ratio                                                    float64
	deferred                                                 bool
}

func ParseSnapshots(data []byte) ([]*model.Snapshot, error) {
	if len(data) == 0 {
		return nil, nil
	}
	n := bytes.Count(data, []byte("\n"))
	if data[len(data)-1] != '\n' {
		n++
	}
	// Bound preallocation on malformed listings full of empty lines. Even
	// the shortest valid row needs "a@b" and eleven tabs.
	n = min(n, len(data)/14)
	var rows []snapshotRow
	var snaps []*model.Snapshot
	for raw := range bytes.Lines(data) {
		line := trimBytes(raw)
		var f [12][]byte
		i := len(snaps)
		for j := range len(f) - 1 {
			tab := bytes.IndexByte(line, '\t')
			if tab < 0 {
				return snaps, fmt.Errorf("line %d: expected 12 tab-separated columns", i+1)
			}
			f[j], line = line[:tab], line[tab+1:]
		}
		if len(f[0]) == 0 || bytes.IndexByte(line, '\t') >= 0 {
			return snaps, fmt.Errorf("line %d: expected 12 tab-separated columns", i+1)
		}
		f[11] = line
		if at := bytes.IndexByte(f[0], '@'); at <= 0 || at == len(f[0])-1 {
			return snaps, fmt.Errorf("line %d: invalid snapshot name", i+1)
		}
		if i == 0 {
			rows = make([]snapshotRow, n)
			snaps = make([]*model.Snapshot, 0, n)
		}
		r := &rows[i]
		// Name and GUID are adjacent: retain one small string, not the input.
		r.Name, r.GUID, _ = strings.Cut(string(raw[:len(f[0])+1+len(f[1])]), "\t")
		r.CreateTXG = model.NumberInto(&r.txg, string(f[2]))
		r.Creation = model.NumberInto(&r.creation, string(f[3]))
		r.Used = model.NumberInto(&r.used, string(f[4]))
		r.Referenced = model.NumberInto(&r.referenced, string(f[5]))
		r.Written = model.NumberInto(&r.written, string(f[6]))
		r.LogicalReferenced = model.NumberInto(&r.logical, string(f[7]))
		r.CompressRatio = model.RatioInto(&r.ratio, string(f[8]))
		r.UserRefs = model.NumberInto(&r.holds, string(f[9]))
		if string(f[10]) != "-" {
			r.Clones = strings.Split(string(f[10]), ",")
		}
		if string(f[11]) == "on" || string(f[11]) == "off" {
			r.deferred = string(f[11]) == "on"
			r.DeferDestroy = &r.deferred
		}
		snaps = append(snaps, &r.Snapshot)
	}
	return snaps, nil
}

func ParseARC(data []byte) map[string]int64 {
	return parseKstats(data, "kstat.zfs.misc.arcstats.")
}
func parseKstats(data []byte, prefix string) map[string]int64 {
	values := map[string]int64{}
	for line := range strings.Lines(string(data)) {
		var key, value string
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			key, value, _ = strings.Cut(rest, ":")
		} else if f := strings.Fields(line); len(f) == 3 && model.Number(f[1]) != nil {
			key, value = f[0], f[2]
		}
		if n := model.Number(strings.TrimSpace(value)); n != nil && key != "" {
			values[key] = *n
		}
	}
	return values
}

func ParseReclaim(data []byte) (int64, error) {
	var human string
	for line := range strings.Lines(string(data)) {
		if v, ok := strings.CutPrefix(line, "reclaim\t"); ok {
			if n := model.Number(strings.TrimSpace(v)); n != nil {
				return *n, nil
			}
			return 0, fmt.Errorf("invalid reclaim count")
		}
		if v, ok := strings.CutPrefix(line, "would reclaim "); ok {
			human = strings.TrimSpace(v)
		}
	}
	if human != "" {
		return ParseSize(human)
	}
	return 0, fmt.Errorf("missing reclaim count")
}
