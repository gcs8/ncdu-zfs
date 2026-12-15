package block

import (
	"bytes"
	"cmp"
	"fmt"
	"math/bits"
	"regexp"
	"slices"
	"strings"
)

// No BP identity, physical extent, SA text, cryptographic fields or names
// survive line decoding. All sums are bounded by the pointer and size caps.
type Totals struct{ Count, Logical, Physical, Allocated uint64 }
type Level struct {
	Totals
	Codecs map[string]uint64
	Ratios [8]uint64
}
type Placement struct{ Data, Metadata Totals }
type Summary struct {
	Generation                                            map[uint64]uint64 `json:",omitempty"`
	Levels                                                [32]Level
	Spill, Directories                                    Totals
	Sizes                                                 [26]uint64
	Top                                                   map[uint64]Placement
	Copies                                                [4]uint64
	Ditto, Gang, Embedded, Holes, Redacted, Dedup, Unique uint64
	Pointers, Objects, Generations, Skipped               uint64
	Birth                                                 [64]Totals
	Boundary                                              uint64
	Relative                                              [3]Totals
	FileBytes, GapBytes                                   uint64
}
type address struct{ top, asize uint64 }
type pointer struct {
	level, logical, physical, birth, fill uint64
	codec                                 string
	copies                                int
	addresses                             [3]address
	embedded, hole, redacted, gang, dedup bool
	data, protected                       bool
}

var (
	offsetRow = regexp.MustCompile(`^ *([\da-f]+) +L([\da-f]+) +(.+)$`)
	dva       = regexp.MustCompile(`^DVA\[([012])\]=<([0-9]+):([a-f0-9]+):([a-f0-9]+)> +`)
	ordinary  = regexp.MustCompile(`^([a-zA-Z0-9_-]+) ([a-zA-Z0-9_-]+) (unencrypted|encrypted|authenticated|indirect-MAC) (LE|BE) (gang|contiguous) (dedup|unique) (zero|single|double|triple) size=([a-f0-9]+)L/([a-f0-9]+)P birth=([0-9]+)L/([0-9]+)P fill=([0-9]+)$`)
	embedded  = regexp.MustCompile(`^et=([02]) ([a-zA-Z0-9_-]+) size=([a-f0-9]+)L/([a-f0-9]+)P birth=([0-9]+)L$`)
	hole      = regexp.MustCompile(`^size=([a-f0-9]+)L birth=([0-9]+)L$`)
	inner     = regexp.MustCompile(`^\[L(\d+) ([a-zA-Z0-9 _/-]+(?:\[\])?)\] `)
)
var codecs = []string{"uncompressed", "off", "lz4", "lzjb", "zle", "zstd", "gzip", "gzip-1", "gzip-2", "gzip-3", "gzip-4", "gzip-5", "gzip-6", "gzip-7", "gzip-8", "gzip-9", "empty", "on"}

// 2.1 does not print spill BPs. 2.1 and 2.2 can print a gang copy
// label one below the number of DVAs; the addresses remain authoritative.
func (t Target) legacySpill() bool { return strings.HasPrefix(t.Build, "zfs-2.1.") }

func (t Target) pre23() bool { return t.legacySpill() || strings.HasPrefix(t.Build, "zfs-2.2.") }

