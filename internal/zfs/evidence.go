package zfs

import (
	"bytes"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/sharing"
)

// Only typed, allowlisted fields survive a line. GUIDs are never parsed as
// signed byte counts. Device names and the original command are not cached.
type Evidence struct {
	Source    string `json:",omitempty"`
	At        time.Time
	Nodes     []DiskNode
	Labels    []Label
	Uber      []Uber
	Objects   []string
	Features  [3]map[string]uint64
	ConfigTXG uint64
	Allocator *Allocator      `json:",omitempty"`
	Sharing   *sharing.Report `json:",omitempty"`
	Logs      *block.Logs     `json:",omitempty"`
	logDetail runner.Inspection
	histogram runner.Inspection
}
type DiskNode struct {
	Kind, GUID                         string
	Depth                              int
	MetaslabShift                      uint64 `json:",omitempty"`
	ID, Ashift, Parity, ASize, Created uint64
	Removing                           bool
	DTL                                *uint64
}
type Label struct {
	Copies string
	TXG    uint64
	Bad    bool
}
type Uber struct {
	Slot                       int
	Copies                     string
	TXG, Timestamp, Checkpoint uint64
	Delay, Valid               *uint64
	Reflow                     *uint64
}

var errEvidence = errors.New("unexpected, incomplete or mismatched zdb evidence")
var labelHeader = regexp.MustCompile(`^LABEL ([0-3])( \(Bad label cksum\))?$`)
var reflowLine = regexp.MustCompile(`^	raidz_reflow state=([0-9]+) off=[0-9]+$`)
var slotHeader = regexp.MustCompile(`^    Uberblock\[([0-9]+)\]$`)
var auxiliaryKey = regexp.MustCompile(`^(spares|l2cache)\[[0-9]+\]:$`)
var childKey = regexp.MustCompile(`^children\[([0-9]+)\]:$`)

// Pin feature keys instead of copying arbitrary names from a ZAP. Unknown
// extensions require separate review, not a permissive key/value parser.
var knownFeatures = strings.Fields(`
com.datto:bookmark_v2 com.datto:encryption com.datto:resilver_defer
com.delphix:async_destroy com.delphix:bookmark_written com.delphix:bookmarks
com.delphix:device_removal com.delphix:embedded_data com.delphix:empty_bpobj
com.delphix:enabled_txg com.delphix:extensible_dataset com.delphix:head_errlog
com.delphix:hole_birth com.delphix:livelist com.delphix:log_spacemap
com.delphix:obsolete_counts com.delphix:redacted_datasets com.delphix:redaction_bookmarks
com.delphix:redaction_list_spill com.delphix:spacemap_histogram com.delphix:spacemap_v2
com.delphix:zpool_checkpoint com.fudosecurity:block_cloning com.joyent:filesystem_limits
com.joyent:multi_vdev_crash_dump com.klarasystems:fast_dedup com.klarasystems:large_microzap
com.klarasystems:vdev_zaps_v2 org.freebsd:zstd_compress org.illumos:edonr
org.illumos:lz4_compress org.illumos:sha512 org.illumos:skein
org.open-zfs:large_blocks org.openzfs:blake3 org.openzfs:device_rebuild
org.openzfs:draid org.openzfs:raidz_expansion org.openzfs:zilsaxattr
org.zfsonlinux:allocation_classes org.zfsonlinux:large_dnode org.zfsonlinux:longname
org.zfsonlinux:project_quota org.zfsonlinux:userobj_accounting`)

type decoder struct {
	q runner.Inspection
	Evidence
	seen         map[string]bool
	labelMask    int
	slots        [128]int
	label        int
	ub           *Uber
	cfg          *configSection
	mos          bool
	object       int
	remaining    int
	objectHeader bool
	slabs        *slabDecoder
}

func (d *decoder) line(raw []byte) error {
	if len(raw) == 0 {
		return nil
	}
	switch d.q.Flag {
	case "-m", "-mm", "-mmm":
		if d.slabs == nil {
			d.slabs = &slabDecoder{mode: d.q.Flag, budget: d.q.Budget()}
		}
		return d.slabs.line(raw)
	case "-dddd":
		return d.zap(raw)
	case "-u":
		if d.ub == nil {
			if !bytes.Equal(raw, []byte("Uberblock:")) {
				return errEvidence
			}
			d.startUber(-1)
			return nil
		}
		return d.uberField(raw)
	case "-C":
		if d.cfg == nil {
			if !bytes.Equal(raw, []byte("MOS Configuration:")) {
				return errEvidence
			}
			d.cfg = &configSection{indent: 8}
			return nil
		}
		return d.cfg.field(raw)
	case "-l", "-lu":
		return d.labelLine(raw)
	}
	return errEvidence
}

