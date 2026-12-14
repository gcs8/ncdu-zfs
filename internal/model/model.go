// Package model joins independent ZFS listings by their raw names.
package model

import (
	"cmp"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Inventory struct {
	Version    string
	Pools      []*Pool
	Datasets   map[string]*Dataset
	ARC        map[string]int64
	ARCFreeBSD bool // actual successful inventory endpoint, not the client OS
	Warnings   []string
}

type Property struct{ Value, Source string }

type Properties map[string]Property

// IsUserProperty excludes feature GUIDs, which can also contain a colon.
func IsUserProperty(key string) bool {
	return strings.Contains(key, ":") && !strings.Contains(key, "@")
}

// Nil means no usable numeric reading. The raw property still distinguishes
// an explicit dash from a property the command did not report.
func Number(s string) *int64 { return NumberInto(new(int64), s) }

type bytesOrString interface{ ~string | ~[]byte }

func parseNumber[T bytesOrString](s T) (int64, bool) {
	if len(s) == 0 {
		return 0, false
	}
	if len(s) <= 18 {
		var n int64
		for i := 0; i < len(s); i++ {
			d := s[i] - '0'
			if d > 9 {
				if i == 0 && len(s) > 1 && (s[0] == '+' || s[0] == '-') {
					v, err := strconv.ParseInt(string(s), 10, 64)
					if err != nil || v < 0 {
						return 0, false
					}
					return v, true
				}
				return 0, false
			}
			n = n*10 + int64(d)
		}
		return n, true
	}
	v, err := strconv.ParseInt(string(s), 10, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

// ParseNumber parses a nonnegative base-10 int64 without heap allocation.
func ParseNumber(s string) (int64, bool) { return parseNumber(s) }

// ParseNumberBytes parses a nonnegative base-10 int64 from raw bytes without allocation.
func ParseNumberBytes(b []byte) (int64, bool) { return parseNumber(b) }

// NumberInto and RatioInto let bulk parsers supply backing storage.
func NumberInto(dst *int64, s string) *int64 {
	n, ok := parseNumber(s)
	if !ok {
		return nil
	}
	*dst = n
	return dst
}

// NumberIntoBytes parses raw decimal bytes into dst without copying to string.
func NumberIntoBytes(dst *int64, b []byte) *int64 {
	n, ok := parseNumber(b)
	if !ok {
		return nil
	}
	*dst = n
	return dst
}

func (p Properties) Number(key string) *int64 { return Number(p[key].Value) }

func Ratio(s string) *float64 { return RatioInto(new(float64), s) }

var pow10 = [...]float64{1, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6}

// parseRatio parses a nonnegative ratio (with optional trailing "x").
// For <=15 digits and <=6 fractional digits both operands are exact in IEEE-754
// float64, so a single division yields the exact same rounding as ParseFloat.
func parseRatio[T bytesOrString](b T) (float64, bool) {
	if len(b) > 0 && b[len(b)-1] == 'x' {
		b = b[:len(b)-1]
	}
	if len(b) == 0 {
		return 0, false
	}
	var mant uint64
	digits, frac := 0, -1
	fast := true
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c >= '0' && c <= '9' {
			digits++
			if digits > 15 {
				fast = false
				break
			}
			mant = mant*10 + uint64(c-'0')
			if frac >= 0 {
				frac++
				if frac > 6 {
					fast = false
					break
				}
			}
		} else if c == '.' && frac < 0 {
			frac = 0
		} else {
			fast = false
			break
		}
	}
	if fast && digits > 0 {
		if frac <= 0 {
			return float64(mant), true
		}
		return float64(mant) / pow10[frac], true
	}
	n, err := strconv.ParseFloat(string(b), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
		return 0, false
	}
	return n, true
}

func ParseRatioBytes(b []byte) (float64, bool) { return parseRatio(b) }

func RatioInto(dst *float64, s string) *float64 {
	n, ok := parseRatio(s)
	if !ok {
		return nil
	}
	*dst = n
	return dst
}

// RatioIntoBytes parses raw ratio bytes into dst without copying to string.
func RatioIntoBytes(dst *float64, b []byte) *float64 {
	n, ok := parseRatio(b)
	if !ok {
		return nil
	}
	*dst = n
	return dst
}

type Pool struct {
	Name, GUID, Health                                                     string
	Size, Allocated, Free, Checkpoint, ExpandSize, Fragmentation, Capacity *int64
	DedupRatio                                                             *float64
	Props                                                                  Properties
	Vdevs                                                                  []*Vdev
	Root                                                                   *Dataset
}

// UserProperties returns locally set keys, not feature GUIDs or the
// placeholders zpool emits for keys set only on another pool.
func (p *Pool) UserProperties() Properties {
	var props Properties
	for k, v := range p.Props {
		if IsUserProperty(k) && v.Source == "local" {
			if props == nil {
				props = make(Properties)
			}
			props[k] = v
		}
	}
	return props
}

type Vdev struct {
	Name, Class, Health   string
	Size, Allocated, Free *int64
	Children              []*Vdev
}

// AuxiliaryClass returns the canonical class for devices that do not
// contribute to pool allocation, even when L2ARC reports a numeric ALLOC.
func (v *Vdev) AuxiliaryClass() string {
	switch v.Class {
	case "spare", "spares":
		return "spare"
	case "cache":
		return "cache"
	}
	return ""
}

type ClassSpace struct {
	Allocated *int64 `json:"allocated"`
	Size      *int64 `json:"size"`
}

// ClassSpaceByName sums top-level vdevs only. Unknown contributions
// propagate independently for allocation and size.
func ClassSpaceByName(vdevs []*Vdev) map[string]ClassSpace {
	add := func(sum, n *int64) *int64 {
		if sum == nil || n == nil || *n > math.MaxInt64-*sum {
			return nil
		}
		return new(*sum + *n)
	}
	classes := make(map[string]ClassSpace)
	for _, v := range vdevs {
		if v.AuxiliaryClass() != "" || strings.HasPrefix(v.Name, "indirect-") && v.Allocated == nil {
			continue
		}
		c, ok := classes[v.Class]
		if !ok {
			c = ClassSpace{new(int64), new(int64)}
		}
		classes[v.Class] = ClassSpace{add(c.Allocated, v.Allocated), add(c.Size, v.Size)}
	}
	return classes
}

type Dataset struct {
	Name, Type    string
	Props         Properties
	Children      []*Dataset
	Snapshots     []*Snapshot
	Bookmarks     []Bookmark
	Origin        *Snapshot
	SummaryOrigin string // T0 summary origin preserved across lazy `zfs get all` merges
	TextWithheld  bool   // text rows could not be separated safely
	PartialProps  bool   // only the TUI summary property subset was loaded
	SnapsPending  bool   // snapshots deferred for on-demand dataset load
}

// OriginProp returns the dataset's origin property value, falling back to the
// T0 summary value when a lazy `zfs get all` merge omits absent keys.
func (d *Dataset) OriginProp() string {
	if v := d.Props["origin"].Value; v != "" {
		return v
	}
	return d.SummaryOrigin
}

type Bookmark struct {
	Name, GUID          string
	CreateTXG, Creation *int64
}

type Snapshot struct {
	Bookmark
	Used, Referenced, Written, LogicalReferenced, UserRefs *int64
	CompressRatio                                          *float64
	Clones                                                 []string
	DeferDestroy                                           *bool
}

func (s *Snapshot) ShortName() string { _, name, _ := strings.Cut(s.Name, "@"); return name }

func (s *Snapshot) DisplayName() string {
	name := s.ShortName()
	if strings.HasPrefix(name, "tvolsnap-") {
		_, stamp, _ := strings.Cut(name, "_GMT")
		if t, err := time.Parse("20060102_150405", stamp); err == nil {
			return t.Format(time.RFC3339)
		}
	}
	return name
}

func (d *Dataset) DisplayName() string {
	keys := []string{"quantastor:sharename"}
	if d.Type == "volume" {
		keys[0] = "quantastor:volname"
	}
	if !strings.Contains(d.Name, "/") {
		keys = append(keys, "quantastor:name")
	}
	for _, k := range keys {
		prop := d.Props[k]
		if k != "quantastor:name" && strings.HasPrefix(prop.Source, "inherited") {
			continue
		}
		if v := strings.TrimSpace(prop.Value); v != "" && v != "-" {
			return v
		}
	}
	return path.Base(d.Name)
}

// Index large clone lists once. Avoid building a set for one or two clones.
type cloneIndex map[*Snapshot]map[string]bool

func (idx cloneIndex) add(s *Snapshot, name string) {
	if len(s.Clones) < 16 {
		if !slices.Contains(s.Clones, name) {
			s.Clones = append(s.Clones, name)
		}
		return
	}
	set := idx[s]
	if set == nil {
		set = make(map[string]bool, len(s.Clones))
		for _, clone := range s.Clones {
			set[clone] = true
		}
		idx[s] = set
	}
	if !set[name] {
		s.Clones = append(s.Clones, name)
		set[name] = true
	}
}

func parentName(name string) string {
	if strings.HasSuffix(name, "/") || strings.Contains(name, "//") {
		return path.Dir(name)
	}
	if idx := strings.LastIndexByte(name, '/'); idx > 0 {
		return name[:idx]
	}
	return ""
}

func compareSnapTXG(a, b *Snapshot) int {
	if a.CreateTXG == nil && b.CreateTXG == nil {
		return 0
	}
	if a.CreateTXG == nil {
		return 1
	}
	if b.CreateTXG == nil {
		return -1
	}
	return cmp.Compare(*a.CreateTXG, *b.CreateTXG)
}

func snapsSorted(snaps []*Snapshot) bool {
	for i := 1; i < len(snaps); i++ {
		if compareSnapTXG(snaps[i-1], snaps[i]) > 0 {
			return false
		}
	}
	return true
}

func (i *Inventory) Link(snaps []*Snapshot, marks []Bookmark) {
	for _, p := range i.Pools {
		p.Root = i.Datasets[p.Name]
	}
	hasOrigins := false
	for _, d := range i.Datasets {
		if orig := d.Props["origin"].Value; orig != "" && orig != "-" {
			hasOrigins = true
			break
		}
	}
	var byName map[string]*Snapshot
	if hasOrigins && len(snaps) > 0 {
		byName = make(map[string]*Snapshot, len(snaps))
	}
	// Group consecutive snapshots for the same dataset in one backing slice
	// to avoid per-dataset slice growth allocations.
	if len(snaps) > 0 {
		buf := make([]*Snapshot, 0, len(snaps))
		var cur *Dataset
		var curName string
		start := 0
		flushRun := func() {
			if cur == nil || start == len(buf) {
				return
			}
			if len(cur.Snapshots) == 0 {
				cur.Snapshots = buf[start:len(buf):len(buf)]
			} else {
				cur.Snapshots = append(cur.Snapshots, buf[start:]...)
			}
		}
		for _, s := range snaps {
			if byName != nil {
				byName[s.Name] = s
			}
			name, _, _ := strings.Cut(s.Name, "@")
			if name != curName {
				flushRun()
				curName = name
				cur = i.Datasets[name]
				start = len(buf)
			}
			if cur != nil {
				buf = append(buf, s)
			}
		}
		flushRun()
	}
	for _, b := range marks {
		name, _, _ := strings.Cut(b.Name, "#")
		if d := i.Datasets[name]; d != nil {
			d.Bookmarks = append(d.Bookmarks, b)
		}
	}
	// Pre-count children per parent so child slices share one backing array.
	childCount := make(map[*Dataset]int)
	totalChildren := 0
	for _, d := range i.Datasets {
		if pname := parentName(d.Name); pname != "" {
			if parent := i.Datasets[pname]; parent != nil && parent != d {
				childCount[parent]++
				totalChildren++
			}
		}
	}
	if totalChildren > 0 {
		childBuf := make([]*Dataset, totalChildren)
		offset := 0
		for parent, n := range childCount {
			parent.Children = childBuf[offset : offset : offset+n]
			offset += n
		}
	}
	clones := cloneIndex{}
	for _, d := range i.Datasets {
		if pname := parentName(d.Name); pname != "" {
			if parent := i.Datasets[pname]; parent != nil && parent != d {
				parent.Children = append(parent.Children, d)
			}
		}
		if byName != nil {
			if orig := d.Props["origin"].Value; orig != "" && orig != "-" {
				d.Origin = byName[orig]
				if d.Origin != nil {
					clones.add(d.Origin, d.Name)
				}
			}
		}
		if len(d.Snapshots) > 1 && !snapsSorted(d.Snapshots) {
			slices.SortStableFunc(d.Snapshots, compareSnapTXG)
		}
	}
	for _, d := range i.Datasets {
		if len(d.Children) > 1 {
			slices.SortFunc(d.Children, func(a, b *Dataset) int { return strings.Compare(a.Name, b.Name) })
		}
	}
}

func (i *Inventory) OriginChain(d *Dataset) []*Snapshot {
	var chain []*Snapshot
	seen := map[*Dataset]bool{}
	for d != nil && d.Origin != nil && !seen[d] {
		seen[d] = true
		chain = append(chain, d.Origin)
		name, _, _ := strings.Cut(d.Origin.Name, "@")
		d = i.Datasets[name]
	}
	return chain
}

// Top maintains up to 10 items ordered by descending bytes, then ascending name.
type Ranked[T any] struct {
	Item  T
	Name  string
	Bytes int64
}

type Top[T any] []Ranked[T]

func (rows Top[T]) Add(item T, name string, n *int64) Top[T] {
	value := int64(-1)
	if n != nil {
		value = *n
	}
	return rows.AddValue(item, name, value)
}

func (rows Top[T]) AddValue(item T, name string, value int64) Top[T] {
	pos := len(rows)
	for pos > 0 && !(rows[pos-1].Bytes > value || rows[pos-1].Bytes == value && rows[pos-1].Name <= name) {
		pos--
	}
	if pos == 10 {
		return rows
	}
	return slices.Insert(rows[:min(len(rows), 9)], pos, Ranked[T]{item, name, value})
}
