package block

import (
	"bytes"
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const MaxCensus = 65536
const MaxCensusLine = 4096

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
	zilHeader   = regexp.MustCompile(`^    ZIL header: claim_txg ([0-9]+), claim_blk_seq ([0-9]+), claim_lr_seq ([0-9]+) replay_seq ([0-9]+), flags 0x([0-9a-f]+)$`)
	listLine    = regexp.MustCompile(`^    (Deadlist|Livelist): ([0-9]+) \(([0-9]+)/([0-9]+) comp\), ([0-9]+) entries$`)
	legacyLine  = regexp.MustCompile(`^    old-format deadlist: object [0-9]+, ([0-9]+) blkptrs, (?:[0-9]+ freed, )?([0-9]+)$`)
	slotPercent = regexp.MustCompile(`^\tPercent empty: +([0-9]+\.[0-9]{6})$`)
)

// Known ZPL and ZVOL type labels, including the generic new-type names.
// Accept only these constants, never arbitrary printer suffixes.
var objsetKinds = append([]string{
	File, Directory, Volume, "zvol prop", "ZFS master node", "ZFS delete queue", "ZFS znode",
	"ZFS ACL", "ZFS V0 ACL", "ZFS SYSACL", "ZFS user/group/project quota", "ZFS user/group/project used",
	"FUID table", "FUID table size", "SA master node", "SA attr registration", "SA attr layouts", "System attributes",
	"other uint8[]", "other uint64[]", "other ZAP", "object directory", "object array", "packed nvlist", "packed nvlist size",
}, byteswapKinds...)

var byteswapKinds = []string{"uint8", "uint16", "uint32", "uint64", "zap", "dnode", "objset", "znode", "oldacl", "acl"}

type CensusDecoder struct {
	// Placement samples a single bounded -dd stream instead of pre-counting.
	Samples              *Samples
	Target               Target
	Expected             Header
	Lists                bool
	result               Census
	stage                string
	zil                  *censusZIL
	remapMarker          bool
	accounts             int
	seen, slots, maxSlot uint64
}

