package zfs

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/runner"
)

// Retain typed rows, not the original dump. Histograms are folded as they
// arrive, never stored per slab. Indirect birth offsets are discarded.
type Allocator struct {
	Vdevs []SlabGroup
	Logs  []LogMap
	Stats *EntryCounts
}
type SlabGroup struct {
	ID                 uint64
	Class              string
	Shift, FlushObject *uint64
	Slabs              []Metaslab
	Stored, Rebuilt    Histogram
	Indirect           *Indirect
}
type Metaslab struct {
	Offset, Map, Length, Alloc, Free uint64
	Fragmentation, Unflushed         *uint64
	Runs                             *Runs `json:",omitempty"`
}

func (s Metaslab) Size() uint64 { return s.Free + s.Alloc }

type Runs struct{ Segments, Largest uint64 }
type Histogram struct {
	Bins    [64]uint64
	Covered int
}
type LogMap struct {
	Object, TXG, Length uint64
	Stats               *EntryCounts
}
type EntryCounts struct{ Valid, Total uint64 }
type Indirect struct {
	BirthObject, MappingObject, MaxOffset, Bytes, Count uint64
	BirthTXGs                                           []uint64
}

const (
	maxSlabs   = 131072
	maxVdevs   = 4096
	maxLogMaps = 65536
	maxBirths  = 65536
)

// Header counts are promises, not allocation sizes. Each fixed sub-record
// must finish before another begins. An empty histogram prints no bins.
type slabDecoder struct {
	mode                          string
	budget                        runner.VdevCost
	result                        Allocator
	next                          string
	v                             *SlabGroup
	slab                          *Metaslab
	expected, total, births, left int
	bins                          *Histogram
	lastBin                       int
	mapID                         uint64
	statIndex                     int
	lastOffset                    uint64
	logEntries                    EntryCounts
}

var (
	vdevLine  = regexp.MustCompile(`^vdev ([0-9]+)(?: (special|dedup|log))?(?: metaslab shift ([0-9]+))?(?: ms_unflushed_phys object ([0-9]+))?$`)
	slabLine  = regexp.MustCompile(`^metaslab ([0-9]+) offset ([0-9a-f]+) spacemap ([0-9]+) free ([0-9]+)$`)
	runLine   = regexp.MustCompile(`^segments ([0-9]+) maxsize ([0-9]+) freepct ([0-9]+)%$`)
	entryLine = regexp.MustCompile(`^([0-9]+) valid entries out of ([0-9]+) - (?:txg ([0-9]+)|total)$`)
)

func numberField(s string, base int) (uint64, bool) {
	n, err := strconv.ParseUint(s, base, 64)
	return n, err == nil
}

func numberAfter(line, prefix string, base int) (uint64, bool) {
	s, ok := strings.CutPrefix(line, prefix)
	if !ok {
		return 0, false
	}
	return numberField(s, base)
}

func objectID(line, prefix string) (uint64, bool) {
	s, ok := strings.CutSuffix(line, ":")
	if !ok {
		return 0, false
	}
	id, ok := numberAfter(s, prefix, 10)
	return id, ok && id != 0
}