func (t Target) parseBP(raw []byte, level uint64, kind string) (pointer, error) {
	p := pointer{level: level}
	raw, _, _ = bytes.Cut(raw, []byte(" cksum="))
	for m := dva.FindSubmatch(raw); m != nil; m = dva.FindSubmatch(raw) {
		if p.copies == 3 || num(m[1], 10) != uint64(p.copies) {
			return p, ErrFrame
		}
		v, a := num(m[2], 10), num(m[4], 16)
		if v >= 4096 || a == 0 || a > 1<<32 || num(m[3], 16) == ^uint64(0) {
			return p, ErrFrame
		}
		p.addresses[p.copies] = address{v, a}
		p.copies++
		raw = raw[len(m[0]):]
	}
	if p.copies == 0 {
		switch {
		case bytes.HasPrefix(raw, []byte("HOLE ")):
			p.hole = true
			raw = raw[5:]
		case bytes.HasPrefix(raw, []byte("REDACTED ")):
			p.redacted = true
			raw = raw[9:]
		case bytes.HasPrefix(raw, []byte("EMBEDDED ")):
			p.embedded = true
			raw = raw[9:]
		default:
			return p, ErrFrame
		}
	} else if bytes.HasPrefix(raw, []byte("salt=")) {
		// Encrypted BPs carry salt and IV in place of a third DVA.
		_, rest, ok := bytes.Cut(raw, []byte(" iv="))
		if !ok || p.copies > 2 {
			return p, ErrFrame
		}
		_, raw, ok = bytes.Cut(rest, []byte(" "))
		if !ok {
			return p, ErrFrame
		}
	}
	m := inner.FindSubmatch(raw)
	if m == nil || num(m[1], 10) != level {
		return p, ErrFrame
	}
	// For DMU_OT_NEWTYPE the table gives only the byteswap name.
	// snprintf_blkptr adds the metadata bit, which determines L0 placement.
	if slices.Contains(byteswapKinds, kind) {
		p.data = string(m[2]) == "bswap data "+kind
		if !p.data && string(m[2]) != "bswap metadata "+kind {
			return p, ErrFrame
		}
	} else if kind != "" && !bytes.Equal(m[2], []byte(kind)) {
		return p, ErrFrame
	}
	raw = raw[len(m[0]):]
	var codec []byte
	switch {
	case p.hole || p.redacted:
		m = hole.FindSubmatch(raw)
		if m == nil {
			return p, ErrFrame
		}
		p.logical = num(m[1], 16)
		p.birth = num(m[2], 10)
	case p.embedded:
		m = embedded.FindSubmatch(raw)
		if m == nil || level != 0 {
			return p, ErrFrame
		}
		p.redacted = m[1][0] == '2'
		p.embedded = !p.redacted
		codec = m[2]
		p.logical = num(m[3], 16)
		p.physical = num(m[4], 16)
		p.birth = num(m[5], 10)
		p.fill = 1
	default:
		m = ordinary.FindSubmatch(raw)
		if m == nil {
			return p, ErrFrame
		}
		codec = m[2]
		p.protected = level == 0 && string(m[3]) == "encrypted" || level > 0 && string(m[3]) == "indirect-MAC"
		p.gang = string(m[5]) == "gang"
		names := [4]string{"zero", "single", "double", "triple"}
		if string(m[7]) != names[p.copies] {
			// The old printer decrements only if DVA[2] is small enough.
			// Unused address slots are zero for one- and two-DVA pointers.
			if !t.pre23() || !p.gang || p.addresses[2].asize > p.addresses[1].asize/2 || string(m[7]) != names[p.copies-1] {
				return p, ErrFrame
			}
		}
		p.dedup = string(m[6]) == "dedup"
		p.logical = num(m[8], 16)
		p.physical = num(m[9], 16)
		p.birth = num(m[10], 10)
		p.fill = num(m[12], 10)
		if num(m[11], 10)>>63 != 0 || p.fill>>48 != 0 {
			return p, ErrFrame
		}
	}
	if p.birth == 0 || p.birth>>63 != 0 || p.logical > 1<<24 || p.physical > 1<<24 {
		return p, ErrFrame
	}
	if !p.hole && !p.redacted {
		i := slices.Index(codecs, string(codec))
		if i < 0 || p.logical == 0 || p.physical == 0 {
			return p, ErrFrame
		}
		p.codec = codecs[i]
	}
	return p, nil
}

func (t *Totals) add(p pointer) {
	t.Count++
	t.Logical += p.logical
	t.Physical += p.physical
	for _, a := range p.addresses[:p.copies] {
		t.Allocated += a.asize
	}
}