func (d *CensusDecoder) Line(row []byte) error {
	if len(row) == 0 {
		return nil
	}
	if len(row) > MaxCensusLine {
		return ErrLimit
	}
	switch d.stage {
	case "":
		h, err := d.Target.Count(row)
		if err != nil {
			return err
		}
		if d.Samples != nil {
			if h.Objects > maxPlacementObjects {
				return ErrLimit
			}
		} else if h.Objects > MaxCensus || h.Objects != d.Expected.Objects || h.Creation != d.Expected.Creation {
			return ErrFrame
		}
		d.result.Header = h
		d.result.Types = make(map[string]TypeUsage)
		d.stage = "lists"
	case "zil":
		return d.logRow(row)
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
	if d.zil == nil && !d.remapMarker && c.Dead == nil && zilHeader.Match(row) {
		d.zil, d.stage = new(censusZIL), "zil"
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
	if d.Samples != nil && !negative {
		o, err := objectFields(m, true)
		if err != nil {
			return err
		}
		d.Samples.observe(o)
	}
	c := &d.result
	switch {
	case d.stage == "dnode":
		if negative || id != 0 || string(m[8]) != Dnode {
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
	limit := uint64(MaxCensus)
	if d.Samples != nil {
		limit = maxPlacementObjects
	}
	if d.stage != "done" || !d.result.valid(d.Target, d.Lists, limit) {
		return nil, ErrFrame
	}
	return &d.result, nil
}

func (c *Census) Valid(t Target, lists bool) bool {
	return c.valid(t, lists, MaxCensus)
}

func (c *Census) valid(t Target, lists bool, limit uint64) bool {
	if c == nil || c.Creation == 0 || c.Objects > limit || c.Dnode.Count != 1 || c.Accounting.Count > 3 ||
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
		if !slices.Contains(objsetKinds, kind) || v.Count == 0 || v.Count > limit || v.Disk > math.MaxInt64 {
			return false
		}
		n += v.Count
	}
	return n == c.Objects
}

var ErrActiveZIL = errors.New("active ZIL can expose names or xattrs at -ddd; use o (-dd) for object counts, retry after a TXG sync, or inspect a snapshot")

// zdb_il.c: zil_rec_info in print_log_stats order. 2.1 ends at WRITE2.
var zilOps = [...]string{
	"Total", "TX_CREATE", "TX_MKDIR", "TX_MKXATTR", "TX_SYMLINK", "TX_REMOVE", "TX_RMDIR", "TX_LINK", "TX_RENAME",
	"TX_WRITE", "TX_TRUNCATE", "TX_SETATTR", "TX_ACL_V0", "TX_ACL_ACL", "TX_CREATE_ACL", "TX_CREATE_ATTR",
	"TX_CREATE_ACL_ATTR", "TX_MKDIR_ACL", "TX_MKDIR_ATTR", "TX_MKDIR_ACL_ATTR", "TX_WRITE2",
	"TX_SETSAXATTR", "TX_RENAME_EXCHANGE", "TX_RENAME_WHITEOUT", "TX_CLONE_RANGE",
}

const zilTime = `(?:Sun|Mon|Tue|Wed|Thu|Fri|Sat) (?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) (?: [1-9]|[12]\d|3[01]) (?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d \d{4}`

func zilLine(s string) *regexp.Regexp { return regexp.MustCompile(`^\t\t\t` + s + `$`) }

var (
	zilRecord  = regexp.MustCompile(`^\t\t(?:CI-)?(TX_[A-Z0-9_]+) +len +(\d{1,20}), txg (\d{1,20}), seq (\d{1,20})$`)
	zilStat    = regexp.MustCompile(`^\t\t(\w+) +(\d{1,20})$`)
	zilWrite   = `foid \d{1,20}, offset [\da-f]{1,16}, length [\da-f]{1,16}`
	zilACL     = zilLine(`foid \d{1,20}, aclcnt \d{1,20}`)
	zilMask    = zilLine(`foid \d{1,20}, mask 0x([\da-f]{1,16})`)
	zilClone   = zilLine(zilWrite + `, blksize [\da-f]{1,16}`)
	zilBP      = zilLine(`\[(\d{1,20})/(\d{1,20})\] (.+)`)
	zilBPs     = []*regexp.Regexp{zilBP}
	zilHole    = zilLine(`\[\d{1,20}/\d{1,20}\] HOLE \[L0 (?:unallocated|ZFS plain file)\] size=[\da-f]{1,16}L birth=\d{1,20}L`)
	zilData    = regexp.MustCompile(`\[L0 ZFS plain file\] (?:off|noparity|fletcher[24]|sha256|sha512|skein|edonr|blake3) [\w-]+ unencrypted `)
	zilSum     = regexp.MustCompile(`^[\da-f]{16}(:[\da-f]{16}){3}$`)
	zilDetails = map[string][]*regexp.Regexp{
		"TX_WRITE": {zilLine(zilWrite)}, "TX_WRITE2": {zilLine(zilWrite)},
		"TX_TRUNCATE": {zilLine(`foid \d{1,20}, offset 0x[\da-f]{1,16}, length 0x[\da-f]{1,16}`)},
		"TX_ACL_V0":   {zilACL}, "TX_ACL_ACL": {zilACL}, "TX_SETATTR": {zilMask}, "TX_CLONE_RANGE": {zilClone},
		// zil_prt_rec_create explicitly omits the name only for MKXATTR.
		"TX_MKXATTR": {zilLine(zilTime),
			zilLine(`doid \d{1,20}, foid \d{1,20}, slots \d{1,20}, mode [0-7]{1,22}`),
			zilLine(`uid \d{1,20}, gid \d{1,20}, gen \d{1,20}, rdev 0x[\da-f]{1,16}`)},
	}
	// Userland AT_* bits from include/sys/zfs_context.h, in printer order.
	zilAttrs = []struct {
		bit  uint64
		line *regexp.Regexp
	}{
		{2, zilLine(`AT_MODE  [0-7]{1,22}`)}, {4, zilLine(`AT_UID   \d{1,20}`)}, {8, zilLine(`AT_GID   \d{1,20}`)}, {128, zilLine(`AT_SIZE  \d{1,20}`)},
		{256, zilLine(`AT_ATIME \d{1,20}\.\d{9} ` + zilTime)}, {512, zilLine(`AT_MTIME \d{1,20}\.\d{9} ` + zilTime)},
	}
)

type censusZIL struct {
	counts    [len(zilOps)]uint64
	stat      int
	pending   []*regexp.Regexp
	first     bool
	bp, total uint64
}

// A header alone is normal. Otherwise require every count, including
// zeroes at -ddd, before allowing the first non-ZIL row through.
func (d *CensusDecoder) logRow(row []byte) error {
	done, err := d.zil.consume(row, d.Target, d.Lists)
	if err != nil || !done {
		return err
	}
	d.stage = "lists"
	return d.Line(row)
}

func logOps(build string) []string {
	ops := zilOps[:]
	if strings.HasPrefix(build, "zfs-2.1.") {
		ops = ops[:21] // through TX_WRITE2
	}
	return ops
}

// A non-ZIL row ends the section only after reconciling the printed
// histogram. The caller must still validate that row in its own grammar.
func (z *censusZIL) consume(row []byte, target Target, lists bool) (bool, error) {
	if len(z.pending) > 0 {
		return false, z.detail(row, target)
	}
	ops := logOps(target.Build)
	if m := zilRecord.FindSubmatch(row); m != nil && z.stat == 0 {
		op := string(m[1])
		// Unknown to this version is unknown output, not an active ZIL
		// that -dd would accept. Check before choosing the message.
		i := slices.Index(ops, op)
		if i < 1 {
			return false, ErrFrame
		}
		// Even an apparent encrypted marker could be a filename.
		if lists {
			z.pending, z.first = zilDetails[op], true
			if z.pending == nil {
				return false, ErrActiveZIL
			}
		}
		z.counts[0]++
		z.counts[i]++
		return false, nil
	}

	for !lists && z.stat < len(ops) && z.counts[z.stat] == 0 {
		z.stat++
	}
	if m := zilStat.FindSubmatch(row); m != nil {
		if z.counts[0] == 0 || z.stat >= len(ops) || string(m[1]) != ops[z.stat] || num(m[2], 10) != z.counts[z.stat] {
			return false, ErrFrame
		}
		z.stat++
		return false, nil
	}
	if z.counts[0] != 0 && z.stat != len(ops) {
		return false, ErrFrame
	}
	return true, nil
}

func (z *censusZIL) detail(row []byte, t Target) error {
	if z.first && string(row) == "\t\t\t(encrypted)" {
		z.pending = nil
		return nil
	}
	pattern := z.pending[0]
	m := pattern.FindSubmatch(row)
	if m == nil {
		return ErrFrame
	}
	z.first = false
	z.pending = slices.Clip(z.pending[1:])
	switch pattern {
	case zilMask:
		mask := num(m[1], 16)
		for _, a := range zilAttrs {
			if mask&a.bit != 0 {
				z.pending = append(z.pending, a.line)
			}
		}
	case zilClone:
		if strings.HasPrefix(t.Build, "zfs-2.2.") {
			z.pending = zilBPs
			z.bp = 0
		}
	case zilBP:
		return z.pointer(m, t)
	}
	return nil
}

// Only 2.2 prints clone BPs at -ddd. Validate the checksum suffix too:
// the block inspector normally discards it. No BP enters census data.
func (z *censusZIL) pointer(m [][]byte, t Target) error {
	n := num(m[2], 10)
	z.bp++
	if num(m[1], 10) != z.bp || n < z.bp || z.bp > 1 && n != z.total {
		return ErrFrame
	}
	z.total = n
	if z.bp < n {
		z.pending = zilBPs
	}
	if zilHole.Match(m[0]) {
		return nil
	}
	raw, sum, has := bytes.Cut(m[3], []byte(" cksum="))
	if bytes.Contains(raw, []byte("salt=")) || has != bytes.HasPrefix(raw, []byte("DVA[")) || has && (!zilData.Match(raw) || !zilSum.Match(sum)) {
		return ErrFrame
	}
	_, err := t.parseBP(raw, 0, File)
	return err
}