func (d *slabDecoder) line(raw []byte) error {
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return nil
	}
	if d.bins != nil {
		if index, ok := strings.CutSuffix(fields[0], ":"); ok && len(index) > 0 && index[0] >= '0' && index[0] <= '9' {
			if len(fields) < 2 || len(fields) > 3 || len(fields) == 3 && strings.Trim(fields[2], "*") != "" {
				return errEvidence
			}
			i, ok := numberField(index, 10)
			n, valid := numberField(fields[1], 10)
			if !ok || !valid || i >= 64 || d.lastBin >= 0 && int(i) != d.lastBin+1 || n > math.MaxUint64-d.bins.Bins[i] {
				return errEvidence
			}
			d.lastBin = int(i)
			d.bins.Bins[i] += n
			return nil
		}
		d.bins = nil
	}
	line := strings.Join(fields, " ")
	switch d.next {
	case "":
		if line != "Metaslabs:" {
			return errEvidence
		}
		d.next = "vdev"
	case "vdev", "row":
		if line == "Flush data:" && d.slab != nil && d.slab.Unflushed == nil {
			d.next = "txg"
			return nil
		}
		if strings.HasPrefix(line, "vdev ") {
			if !d.groupComplete() || len(d.result.Vdevs) >= maxVdevs {
				return errEvidence
			}
			return d.vdev(line)
		}
		if d.v == nil {
			return errEvidence
		}
		if line == "Log Space Maps in Pool:" {
			if !d.groupComplete() {
				return errEvidence
			}
			d.next = "logs"
			d.slab = nil
			return nil
		}
		if strings.HasPrefix(line, "indirect births obj ") {
			id, ok := objectID(line, "indirect births obj ")
			if !ok || d.v.Indirect != nil || len(d.v.Slabs) != 0 {
				return errEvidence
			}
			d.v.Indirect = &Indirect{BirthObject: id}
			d.next = "vib_count"
			d.lastOffset = 0
			return nil
		}
		return d.startSlab(line)
	case "count":
		if len(fields) != 5 || fields[0] != "metaslabs" || fields[2] != "offset" || fields[3] != "spacemap" || fields[4] != "free" {
			return errEvidence
		}
		n, ok := numberField(fields[1], 10)
		if !ok || n > uint64(maxSlabs-d.total) || d.mode == "-mmm" && n != uint64(d.budget.Slabs) {
			return errEvidence
		}
		d.expected = int(n)
		d.total += d.expected
		d.next = "rule"
	case "rule":
		if line != "--------------- ------------------- --------------- ------------" {
			return errEvidence
		}
		d.next = "row"
	case "vib_count", "birth", "mapping", "vim_max_offset", "vim_bytes_mapped", "vim_count":
		return d.indirect(line, fields)
	case "runs":
		m := runLine.FindStringSubmatch(line)
		if m == nil {
			return errEvidence
		}
		n, ok := numberField(m[1], 10)
		largest, valid := numberField(m[2], 10)
		pct, good := numberField(m[3], 10)
		if !ok || !valid || !good || pct > 100 {
			return errEvidence
		}
		d.slab.Runs = &Runs{n, largest}
		d.next = "memory"
	case "memory":
		if line != "In-memory histogram:" {
			return errEvidence
		}
		d.beginBins(&d.v.Rebuilt)
		d.afterRuns()
	case "map":
		if strings.HasPrefix(line, "On-disk histogram: fragmentation ") {
			if d.mode == "-m" {
				return errEvidence
			}
			n, ok := numberAfter(line, "On-disk histogram: fragmentation ", 10)
			if !ok || n > 100 && n != math.MaxUint64 {
				return errEvidence
			}
			if n <= 100 {
				d.slab.Fragmentation = &n
			}
			d.beginBins(&d.v.Stored)
			d.next = "object"
			return nil
		}
		fallthrough
	case "object":
		n, ok := objectID(line, "space map object ")
		if !ok || n != d.mapID {
			return errEvidence
		}
		d.next = "length"
	case "length":
		n, ok := numberAfter(line, "smp_length = 0x", 16)
		if !ok {
			return errEvidence
		}
		if d.slab != nil {
			d.slab.Length = n
		} else {
			d.result.Logs[len(d.result.Logs)-1].Length = n
		}
		d.next = "alloc"
	case "alloc":
		n, ok := numberAfter(line, "smp_alloc = 0x", 16)
		if !ok {
			return errEvidence
		}
		// Log maps can contain negative net allocation rendered as two's complement.
		if d.slab == nil {
			d.next = "logs"
			return nil
		}
		d.slab.Alloc = n
		d.next = "row"
	case "txg":
		n, ok := numberAfter(line, "unflushed txg=", 10)
		if !ok {
			return errEvidence
		}
		d.slab.Unflushed = &n
		d.next = "row"
	case "logs", "stats":
		return d.logLine(line, fields)
	default:
		return errEvidence
	}
	return nil
}

func (d *slabDecoder) vdev(line string) error {
	m := vdevLine.FindStringSubmatch(line)
	if m == nil {
		return errEvidence
	}
	id, ok := numberField(m[1], 10)
	if !ok || id != d.budget.ID+uint64(len(d.result.Vdevs)) || d.mode == "-mmm" && len(d.result.Vdevs) > 0 {
		return errEvidence
	}
	v := SlabGroup{ID: id, Class: "normal"}
	if m[2] != "" {
		v.Class = strings.Clone(m[2])
	}
	if m[3] != "" {
		n, ok := numberField(m[3], 10)
		if !ok || n > 63 {
			return errEvidence
		}
		v.Shift = &n
	}
	if m[4] != "" {
		n, ok := numberField(m[4], 10)
		if !ok || n == 0 {
			return errEvidence
		}
		v.FlushObject = &n
	}
	d.result.Vdevs = append(d.result.Vdevs, v)
	d.v = &d.result.Vdevs[len(d.result.Vdevs)-1]
	d.slab = nil
	d.next = "count"
	return nil
}