func (s *Summary) add(p pointer, dir, spill bool) error {
	s.Pointers++
	if s.Pointers > MaxPointers {
		return ErrLimit
	}
	if p.redacted {
		s.Redacted++
		return nil
	}
	if p.hole {
		s.Holes++
		return nil
	}
	if p.embedded {
		s.Embedded++
	} else {
		s.Copies[p.copies]++
		if p.dedup {
			s.Dedup++
		} else {
			s.Unique++
		}
		if p.gang {
			s.Gang++
		}
	}
	if spill {
		s.Spill.add(p)
	} else if dir {
		s.Directories.add(p)
	} else {
		l := &s.Levels[p.level]
		l.add(p)
		if l.Codecs == nil {
			l.Codecs = map[string]uint64{}
		}
		l.Codecs[p.codec]++
		// <1x, [1,2), [2,4), ..., >=64x.
		l.Ratios[min(7, bits.Len64(p.logical/p.physical))]++
		if p.level == 0 {
			s.Sizes[bits.Len64(p.logical-1)]++
			s.Birth[bits.Len64(p.birth)-1].add(p)
			if s.Boundary != 0 {
				s.Relative[1+cmp.Compare(p.birth, s.Boundary)].add(p)
			}
		}
	}
	if s.Top == nil {
		s.Top = make(map[uint64]Placement)
	}
	ditto := false
	for i, a := range p.addresses[:p.copies] {
		for _, prior := range p.addresses[:i] {
			if prior.top == a.top {
				ditto = true
			}
		}
		dst := s.Top[a.top]
		t := &dst.Data
		if dir || spill || p.level != 0 {
			t = &dst.Metadata
		}
		t.Count++
		t.Allocated += a.asize
		s.Top[a.top] = dst
	}
	if ditto {
		s.Ditto++
	}
	return nil
}

var segment = regexp.MustCompile(`^\t\tsegment \[([0-9a-f]+), ([0-9a-f]+)\) size +([0-9]+)$`)

// Frames, not a free-standing BP regex. An injected second heading, a
// private continuation resembling a record or an interrupted descent fails
// the whole batch. Only object IDs already in the preflight are accepted.
type Decoder struct {
	Measurement                                               *Measurement
	Sizes                                                     []uint64
	Target                                                    Target
	Creation                                                  uint64
	Want                                                      []Object
	Summary                                                   *Summary
	index                                                     int
	state                                                     string
	obj                                                       Object
	end, protectedFill                                        [32]uint64
	encrypted                                                 bool
	gen, mode, size, segEnd, segBytes, covered, roots, leaves uint64
	hasGen, hasMode, hasSize, spillFlag, skip                 bool
}

// Only fixed check names and preflight IDs can cross the inspection boundary.
func (d *Decoder) reject(check string) error {
	if d.Measurement != nil {
		if d.obj.Kind != "" {
			check = fmt.Sprintf("object %d: %s", d.obj.ID, check)
		}
		d.Measurement.Failure = check
	}
	return ErrFrame
}

