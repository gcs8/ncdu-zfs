package block

import (
	"bytes"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const MaxCensus = 65536

// Dsize is the dnode's block charge, not exclusive ownership. Identity
// comes from the planned target, not a string extracted from the stream.
type Header struct{ Creation, Referenced, Objects uint64 }
type TypeUsage struct{ Count, Disk uint64 }
type List struct {
	Used, Entries            uint64
	Compressed, Uncompressed *uint64
	Legacy                   bool
}
type Census struct {
	Header
	Types             map[string]TypeUsage
	Slots, MaxSlot    uint64
	EmptyPercent      float64
	Dnode, Accounting TypeUsage
	Dead, Remap, Live *List
}

func (t Target) Count(row []byte) (Header, error) {
	m := datasetHeader.FindSubmatch(row)
	if m == nil || string(m[1]) != t.Name || (string(m[2]) == "ZVOL") != t.Zvol || num(m[3], 10) != t.Objset {
		return Header{}, ErrFrame
	}
	tx, ref, n := num(m[4], 10), num(m[5], 10), num(m[6], 10)
	if tx == 0 || tx > math.MaxInt64 || ref > math.MaxInt64 || n > math.MaxInt64 {
		return Header{}, ErrFrame
	}
	return Header{tx, ref, n}, nil
}

// No free-form names cross the boundary. At -ddd, ZIL records can
// contain newline-bearing names. Refuse the enclosing record before its
// first detail line; never search past it for an apparent list or table.
var (
	zilHeader   = regexp.MustCompile(`^    ZIL header: claim_txg [0-9]+, claim_blk_seq [0-9]+, claim_lr_seq [0-9]+ replay_seq [0-9]+, flags 0x[0-9a-f]+$`)
	listLine    = regexp.MustCompile(`^    (Deadlist|Livelist): ([0-9]+) \(([0-9]+)/([0-9]+) comp\), ([0-9]+) entries$`)
	legacyLine  = regexp.MustCompile(`^    old-format deadlist: object [0-9]+, ([0-9]+) blkptrs, (?:[0-9]+ freed, )?([0-9]+)$`)
	slotPercent = regexp.MustCompile(`^\tPercent empty: +([0-9]+\.[0-9]{6})$`)
)

// Known ZPL and ZVOL type labels, including the generic new-type names.
// Accept only these constants, never arbitrary printer suffixes.
var objsetKinds = []string{
	File, Directory, Volume, "zvol prop", "ZFS master node", "ZFS delete queue", "ZFS znode",
	"ZFS ACL", "ZFS V0 ACL", "ZFS SYSACL", "ZFS user/group/project quota", "ZFS user/group/project used",
	"FUID table", "FUID table size", "SA master node", "SA attr registration", "SA attr layouts", "System attributes",
	"other uint8[]", "other uint64[]", "other ZAP", "object directory", "object array", "packed nvlist", "packed nvlist size",
	"uint8", "uint16", "uint32", "uint64", "zap", "dnode", "objset", "znode", "oldacl", "acl",
}

type CensusDecoder struct {
	Target               Target
	Expected             Header
	Lists                bool
	result               Census
	stage                string
	zil, remapMarker     bool
	accounts             int
	seen, slots, maxSlot uint64
}

func (d *CensusDecoder) Line(row []byte) error {
	if len(row) == 0 {
		return nil
	}
	if len(row) > 4096 {
		return ErrLimit
	}
	switch d.stage {
	case "":
		h, err := d.Target.Count(row)
		if err != nil || h.Objects > MaxCensus || h.Objects != d.Expected.Objects || h.Creation != d.Expected.Creation {
			return ErrFrame
		}
		d.result.Header = h
		d.result.Types = make(map[string]TypeUsage)
		d.stage = "lists"
	case "lists", "remap":
		if columns.Match(row) {
			if d.stage == "remap" || d.Lists && d.result.Dead == nil {
				return ErrFrame
			}
			d.stage = "dnode"
			return nil
		}
		return d.list(row)
	case "dnode", "rows":
		if bytes.Equal(row, []byte("    Dnode slots:")) {
			if d.stage != "rows" || d.seen != d.result.Objects {
				return ErrFrame
			}
			d.stage = "used"
			return nil
		}
		return d.object(row)
	case "used", "max":
		label, want := []byte("\tTotal used:"), d.slots
		if d.stage == "max" {
			label, want = []byte("\tMax used:"), d.maxSlot
		}
		v, ok := bytes.CutPrefix(row, label)
		if !ok || num(bytes.TrimLeft(v, " "), 10) != want {
			return ErrFrame
		}
		if d.stage == "used" {
			d.result.Slots = want
			d.stage = "max"
		} else {
			d.result.MaxSlot = want
			d.stage = "percent"
		}
	case "percent":
		m := slotPercent.FindSubmatch(row)
		if m == nil || d.maxSlot == 0 {
			return ErrFrame
		}
		n, err := strconv.ParseFloat(string(m[1]), 64)
		if err != nil {
			return ErrFrame
		}
		d.result.EmptyPercent = n
		d.stage = "done"
	default:
		return ErrFrame
	}
	return nil
}

func (d *CensusDecoder) list(row []byte) error {
	c := &d.result
	if !d.zil && !d.remapMarker && c.Dead == nil && zilHeader.Match(row) {
		d.zil = true
		return nil
	}
	// The remap marker is unconditional even when -dd suppresses
	// the body of dump_blkptr_list. It is not a zero-byte list.
	if bytes.Equal(row, []byte("ds_remap_deadlist:")) && !d.remapMarker {
		d.remapMarker = true
		if d.Lists {
			if c.Dead == nil {
				return ErrFrame
			}
			d.stage = "remap"
		}
		return nil
	}
	if !d.Lists {
		return ErrFrame
	}
	var v List
	live := false
	if m := listLine.FindSubmatch(row); m != nil {
		live = string(m[1]) == "Livelist"
		v.Used = num(m[2], 10)
		comp, uncomp := num(m[3], 10), num(m[4], 10)
		if comp > math.MaxInt64 || uncomp > math.MaxInt64 {
			return ErrFrame
		}
		v.Compressed = &comp
		v.Uncompressed = &uncomp
		v.Entries = num(m[5], 10)
	} else if m := legacyLine.FindSubmatch(row); m != nil {
		v = List{Entries: num(m[1], 10), Used: num(m[2], 10), Legacy: true}
	} else {
		return ErrFrame
	}
	if v.Used > math.MaxInt64 || v.Entries > math.MaxInt64 {
		return ErrFrame
	}
	switch {
	case live:
		if c.Dead == nil || c.Live != nil || c.Remap != nil || d.stage == "remap" || strings.Contains(d.Target.Name, "@") {
			return ErrFrame
		}
		c.Live = &v
	case d.stage == "remap":
		c.Remap = &v
		d.stage = "lists"
	case c.Dead == nil:
		c.Dead = &v
	default:
		return ErrFrame
	}
	return nil
}

func (d *CensusDecoder) object(row []byte) error {
	row = bytes.TrimLeft(row, " ")
	negative := len(row) > 0 && row[0] == '-'
	if negative {
		row = row[1:]
	}
	m := objRow.FindSubmatch(row)
	if m == nil {
		return ErrFrame
	}
	id, disk, dn := num(m[1], 10), num(m[5], 10), num(m[6], 10)
	if disk > math.MaxInt64 || dn < 512 || dn > 16384 || dn%512 != 0 || id>>48 != 0 ||
		num(m[2], 10) > 32 || num(m[3], 10) > 1<<24 || num(m[4], 10) > 1<<24 || num(m[7], 10) > math.MaxInt64 {
		return ErrFrame
	}
	c := &d.result
	switch {
	case d.stage == "dnode":
		if negative || id != 0 || string(m[8]) != "DMU dnode" {
			return ErrFrame
		}
		c.Dnode = TypeUsage{1, disk}
		d.stage = "rows"
	case negative:
		if d.seen != 0 || id == 0 || id > 3 || int(id) <= d.accounts ||
			string(m[8]) != "ZFS user/group/project used" || c.Accounting.Disk > math.MaxInt64-disk {
			return ErrFrame
		}
		d.accounts = int(id)
		c.Accounting.Count++
		c.Accounting.Disk += disk
	default:
		if id <= d.maxSlot || d.seen >= c.Objects {
			return ErrFrame
		}
		i := slices.Index(objsetKinds, string(m[8]))
		if i < 0 {
			return ErrFrame
		}
		kind := objsetKinds[i]
		if kind == Volume && (!d.Target.Zvol || id != 1) || d.Target.Zvol && id == 1 && kind != Volume {
			return ErrFrame
		}
		v := c.Types[kind]
		if v.Disk > math.MaxInt64-disk {
			return ErrFrame
		}
		v.Count++
		v.Disk += disk
		c.Types[kind] = v
		d.slots += dn / 512
		d.maxSlot = id + dn/512 - 1
		d.seen++
	}
	return nil
}

func (d *CensusDecoder) Finish() (*Census, error) {
	if d.stage != "done" || !d.result.Valid(d.Target, d.Lists) {
		return nil, ErrFrame
	}
	return &d.result, nil
}

func (c *Census) Valid(t Target, lists bool) bool {
	if c == nil || c.Creation == 0 || c.Objects > MaxCensus || c.Dnode.Count != 1 || c.Accounting.Count > 3 ||
		c.Slots < c.Objects || c.Slots > 32*c.Objects || c.MaxSlot < c.Slots || c.MaxSlot == 0 || c.MaxSlot>>48 != 0 ||
		math.Abs(c.EmptyPercent-100*float64(c.MaxSlot-c.Slots)/float64(c.MaxSlot)) > 0.000001 || lists != (c.Dead != nil) {
		return false
	}
	if !lists && (c.Live != nil || c.Remap != nil) || c.Live != nil && (c.Live.Legacy || strings.Contains(t.Name, "@")) ||
		t.Zvol != (c.Types[Volume].Count == 1) || c.Types[Volume].Count > 1 {
		return false
	}
	if c.Dnode.Disk > math.MaxInt64 || c.Accounting.Disk > math.MaxInt64 || c.Referenced > math.MaxInt64 {
		return false
	}
	for _, l := range []*List{c.Live, c.Dead, c.Remap} {
		if l == nil {
			continue
		}
		if l.Used > math.MaxInt64 || l.Entries > math.MaxInt64 || l.Legacy != (l.Compressed == nil) || l.Legacy != (l.Uncompressed == nil) {
			return false
		}
		if !l.Legacy && (*l.Compressed > math.MaxInt64 || *l.Uncompressed > math.MaxInt64) {
			return false
		}
	}
	var n uint64
	for kind, v := range c.Types {
		if !slices.Contains(objsetKinds, kind) || v.Count == 0 || v.Count > MaxCensus || v.Disk > math.MaxInt64 {
			return false
		}
		n += v.Count
	}
	return n == c.Objects
}
