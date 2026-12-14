// Package zfs parses LC_ALL=C output from the OpenZFS command line tools.
package zfs

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
)

func ParseVersion(data []byte) string {
	v, _, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	return strings.TrimSuffix(v, "\r")
}

func trimLine(s string) string { return strings.TrimSuffix(strings.TrimSuffix(s, "\n"), "\r") }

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

// trimBytes drops one trailing newline and carriage return (used by the
// two-column snapshot probe parser in collect.go).
func trimBytes(raw []byte) []byte {
	return bytes.TrimSuffix(bytes.TrimSuffix(raw, []byte("\n")), []byte("\r"))
}

func nextLine(rem []byte) (line, next []byte) {
	if nl := bytes.IndexByte(rem, '\n'); nl >= 0 {
		line, next = rem[:nl], rem[nl+1:]
	} else {
		line = rem
	}
	if len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	}
	return line, next
}

func parseNames(data []byte) (map[string]bool, error) {
	// Cap the hint so malformed input full of empty lines stays cheap.
	hint := min(16384, bytes.Count(data, []byte("\n"))+1)
	names := make(map[string]bool, hint)
	if len(data) == 0 {
		return names, nil
	}
	slab := make([]byte, 0, len(data))
	type span struct{ off, end int }
	spans := make([]span, 0, hint)
	lineNo := 0
	for rem := data; len(rem) > 0; {
		lineNo++
		var name []byte
		name, rem = nextLine(rem)
		if len(name) == 0 || bytes.IndexByte(name, '\x09') >= 0 {
			return nil, fmt.Errorf("line %d: expected 1 tab-separated columns", lineNo)
		}
		off := len(slab)
		slab = append(slab, name...)
		spans = append(spans, span{off, len(slab)})
	}
	text := string(slab)
	for _, s := range spans {
		names[text[s.off:s.end]] = true
	}
	return names, nil
}

// Native properties, pool feature flags, and colon-qualified user properties.
// Equivalent to ^([a-z][a-z0-9_]*|(feature|unsupported)@[a-zA-Z0-9_.:-]+|[a-z0-9_.:-]*:[a-z0-9_.:-]*)$.
func validPropertyNameBytes(k []byte) bool {
	if len(k) == 0 {
		return false
	}
	if rest, ok := bytes.CutPrefix(k, []byte("feature@")); ok {
		return validFeatureSuffix(rest)
	}
	if rest, ok := bytes.CutPrefix(k, []byte("unsupported@")); ok {
		return validFeatureSuffix(rest)
	}
	if bytes.IndexByte(k, ':') >= 0 {
		for _, c := range k {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == ':' || c == '-') {
				return false
			}
		}
		return true
	}
	if k[0] < 'a' || k[0] > 'z' {
		return false
	}
	for _, c := range k[1:] {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

func validFeatureSuffix(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for _, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == ':' || c == '-') {
			return false
		}
	}
	return true
}