func (d *Decoder) Line(row []byte) error {
	if d.state == "spill" {
		if !bytes.Equal(row, []byte("Indirect blocks:")) {
			return d.reject("missing heading after spill")
		}
		d.state = "bp"
		return nil
	}
	if len(row) == 0 {
		return nil
	}
	if d.state == "" {
		txg, _, err := d.Target.header(row)
		if err != nil || txg != d.Creation {
			return d.reject("dataset identity or creation TXG")
		}
		d.state = "header"
		return nil
	}
	if columns.Match(row) {
		if d.state != "header" {
			if err := d.finishObject(); err != nil {
				return err
			}
		}
		if d.index >= len(d.Want) {
			return d.reject("extra object")
		}
		d.obj = d.Want[d.index]
		d.state = "object"
		return nil
	}
	switch d.state {
	case "object":
		m := objRow.FindSubmatch(row)
		if m == nil {
			return d.reject("object row syntax")
		}
		o, err := objectFields(m, d.Measurement != nil)
		if err != nil || o != d.obj {
			return d.reject("object fields changed since table")
		}
		*d = Decoder{Measurement: d.Measurement, Target: d.Target, Creation: d.Creation, Want: d.Want, Sizes: d.Sizes, Summary: d.Summary, index: d.index + 1, obj: o, state: "meta"}
	case "meta":
		// Only this preamble precedes the unescaped bonus viewers. A name
		// cannot establish or replace a spill flag once we have passed it.
		if flags, ok := bytes.CutPrefix(row, []byte("\tdnode flags:")); ok {
			for _, f := range bytes.Fields(flags) {
				if string(f) == "SPILL_BLKPTR" {
					d.spillFlag = true
				}
			}
			d.state = "maxblkid"
		} else if !bytes.Contains(row, []byte(" bonus ")) {
			return d.reject("dnode flags")
		}
	case "maxblkid":
		v, ok := bytes.CutPrefix(row, []byte("\tdnode maxblkid: "))
		if !ok || num(v, 10) != d.obj.Span/d.obj.Block-1 {
			return d.reject("maxblkid mismatch")
		}
		d.state = "bonus"
	case "bonus":
		return d.bonus(row)
	case "bp", "segments":
		if m := segment.FindSubmatch(row); m != nil {
			a, b, n := num(m[1], 16), num(m[2], 16), num(m[3], 10)
			if b <= a || a < d.segEnd || b > d.obj.Span || b-a != n {
				return d.reject("segment bounds")
			}
			d.segBytes += n
			d.segEnd = b
			d.state = "segments"
			return nil
		}
		if d.state != "bp" {
			return d.reject("unexpected row after segment")
		}
		m := offsetRow.FindSubmatch(row)
		if m == nil {
			return d.reject("block offset syntax")
		}
		off, l := num(m[1], 16), num(m[2], 16)
		if l >= d.obj.Levels || off>>63 != 0 || off < d.end[l] || off%d.obj.Block != 0 {
			return d.reject("block level, order or alignment")
		}
		p, err := d.Target.parseBP(m[3], l, d.obj.Kind)
		if err != nil {
			return d.reject("block pointer syntax")
		}
		// hole_birth preserves freed pointers beyond maxblkid after
		// truncation or discard. Only holes may exceed the current span.
		if !p.hole && off >= d.obj.Span {
			return d.reject("non-hole past span")
		}
		d.end[l] = off + d.obj.Block
		if p.hole {
			if d.skip || d.Measurement != nil {
				return nil
			}
			return d.Summary.add(p, false, false)
		}
		if d.encrypted {
			// A zero and a double fill can cancel in the per-level sum.
			if d.Measurement != nil && d.obj.Levels >= 3 && l == 0 && d.obj.Kind != Dnode && !p.redacted && !p.embedded && p.fill != 1 {
				return d.reject("invalid encrypted leaf fill")
			}
			d.encrypted = p.protected
			d.protectedFill[l] += p.fill
		}
		if l == d.obj.Levels-1 {
			d.roots += p.fill
		}
		if l == 0 {
			if d.obj.Kind == Dnode {
				// A dnode BP's fill counts objects, not leaf blocks. Segments
				// describe occupied 512-byte slots, including large dnodes.
				if p.fill > d.obj.Block/512 {
					return d.reject("dnode fill exceeds block")
				}
				d.leaves += p.fill
			} else {
				d.leaves++
			}
			d.covered += d.obj.Block
			if !p.redacted && p.logical != d.obj.Block {
				return d.reject("leaf size mismatch")
			}
		}
		if d.skip {
			return nil
		}
		if d.Measurement != nil {
			d.Measurement.add(p, d.obj, false)
		} else {
			return d.Summary.add(p, d.obj.Kind == Directory, false)
		}
	default:
		return d.reject("unexpected object framing")
	}
	return nil
}