func (d *slabDecoder) startSlab(line string) error {
	m := slabLine.FindStringSubmatch(line)
	if m == nil {
		return errEvidence
	}
	id, ok := numberField(m[1], 10)
	off, a := numberField(m[2], 16)
	obj, b := numberField(m[3], 10)
	free, c := numberField(m[4], 10)
	if !ok || !a || !b || !c || id != uint64(len(d.v.Slabs)) || id >= uint64(d.expected) {
		return errEvidence
	}
	d.v.Slabs = append(d.v.Slabs, Metaslab{Offset: off, Map: obj, Free: free})
	d.slab = &d.v.Slabs[id]
	d.mapID = obj
	if d.mode == "-mmm" {
		d.next = "runs"
	} else {
		d.afterRuns()
	}
	return nil
}

func (d *slabDecoder) beginBins(h *Histogram) { d.bins = h; d.lastBin = -1; h.Covered++ }

func (d *slabDecoder) afterRuns() {
	if d.mapID != 0 {
		d.next = "map"
	} else {
		d.next = "row"
	}
}

func (d *slabDecoder) groupComplete() bool { return d.v == nil || len(d.v.Slabs) == d.expected }

func (d *slabDecoder) indirect(line string, f []string) error {
	v := d.v.Indirect
	switch d.next {
	case "vib_count":
		n, ok := numberAfter(line, "vib_count = ", 10)
		if !ok || n > uint64(maxBirths-d.births) {
			return errEvidence
		}
		d.births += int(n)
		d.left = int(n)
		d.next = "mapping"
		if n > 0 {
			d.next = "birth"
		}
	case "birth":
		if len(f) != 5 || f[0] != "offset" || f[2] != "->" || f[3] != "txg" {
			return errEvidence
		}
		off, ok := numberField(f[1], 16)
		txg, valid := numberField(f[4], 10)
		if !ok || !valid || off <= d.lastOffset || txg == 0 {
			return errEvidence
		}
		d.lastOffset = off
		v.BirthTXGs = append(v.BirthTXGs, txg)
		d.left--
		if d.left == 0 {
			d.next = "mapping"
		}
	case "mapping":
		id, ok := objectID(line, "indirect mapping obj ")
		if !ok {
			return errEvidence
		}
		v.MappingObject = id
		d.next = "vim_max_offset"
	case "vim_max_offset":
		n, ok := numberAfter(line, "vim_max_offset = 0x", 16)
		if !ok {
			return errEvidence
		}
		v.MaxOffset = n
		d.next = "vim_bytes_mapped"
	case "vim_bytes_mapped":
		n, ok := numberAfter(line, "vim_bytes_mapped = 0x", 16)
		if !ok {
			return errEvidence
		}
		v.Bytes = n
		d.next = "vim_count"
	case "vim_count":
		n, ok := numberAfter(line, "vim_count = ", 10)
		if !ok {
			return errEvidence
		}
		v.Count = n
		d.next = "row"
	}
	return nil
}

func (d *slabDecoder) logLine(line string, f []string) error {
	if d.next == "logs" {
		if line == "Log Space Map Obsolete Entry Statistics:" {
			d.next = "stats"
			return nil
		}
		if len(f) != 6 || f[0] != "Log" || f[1] != "Spacemap" || f[2] != "object" || f[4] != "txg" || len(d.result.Logs) >= maxLogMaps {
			return errEvidence
		}
		id, ok := numberField(f[3], 10)
		txg, valid := numberField(f[5], 10)
		if !ok || !valid || id == 0 || txg == 0 {
			return errEvidence
		}
		logs := d.result.Logs
		if len(logs) > 0 && txg <= logs[len(logs)-1].TXG {
			return errEvidence
		}
		d.result.Logs = append(logs, LogMap{Object: id, TXG: txg})
		d.mapID = id
		d.next = "object"
		return nil
	}
	m := entryLine.FindStringSubmatch(line)
	if m == nil {
		return errEvidence
	}
	valid, ok := numberField(m[1], 10)
	total, good := numberField(m[2], 10)
	if !ok || !good || valid > total {
		return errEvidence
	}
	counts := EntryCounts{valid, total}
	if m[3] == "" {
		if d.statIndex == 0 || d.logEntries != counts {
			return errEvidence
		}
		d.result.Stats = &counts
		d.next = "done"
		return nil
	}
	txg, ok := numberField(m[3], 10)
	if !ok || total > math.MaxUint64-d.logEntries.Total {
		return errEvidence
	}
	// No entries prints a synthetic txg 0. Empty log objects can be
	// absent from the per-TXG stats, so join on TXG, not ordinal.
	if txg == 0 && total == 0 && d.statIndex == 0 {
		d.statIndex = -1
		return nil
	}
	if d.statIndex < 0 {
		return errEvidence
	}
	logs := d.result.Logs
	for d.statIndex < len(logs) && logs[d.statIndex].TXG < txg {
		d.statIndex++
	}
	if d.statIndex >= len(logs) || logs[d.statIndex].TXG != txg {
		return errEvidence
	}
	logs[d.statIndex].Stats = &counts
	d.statIndex++
	d.logEntries.Valid += valid
	d.logEntries.Total += total
	return nil
}