func (d *decoder) finish() error {
	switch d.q.Flag {
	case "-m", "-mm", "-mmm":
		if d.slabs == nil || !d.slabs.complete() {
			return errEvidence
		}
		d.Allocator = &d.slabs.result
	case "-C":
		if d.cfg == nil || !d.cfg.valid(d.q) {
			return errEvidence
		}
		d.Nodes = d.cfg.nodes
		d.ConfigTXG = d.cfg.txg
	case "-u":
		if err := d.endUber(""); err != nil {
			return err
		}
	case "-l", "-lu":
		if d.cfg != nil || d.ub != nil || d.labelMask != 15 || d.q.Flag == "-lu" && len(d.Uber) == 0 {
			return errEvidence
		}
	case "-dddd":
		for name := range d.Features[0] {
			if _, ok := d.Features[1][name]; ok {
				return errEvidence
			}
		}
		if d.objectHeader || d.object == 0 || d.object != len(d.Objects) || d.remaining != 0 || !d.mos {
			return errEvidence
		}
	default:
		return errEvidence
	}
	return nil
}

func (d *decoder) startUber(slot int) { d.ub = &Uber{Slot: slot}; d.seen = make(map[string]bool) }
func (d *decoder) endUber(copies string) error {
	b := d.ub
	if b == nil || b.TXG == 0 || b.Timestamp == 0 || b.Timestamp > 253402300799 ||
		!d.seen["magic"] || !d.seen["version"] || !d.seen["guid_sum"] || !d.seen["mmp_magic"] || !d.seen["checkpoint_txg"] {
		return errEvidence
	}
	b.Copies = copies
	d.Uber = append(d.Uber, *b)
	d.ub = nil
	return nil
}
func (d *decoder) uberField(raw []byte) error {
	// 2.3 also emits a root BP with physical addresses and checksums.
	if bytes.HasPrefix(raw, []byte("\tbp = ")) {
		return nil
	}
	if m := reflowLine.FindSubmatch(raw); m != nil {
		if !d.seen["checkpoint_txg"] || d.ub.Reflow != nil {
			return errEvidence
		}
		v, err := strconv.ParseUint(string(m[1]), 10, 32)
		if err != nil {
			return errEvidence
		}
		d.ub.Reflow = &v
		return nil
	}
	key, val, ok := bytes.Cut(raw, []byte(" = "))
	if !ok || len(key) == 0 || key[0] != '\t' {
		return errEvidence
	}
	k := string(key[1:])
	if d.seen[k] {
		return errEvidence
	}
	base := 10
	switch k {
	case "magic", "mmp_magic", "mmp_valid":
		base = 16
	case "timestamp":
		val, _, ok = bytes.Cut(val, []byte(" UTC = "))
		if !ok {
			return errEvidence
		}
	case "txg", "version", "guid_sum", "checkpoint_txg", "mmp_delay", "mmp_fail", "mmp_seq", "mmp_write":
	default:
		return errEvidence
	}
	d.seen[k] = true
	n, err := strconv.ParseUint(string(val), base, 64)
	if err != nil {
		return errEvidence
	}
	switch k {
	case "magic":
		if n != 0xbab10c {
			return errEvidence
		}
	case "version":
		if n != 5000 {
			return errEvidence
		}
	case "txg":
		d.ub.TXG = n
	case "timestamp":
		d.ub.Timestamp = n
	case "checkpoint_txg":
		d.ub.Checkpoint = n
	case "mmp_delay":
		d.ub.Delay = &n
	case "mmp_valid":
		d.ub.Valid = &n
	}
	return nil
}

func (d *decoder) labelLine(raw []byte) error {
	if bytes.Equal(raw, []byte("------------------------------------")) {
		return nil
	}
	if m := labelHeader.FindSubmatch(raw); m != nil {
		if d.ub != nil || d.cfg != nil {
			return errEvidence
		}
		d.label = int(m[1][0] - '0')
		d.cfg = &configSection{indent: 4, bad: len(m[2]) != 0}
		return nil
	}
	if m := slotHeader.FindSubmatch(raw); m != nil {
		if d.q.Flag != "-lu" || d.ub != nil || d.labelMask == 0 {
			return errEvidence
		}
		// A duplicate config can be suppressed even when a new UB is printed.
		if d.cfg != nil {
			if len(d.cfg.nodes) > 0 || d.labelMask&(1<<d.label) == 0 || d.cfg.bad {
				return errEvidence
			}
			d.cfg = nil
		}
		slot, err := strconv.Atoi(string(m[1]))
		if err != nil || slot >= 128 {
			return errEvidence
		}
		d.startUber(slot)
		return nil
	}
	if list, ok := bytes.CutPrefix(bytes.TrimLeft(raw, " "), []byte("labels = ")); ok {
		copies := strings.Fields(string(list))
		mask := 0
		for _, v := range copies {
			if len(v) != 1 || v[0] < '0' || v[0] > '3' {
				return errEvidence
			}
			bit := 1 << (v[0] - '0')
			if bit <= mask {
				return errEvidence
			}
			mask |= bit
		}
		if mask == 0 || mask&(1<<d.label) == 0 || copies[0] != strconv.Itoa(d.label) {
			return errEvidence
		}
		names := strings.Join(copies, ",")
		if d.ub != nil {
			if d.slots[d.ub.Slot]&mask != 0 {
				return errEvidence
			}
			d.slots[d.ub.Slot] |= mask
			return d.endUber(names)
		}
		if d.cfg == nil || d.labelMask&mask != 0 || !d.cfg.valid(d.q) {
			return errEvidence
		}
		d.labelMask |= mask
		d.Labels = append(d.Labels, Label{names, d.cfg.txg, d.cfg.bad})
		d.cfg = nil
		return nil
	}
	if d.ub != nil {
		return d.uberField(raw)
	}
	if d.cfg == nil {
		return errEvidence
	}
	return d.cfg.field(raw)
}