func (d *Decoder) bonus(row []byte) error {
	// There must be exactly one heading per preflighted object. A
	// premature heading leaves the real one in the BP grammar, where it
	// fails. A fake intervening object consumes a required ID and cannot
	// absorb the real object header. No resynchronization after an error.
	if bytes.Equal(row, []byte("Indirect blocks:")) {
		if d.spillFlag && !d.Target.legacySpill() {
			return d.reject("missing spill")
		}
		d.state = "bp"
		return nil
	}
	if v, ok := bytes.CutPrefix(row, []byte("Spill block: ")); ok {
		if !d.spillFlag || d.Target.legacySpill() {
			return d.reject("unexpected spill")
		}
		d.state = "spill"
		p, err := d.Target.parseBP(v, 0, "")
		if err != nil {
			return d.reject("spill pointer syntax")
		}
		if d.skip {
			return nil
		}
		if d.Measurement != nil {
			d.Measurement.add(p, d.obj, true)
			return nil
		}
		return d.Summary.add(p, false, true)
	}
	d.encrypted = d.encrypted || bytes.Equal(row, []byte("\t\t(object encrypted)"))
	// Never retain path, target, directory entries, SA xattrs or any other
	// bonus text. Non-indented continuations are ambiguous, not data.
	if (d.obj.Kind == "FUID table" || d.obj.Kind == "packed nvlist") && bytes.HasPrefix(row, []byte("        ")) {
		return nil
	}
	if row[0] != '\t' || bytes.HasPrefix(row, []byte("\tdnode ")) {
		return d.reject("ambiguous bonus continuation")
	}
	if bytes.HasPrefix(row, []byte("\t\t")) || bytes.HasPrefix(row, []byte("\tSA xattrs:")) {
		return nil
	}
	key, v, ok := bytes.Cut(row[1:], []byte{'\t'})
	if !ok {
		return nil
	}
	switch string(key) {
	case "gen":
		if d.hasGen {
			return d.reject("duplicate generation")
		}
		d.gen = num(v, 10)
		d.hasGen = true
		if d.gen == 0 || d.gen>>63 != 0 {
			return d.reject("invalid generation")
		}
	case "mode":
		if d.hasMode {
			return d.reject("duplicate mode")
		}
		d.mode = num(v, 8)
		d.hasMode = true
		if d.mode > 0177777 {
			return d.reject("invalid mode")
		}
		d.skip = d.mode&0170000 != 0100000 && d.mode&0170000 != 0040000
	case "size":
		if d.hasSize {
			return d.reject("duplicate size")
		}
		d.size = num(v, 10)
		d.hasSize = true
		if d.size>>63 != 0 {
			return d.reject("invalid size")
		}
	}
	return nil
}

func (d *Decoder) finishObject() error {
	segments := d.covered == d.segBytes
	if d.obj.Kind == Dnode {
		// Before 2.3 dnode_next_offset can stop at a block filled
		// with large dnodes. The BP fill checks still cover the whole tree.
		minimum := d.leaves * 512
		if d.Target.pre23() {
			minimum = min(minimum, 512)
		}
		segments = d.segBytes >= minimum && d.segBytes <= d.covered && d.segBytes%512 == 0 && (d.leaves > 0 || d.segBytes == 0)
	} else if d.Measurement != nil && d.encrypted && d.obj.Levels >= 3 && d.segBytes == 0 {
		// With no key, dbuf_findbp can fail the parent read for
		// dnode_next_offset even after visit_indirect walked the tree.
		// Require encrypted leaves and matching MAC fill at every level.
		segments = !slices.ContainsFunc(d.protectedFill[:d.obj.Levels], func(n uint64) bool { return n != d.leaves })
	}
	if !segments {
		return d.reject("segment coverage mismatch")
	}
	if d.state != "bp" && d.state != "segments" || d.roots != d.leaves ||
		d.obj.Disk > 0 && d.leaves == 0 && !d.spillFlag {
		return d.reject("incomplete pointer tree or fill mismatch")
	}
	if d.hasMode && (!d.hasGen || !d.hasSize) {
		return d.reject("incomplete attributes")
	}
	if d.hasMode && ((d.obj.Kind == Directory) != (d.mode&0170000 == 0040000)) {
		return d.reject("mode mismatch")
	}
	if d.Measurement != nil {
		return nil
	}
	if len(d.Sizes) > 0 {
		if d.skip {
			return ErrFrame
		}
		if d.obj.Kind == File {
			size := d.Sizes[d.index-1]
			if d.hasSize && d.size != size {
				return ErrFrame
			}
			d.size = size
			d.hasSize = true
		}
	}
	if d.skip {
		d.Summary.Skipped++
		return nil
	}
	if d.hasGen {
		if d.Summary.Generation == nil {
			d.Summary.Generation = make(map[uint64]uint64)
		}
		if _, ok := d.Summary.Generation[d.obj.ID]; ok {
			return ErrFrame
		}
		d.Summary.Generation[d.obj.ID] = d.gen
		d.Summary.Generations++
	}
	if d.hasSize && d.obj.Kind == File {
		if d.size > ^uint64(0)-d.Summary.FileBytes {
			return ErrLimit
		}
		d.Summary.FileBytes += d.size
		if d.size > d.covered {
			d.Summary.GapBytes += d.size - d.covered
		}
	}
	d.Summary.Objects++
	return nil
}

func (d *Decoder) Finish() error {
	if d.index != len(d.Want) {
		d.obj = d.Want[d.index]
		return d.reject("missing object")
	}
	return d.finishObject()
}