func (d *slabDecoder) complete() bool {
	return (d.next == "done" || d.next == "row") && d.groupComplete() && d.result.valid(d.mode, d.budget)
}

// Apply the same numerical and shape checks on a private cache hit. In
// particular, a nil log summary and zero valid entries are not equivalent.
func (a *Allocator) valid(mode string, budget runner.VdevCost) bool {
	if a == nil || len(a.Vdevs) == 0 || len(a.Vdevs) > maxVdevs || len(a.Logs) > maxLogMaps {
		return false
	}
	if mode == "-mmm" && (len(a.Vdevs) != 1 || len(a.Vdevs[0].Slabs) != budget.Slabs) {
		return false
	}
	var groups, slabs, births int
	var totalBytes uint64
	var stored, rebuilt Histogram
	for i, v := range a.Vdevs {
		if v.ID != budget.ID+uint64(i) || v.Shift != nil && *v.Shift > 63 ||
			v.FlushObject != nil && (*v.FlushObject == 0 || a.Stats == nil) {
			return false
		}
		switch v.Class {
		case "normal", "special", "dedup", "log":
		default:
			return false
		}
		if v.Shift != nil {
			groups++
		}
		slabs += len(v.Slabs)
		if slabs > maxSlabs {
			return false
		}
		if x := v.Indirect; x != nil {
			births += len(x.BirthTXGs)
			if births > maxBirths || x.BirthObject == 0 || x.MappingObject == 0 || x.Bytes > x.MaxOffset {
				return false
			}
		}
		var end uint64
		for _, s := range v.Slabs {
			if s.Offset < end || s.Free > math.MaxInt64 || s.Alloc > math.MaxInt64-s.Free || s.Size() == 0 ||
				s.Offset > math.MaxUint64-s.Size() || totalBytes > math.MaxUint64-s.Size() {
				return false
			}
			end = s.Offset + s.Size()
			totalBytes += s.Size()
			if v.Shift != nil && s.Size() > uint64(1)<<*v.Shift {
				return false
			}
			if (s.Unflushed != nil) != (a.Stats != nil) || s.Map == 0 && (s.Length != 0 || s.Alloc != 0 || s.Fragmentation != nil) {
				return false
			}
			if s.Fragmentation != nil && (*s.Fragmentation > 100 || mode == "-m") {
				return false
			}
			if (s.Runs != nil) != (mode == "-mmm") || s.Runs != nil && s.Runs.Largest > s.Free {
				return false
			}
		}
		if v.Stored.Covered < 0 || v.Stored.Covered > len(v.Slabs) || v.Rebuilt.Covered < 0 || v.Rebuilt.Covered > len(v.Slabs) {
			return false
		}
		if mode == "-m" && v.Stored.Covered != 0 || mode != "-mmm" && v.Rebuilt.Covered != 0 ||
			mode == "-mmm" && v.Rebuilt.Covered != len(v.Slabs) {
			return false
		}
		if !stored.add(v.Stored) || !rebuilt.add(v.Rebuilt) {
			return false
		}
	}
	if slabs == 0 || groups != 0 && groups != len(a.Vdevs) {
		return false
	}
	if a.Stats == nil {
		return len(a.Logs) == 0
	}
	var all EntryCounts
	var prev uint64
	for _, log := range a.Logs {
		if log.TXG <= prev || log.Object == 0 {
			return false
		}
		prev = log.TXG
		if v := log.Stats; v != nil {
			if v.Valid > v.Total || v.Total > math.MaxUint64-all.Total {
				return false
			}
			all.Total += v.Total
			all.Valid += v.Valid
		}
	}
	return *a.Stats == all
}

func (h *Histogram) add(other Histogram) bool {
	for i, n := range other.Bins {
		if n > math.MaxUint64-h.Bins[i] || other.Covered == 0 && n > 0 {
			return false
		}
		h.Bins[i] += n
	}
	h.Covered += other.Covered
	return true
}

func (a *Allocator) Histograms() (stored, rebuilt Histogram) {
	for _, v := range a.Vdevs {
		stored.add(v.Stored)
		rebuilt.add(v.Rebuilt)
	}
	return
}

func (v *SlabGroup) Pending() bool {
	for _, s := range v.Slabs {
		if s.Unflushed != nil && *s.Unflushed != 0 {
			return true
		}
	}
	return false
}