// An nvlist is a stack of explicitly indexed children. Ignore unrelated
// nested lists (e.g. paths, spare and L2ARC sections), never flatten them.
type configSection struct {
	indent                int
	skipAux               bool
	name, pool, leaf, top string
	txg, count            uint64
	bad, tree, version    bool
	nodes                 []DiskNode
	keys                  map[string]bool
}

func (c *configSection) field(raw []byte) error {
	text := bytes.TrimLeft(raw, " ")
	spaces := len(raw) - len(text)
	if spaces < c.indent || spaces%4 != 0 || len(text) == 0 || text[0] == '\t' {
		return errEvidence
	}
	depth := (spaces - c.indent) / 4
	// Upstream keeps auxiliaries in separate MOS objects. If a producer
	// includes the live tree's auxiliary arrays, skip only those subtrees,
	// never their siblings or the displayed children[i] records.
	if c.skipAux && depth > 1 {
		return nil
	}
	c.skipAux = c.tree && depth == 1 && auxiliaryKey.Match(text)
	if c.skipAux {
		return nil
	}
	if depth == 0 {
		c.tree = bytes.Equal(text, []byte("vdev_tree:"))
		if c.tree {
			if len(c.nodes) != 0 {
				return errEvidence
			}
			c.nodes = append(c.nodes, DiskNode{})
			c.keys = map[string]bool{}
			return nil
		}
		k, v, _ := bytes.Cut(text, []byte(": "))
		switch string(k) {
		case "version":
			if c.version || string(v) != "5000" {
				return errEvidence
			}
			c.version = true
		case "name":
			if c.name != "" {
				return errEvidence
			}
			c.name = string(v)
		case "pool_guid":
			if c.pool != "" {
				return errEvidence
			}
			c.pool = string(v)
		case "guid":
			if c.leaf != "" {
				return errEvidence
			}
			c.leaf = string(v)
		case "top_guid":
			if c.top != "" {
				return errEvidence
			}
			c.top = string(v)
		case "txg", "vdev_children":
			n, err := strconv.ParseUint(string(v), 10, 64)
			if err != nil || n == 0 {
				return errEvidence
			}
			if string(k) == "txg" {
				if c.txg != 0 {
					return errEvidence
				}
				c.txg = n
			} else {
				if c.count != 0 {
					return errEvidence
				}
				c.count = n
			}
		}
		return nil
	}
	if !c.tree {
		return nil
	}
	node := &c.nodes[len(c.nodes)-1]
	if m := childKey.FindSubmatch(text); m != nil {
		if depth > node.Depth+1 || !c.keys["id"] || node.Kind == "" || node.GUID == "" || len(c.nodes) >= 4096 {
			return errEvidence
		}
		id, err := strconv.ParseUint(string(m[1]), 10, 32)
		if err != nil {
			return errEvidence
		}
		c.nodes = append(c.nodes, DiskNode{Depth: depth, ID: id})
		c.keys = map[string]bool{}
		return nil
	}
	key, val, _ := bytes.Cut(text, []byte(": "))
	k := string(key)
	switch k {
	case "id", "guid", "type", "ashift", "asize", "create_txg", "nparity", "removing", "DTL", "metaslab_shift":
	default:
		return nil
	}
	if depth != node.Depth+1 || c.keys[k] {
		return errEvidence
	}
	c.keys[k] = true
	if k == "type" {
		switch string(val) {
		case "'root'", "'mirror'", "'disk'", "'file'", "'raidz'", "'draid'", "'indirect'", "'hole'", "'replacing'", "'spare'", "'dspare'":
			node.Kind = string(val[1 : len(val)-1])
			return nil
		}
		return errEvidence
	}
	n, err := strconv.ParseUint(string(val), 10, 64)
	if err != nil {
		return errEvidence
	}
	switch k {
	case "id":
		if node.Depth > 0 && node.ID != n {
			return errEvidence
		}
		node.ID = n
	case "guid":
		node.GUID = string(val)
	case "ashift":
		// The MOS root's direct children include non-allocating slots.
		if n == 0 && node.Depth == 1 && c.nodes[0].Kind == "root" && (node.Kind == "hole" || node.Kind == "indirect") {
			return nil
		}
		if n < 9 || n > 20 {
			return errEvidence
		}
		node.Ashift = n
	case "metaslab_shift":
		if n > 63 {
			return errEvidence
		}
		node.MetaslabShift = n
	case "asize":
		node.ASize = n
	case "nparity":
		node.Parity = n
	case "create_txg":
		node.Created = n
	case "removing":
		if n > 1 {
			return errEvidence
		}
		node.Removing = n != 0
	case "DTL":
		node.DTL = &n
	}
	return nil
}
func (c *configSection) valid(q runner.Inspection) bool {
	if !c.version || c.name != "'"+q.Pool+"'" || c.pool != q.GUID || c.txg == 0 ||
		c.count == 0 || len(c.nodes) == 0 || !c.keys["id"] {
		return false
	}
	var tops uint64
	found := false
	seen := map[string]bool{}
	var next [32]uint64
	for i, n := range c.nodes {
		hasChildren := i+1 < len(c.nodes) && c.nodes[i+1].Depth > n.Depth
		switch n.Kind {
		case "root", "raidz", "draid", "mirror", "replacing", "spare":
			if !hasChildren {
				return false
			}
		default:
			if hasChildren {
				return false
			}
		}
		if n.Kind == "root" && i > 0 {
			return false
		}
		if n.Depth < 0 || n.Depth >= len(next) || seen[n.GUID] && n.Kind != "hole" {
			return false
		}
		seen[n.GUID] = true
		if n.Depth > 0 {
			if next[n.Depth] != n.ID {
				return false
			}
			next[n.Depth]++
		}
		clear(next[n.Depth+1:])
		if n.Kind == "" || n.GUID == "" {
			return false
		}
		if n.Depth == 1 {
			tops++
		}
		if n.GUID == q.Leaf.GUID && n.Kind == "disk" {
			found = true
		}
	}
	root := c.nodes[0]
	if q.Flag == "-C" {
		return root.Kind == "root" && root.GUID == q.GUID && tops == c.count
	}
	return c.top == root.GUID && c.leaf == q.Leaf.GUID && found
}

