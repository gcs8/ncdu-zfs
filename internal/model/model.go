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

// Nil means no usable numeric reading. The raw property still distinguishes
// an explicit dash from a property the command did not report.
func Number(s string) *int64 { return NumberInto(new(int64), s) }

// NumberInto and RatioInto let bulk parsers supply backing storage.
func NumberInto(dst *int64, s string) *int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return nil
	}
	*dst = n
	return dst
}

func (p Properties) Number(key string) *int64 { return Number(p[key].Value) }

func Ratio(s string) *float64 { return RatioInto(new(float64), s) }

func RatioInto(dst *float64, s string) *float64 {
	n, err := strconv.ParseFloat(strings.TrimSuffix(s, "x"), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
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

func (i *Inventory) Link(snaps []*Snapshot, marks []Bookmark) {
	for _, p := range i.Pools {
		p.Root = i.Datasets[p.Name]
	}
	byName := make(map[string]*Snapshot, len(snaps))
	for _, s := range snaps {
		byName[s.Name] = s
		name, _, _ := strings.Cut(s.Name, "@")
		if d := i.Datasets[name]; d != nil {
			d.Snapshots = append(d.Snapshots, s)
		}
	}
	for _, b := range marks {
		name, _, _ := strings.Cut(b.Name, "#")
		if d := i.Datasets[name]; d != nil {
			d.Bookmarks = append(d.Bookmarks, b)
		}
	}
	clones := cloneIndex{}
	for _, d := range i.Datasets {
		if parent := i.Datasets[path.Dir(d.Name)]; parent != nil && parent != d {
			parent.Children = append(parent.Children, d)
		}
		d.Origin = byName[d.Props["origin"].Value]
		if d.Origin != nil {
			clones.add(d.Origin, d.Name)
		}
		slices.SortStableFunc(d.Snapshots, func(a, b *Snapshot) int {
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
		})
	}
	for _, d := range i.Datasets {
		slices.SortFunc(d.Children, func(a, b *Dataset) int { return strings.Compare(a.Name, b.Name) })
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