func validSourceBytes(name, s []byte) bool {
	switch len(s) {
	case 1:
		return s[0] == '-'
	case 4:
		return string(s) == "none"
	case 5:
		return string(s) == "local"
	case 7:
		return string(s) == "default"
	case 8:
		return string(s) == "received"
	case 9:
		return string(s) == "temporary"
	}
	const prefix = "inherited from "
	if len(s) <= len(prefix) || string(s[:len(prefix)]) != prefix {
		return false
	}
	parent := s[len(prefix):]
	// A delegated dataset may inherit from a parent hidden from zfs list.
	dataset := name
	snapshot := false
	if at := bytes.IndexByte(name, '@'); at >= 0 {
		dataset = name[:at]
		snapshot = true
	}
	if len(dataset) > len(parent) && dataset[len(parent)] == '/' && bytes.HasPrefix(dataset, parent) {
		return true
	}
	return snapshot && bytes.Equal(dataset, parent)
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
func (d dictionary) lookupValue(b []byte) (string, bool) {
	if len(b) <= 32 {
		if s, ok := d[string(b)]; ok {
			return s, true
		}
		if len(d) < 512 {
			s := string(b)
			d[s] = s
			return s, true
		}
	}
	return "", false
}

var errAmbiguousProperties = errors.New("ambiguous ZFS property rows: multiline value or inventory change")

// ParseProperties reads name,property,source,value from get all.
func ParseProperties(data []byte, names map[string]bool, start propertyStart) (map[string]model.Properties, error) {
	return parseProperties(data, names, start, nil)
}

func parseProperties(data []byte, names map[string]bool, start propertyStart, requested []string) (map[string]model.Properties, error) {
	result := make(map[string]model.Properties, len(names))
	keys, sources, values := dictionary{}, dictionary{}, dictionary{}

	// Batch non-interned values and dataset names into 64 KiB slabs before
	// populating each dataset's map with its exact observed property count.
	type pendingRow struct {
		key, source, val string
		valOff, valLen   int // valLen >= 0 references valSlab
	}
	type pendingBlock struct {
		nameOff, nameLen int
		rowStart, rowEnd int
	}
	const slabFlushBytes = 64 << 10
	const maxPendingRows = 4096
	nameSlab := make([]byte, 0, min(len(data), 8<<10))
	valSlab := make([]byte, 0, min(len(data), slabFlushBytes))
	blocks := make([]pendingBlock, 0, 64)
	pRows := make([]pendingRow, 0, maxPendingRows)

	var hasBlock bool
	var curName, lastSrc, lastVal []byte
	var lastSrcStr string
	var lastValOff, lastValLen int
	var firstKey, key, source string
	var value []byte
	var multi strings.Builder

	flushBlocks := func() error {
		if len(blocks) == 0 {
			return nil
		}
		nblob := string(nameSlab)
		vblob := string(valSlab)
		for _, b := range blocks {
			bName := nblob[b.nameOff : b.nameOff+b.nameLen]
			if result[bName] != nil { // get never reopens a block, even across slabs
				return errAmbiguousProperties
			}
			rows := pRows[b.rowStart:b.rowEnd]
			props := make(model.Properties, len(rows))
			result[bName] = props
			user := false
			for i, r := range rows {
				// get all prints native properties before any user text. Explicit
				// lists can interleave them, but print even unset keys as "-".
				if strings.Contains(r.key, ":") && !strings.Contains(r.key, "@") {
					user = true
				} else if user && requested == nil {
					return errAmbiguousProperties
				}
				if user && requested != nil && (len(rows) != len(requested) || r.key != requested[i]) {
					return errAmbiguousProperties
				}
				v := r.val
				if r.valLen >= 0 {
					v = vblob[r.valOff : r.valOff+r.valLen]
				}
				props[r.key] = model.Property{Value: v, Source: r.source}
			}
			if len(props) != len(rows) { // duplicate key
				return errAmbiguousProperties
			}
		}
		nameSlab = nameSlab[:0]
		valSlab = valSlab[:0]
		blocks = blocks[:0]
		pRows = pRows[:0]
		lastVal = nil
		lastValLen = -1
		return nil
	}

	flushRow := func() {
		if !hasBlock {
			return
		}
		if multi.Len() > 0 {
			pRows = append(pRows, pendingRow{key: key, source: source, val: multi.String(), valLen: -1})
			multi.Reset()
		} else if lastValLen >= 0 && bytes.Equal(value, lastVal) {
			pRows = append(pRows, pendingRow{key: key, source: source, valOff: lastValOff, valLen: lastValLen})
		} else if s, ok := values.lookupValue(value); ok {
			pRows = append(pRows, pendingRow{key: key, source: source, val: s, valLen: -1})
		} else {
			off := len(valSlab)
			valSlab = append(valSlab, value...)
			lastVal, lastValOff, lastValLen = value, off, len(value)
			pRows = append(pRows, pendingRow{key: key, source: source, valOff: off, valLen: len(value)})
		}
		blocks[len(blocks)-1].rowEnd = len(pRows)
	}

	lastValLen = -1
	for rem := data; len(rem) > 0; {
		var line []byte
		line, rem = nextLine(rem)
		t1 := bytes.IndexByte(line, '\t')
		var n, k, s, v []byte
		ok := false
		if t1 >= 0 {
			n = line[:t1]
			r1 := line[t1+1:]
			if t2 := bytes.IndexByte(r1, '\t'); t2 >= 0 {
				k = r1[:t2]
				r2 := r1[t2+1:]
				if t3 := bytes.IndexByte(r2, '\t'); t3 >= 0 {
					s, v, ok = r2[:t3], r2[t3+1:], true
				}
			}
		}
		// Keys need validating only once, and sources repeat within a block.
		same := hasBlock && bytes.Equal(n, curName)
		var row bool
		var internedKey, internedSrc string
		if ok {
			internedKey = keys[string(k)]
			if internedKey != "" || validPropertyNameBytes(k) {
				if same && lastSrcStr != "" && bytes.Equal(s, lastSrc) {
					row = true
					internedSrc = lastSrcStr
				} else if validSourceBytes(n, s) {
					row = true
				} else {
					return nil, errAmbiguousProperties
				}
			}
		}
		if row && !same {
			// Each get starts every block with the same native property.
			if hasBlock && (string(s) != "-" || string(k) != firstKey) {
				return nil, errAmbiguousProperties
			}
			listed := names[string(n)]
			// After user text even a complete header could be a continuation.
			// Require independent name evidence and forward enumeration order.
			placeholder := requested != nil && source == "-" && string(value) == "-" && multi.Len() == 0
			if strings.Contains(key, ":") && !placeholder && (!listed || bytes.Compare(curName, n) >= 0) {
				return nil, errAmbiguousProperties
			}
			if !listed && (start == nil || string(s) != "-" || !start(string(n), string(k), string(v))) {
				return nil, errAmbiguousProperties
			}
		}
		if !row {
			if !hasBlock {
				return nil, fmt.Errorf("invalid initial property row")
			}
			if multi.Len() == 0 {
				multi.Write(value)
			}
			multi.WriteByte('\n')
			multi.Write(line)
			continue
		}
		flushRow()
		if !same {
			if len(valSlab) >= slabFlushBytes || len(pRows) >= maxPendingRows {
				if err := flushBlocks(); err != nil {
					return nil, err
				}
			}
			off := len(nameSlab)
			nameSlab = append(nameSlab, n...)
			blocks = append(blocks, pendingBlock{nameOff: off, nameLen: len(n), rowStart: len(pRows), rowEnd: len(pRows)})
			curName = n
			hasBlock = true
			lastSrc, lastSrcStr = nil, ""
		}
		if internedKey == "" {
			internedKey = keys.intern(k)
		}
		if internedSrc == "" {
			internedSrc = sources.intern(s)
			lastSrc, lastSrcStr = s, internedSrc
		}
		if firstKey == "" {
			firstKey = internedKey
		}
		key, source, value = internedKey, internedSrc, v
	}
	flushRow()
	if err := flushBlocks(); err != nil {
		return nil, err
	}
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
	n = min(n, max(1, len(data)/14))
	var rows []snapshotRow
	var snaps []*model.Snapshot
	type nameSpan struct{ off, nameLen, guidLen int }
	var spans []nameSpan
	var slab []byte
	for rem := data; len(rem) > 0; {
		var line []byte
		line, rem = nextLine(rem)
		var f [12][]byte
		i := len(snaps)
		for j := range len(f) - 1 {
			tab := bytes.IndexByte(line, '\x09')
			if tab < 0 {
				return nil, fmt.Errorf("line %d: expected 12 tab-separated columns", i+1)
			}
			f[j], line = line[:tab], line[tab+1:]
		}
		if len(f[0]) == 0 || bytes.IndexByte(line, '\x09') >= 0 {
			return nil, fmt.Errorf("line %d: expected 12 tab-separated columns", i+1)
		}
		f[11] = line
		if at := bytes.IndexByte(f[0], '@'); at <= 0 || at == len(f[0])-1 {
			return nil, fmt.Errorf("line %d: invalid snapshot name", i+1)
		}
		if i == 0 {
			rows = make([]snapshotRow, n)
			snaps = make([]*model.Snapshot, 0, n)
			spans = make([]nameSpan, n)
			slab = make([]byte, 0, min(len(data), n*(len(f[0])+len(f[1])+8)))
		}
		var r *snapshotRow
		if i < len(rows) {
			r = &rows[i]
		} else {
			r = new(snapshotRow)
			spans = append(spans, nameSpan{})
		}
		off := len(slab)
		slab = append(slab, f[0]...)
		slab = append(slab, f[1]...)
		spans[i] = nameSpan{off, len(f[0]), len(f[1])}
		r.CreateTXG = model.NumberIntoBytes(&r.txg, f[2])
		r.Creation = model.NumberIntoBytes(&r.creation, f[3])
		r.Used = model.NumberIntoBytes(&r.used, f[4])
		r.Referenced = model.NumberIntoBytes(&r.referenced, f[5])
		r.Written = model.NumberIntoBytes(&r.written, f[6])
		r.LogicalReferenced = model.NumberIntoBytes(&r.logical, f[7])
		r.CompressRatio = model.RatioIntoBytes(&r.ratio, f[8])
		r.UserRefs = model.NumberIntoBytes(&r.holds, f[9])
		if len(f[10]) != 1 || f[10][0] != '-' {
			r.Clones = strings.Split(string(f[10]), ",")
		}
		if string(f[11]) == "on" || string(f[11]) == "off" {
			r.deferred = string(f[11]) == "on"
			r.DeferDestroy = &r.deferred
		}
		snaps = append(snaps, &r.Snapshot)
	}
	if len(snaps) > 0 {
		text := string(slab)
		for i := range snaps {
			s := spans[i]
			snaps[i].Name = text[s.off : s.off+s.nameLen]
			snaps[i].GUID = text[s.off+s.nameLen : s.off+s.nameLen+s.guidLen]
		}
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