var zapSize = regexp.MustCompile(`^\tmicrozap: [0-9]+ bytes, ([0-9]+) entries$`)

func (d *decoder) zap(raw []byte) error {
	if !d.mos {
		if !bytes.HasPrefix(raw, []byte("Dataset mos [META], ID 0, cr_txg ")) {
			return errEvidence
		}
		d.mos = true
		return nil
	}
	if bytes.HasPrefix(raw, []byte("    Object ")) {
		if d.objectHeader || d.remaining != 0 || d.object >= len(d.Objects) {
			return errEvidence
		}
		d.objectHeader = true
		return nil
	}
	if d.objectHeader {
		fields := bytes.Fields(raw)
		if len(fields) < 9 || string(fields[0]) != d.Objects[d.object] {
			return errEvidence
		}
		if d.Objects[0] == "1" {
			if !bytes.HasSuffix(raw, []byte("  object directory")) {
				return errEvidence
			}
		} else {
			if len(fields) != 9 || string(fields[8]) != "zap" {
				return errEvidence
			}
			d.Features[d.object] = map[string]uint64{}
			d.remaining = -1
		}
		d.objectHeader = false
		d.object++
		return nil
	}
	if d.object == 0 || raw[0] != '\t' {
		return errEvidence
	}
	if d.Objects[0] == "1" {
		return nil
	} // runner extracts only the three MOS keys
	if m := zapSize.FindSubmatch(raw); m != nil {
		n, err := strconv.Atoi(string(m[1]))
		if err != nil || n > 4096 || d.remaining != -1 {
			return errEvidence
		}
		d.remaining = n
		return nil
	}
	if !bytes.HasPrefix(raw, []byte("\t\t")) {
		if bytes.HasPrefix(raw, []byte("\tdnode ")) {
			return nil
		}
		return errEvidence
	}
	key, v, ok := bytes.Cut(raw[2:], []byte(" = "))
	if !ok || d.remaining <= 0 || len(key) > 256 || !slices.Contains(knownFeatures, string(key)) {
		return errEvidence
	}
	value, err := strconv.ParseUint(string(v), 10, 64)
	if err != nil {
		return errEvidence
	}
	entries := d.Features[d.object-1]
	if _, ok := entries[string(key)]; ok {
		return errEvidence
	}
	entries[string(key)] = value
	d.remaining--
	return nil
}
