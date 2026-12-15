// Package block decodes explicit objset evidence. It never retains raw zdb text.
package block

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"math/bits"
	"regexp"
	"slices"
	"strconv"
)

const (
	File        = "ZFS plain file"
	Directory   = "ZFS directory"
	Volume      = "zvol object"
	MaxObjects  = 1024
	Batch       = 64
	MaxPointers = 250000
	MaxBytes    = 64 << 20
)

var ErrFrame = errors.New("ambiguous or changed object output (a name with a newline, or a live change); nothing saved; inspect a narrower subtree or rescan")
var ErrLimit = errors.New("inspector limit exceeded; incomplete read discarded")

type Object struct {
	ID, Levels, Indirect, Block, Disk, Span uint64
	Kind                                    string
}

// Stable size strata. Within each stratum, mix the entire object number
// before ranking it: neither traversal order nor directory sorting matters.
func rank(id uint64) uint64 {
	id ^= id >> 30
	id *= 0xbf58476d1ce4e5b9
	id ^= id >> 27
	id *= 0x94d049bb133111eb
	return id ^ (id >> 31)
}

func Sample(in []Object, limit int) []Object {
	if len(in) > limit {
		// Partition in place to bound working memory even for a large walk.
		slices.SortFunc(in, func(a, b Object) int {
			if c := cmp.Compare(bits.Len64(a.Span), bits.Len64(b.Span)); c != 0 {
				return c
			}
			return cmp.Compare(rank(a.ID), rank(b.ID))
		})
		var strata [65][]Object
		for i := 0; i < len(in); {
			k := bits.Len64(in[i].Span)
			j := i + 1
			for j < len(in) && bits.Len64(in[j].Span) == k {
				j++
			}
			strata[k] = in[i:j]
			i = j
		}
		out := make([]Object, 0, limit)
		for i := 0; len(out) < limit; i++ {
			for _, g := range strata {
				if i < len(g) && len(out) < limit {
					out = append(out, g[i])
				}
			}
		}
		in = out
	}
	slices.SortFunc(in, func(a, b Object) int { return cmp.Compare(a.ID, b.ID) })
	return in
}

type Table struct {
	Rows            []Object
	Eligible, Other int
	Creation, Count uint64
}

// The max offset (not volsize or dsize) bounds the L0 span. Round up at
// each indirect level. Conservative even on sparse files.
func (t Table) Estimate() (uint64, error) {
	var count uint64
	for _, o := range t.Rows {
		n := o.Span / o.Block
		for range o.Levels {
			if n > MaxPointers-count {
				return 0, errors.New("object span exceeds 250,000 pointers; select fewer objects")
			}
			count += n
			epb := o.Indirect / 128
			n = (n + epb - 1) / epb
		}
	}
	if count*384+uint64(len(t.Rows))*2048 > MaxBytes {
		return count, errors.New("estimated object output exceeds 64 MiB")
	}
	return count, nil
}

type Target struct {
	Build  string
	Name   string
	Objset uint64
	Zvol   bool
}

var datasetHeader = regexp.MustCompile(`^Dataset (.+) \[(ZPL|ZVOL)\], ID ([0-9]+), cr_txg ([0-9]+), ([0-9]+), ([0-9]+) objects$`)

func num(b []byte, base int) uint64 {
	n, e := strconv.ParseUint(string(b), base, 64)
	if e != nil {
		return ^uint64(0)
	}
	return n
}

func (t Target) header(line []byte) (uint64, uint64, error) {
	prefix, _, _ := bytes.Cut(line, []byte(", rootbp "))
	h, err := t.Count(prefix)
	return h.Creation, h.Objects, err
}

var columns = regexp.MustCompile(`^ +Object +lvl +iblk +dblk +dsize +dnsize +lsize +%full +type$`)
var objRow = regexp.MustCompile(`^ *([0-9]+) +([0-9]+) +([0-9]+) +([0-9]+) +([0-9]+) +([0-9]+) +([0-9]+) +[0-9]+\.[0-9]+ +([^()]+?)(?: \([KZ]=[^()]+\))*$`)

func decodeRow(line []byte) (Object, error) {
	m := objRow.FindSubmatch(line)
	if m == nil {
		return Object{}, ErrFrame
	}
	return objectFields(m, false)
}

func objectFields(m [][]byte, placement bool) (Object, error) {
	o := Object{ID: num(m[1], 10), Levels: num(m[2], 10), Indirect: num(m[3], 10), Block: num(m[4], 10), Disk: num(m[5], 10), Span: num(m[7], 10)}
	switch string(m[8]) {
	case File:
		o.Kind = File
	case Directory:
		o.Kind = Directory
	case Volume:
		o.Kind = Volume
	default:
		if !placement {
			return o, nil
		}
		if string(m[8]) == Dnode {
			o.Kind = Dnode
		} else if i := slices.Index(objsetKinds, string(m[8])); i >= 0 {
			o.Kind = objsetKinds[i]
		} else {
			return Object{}, ErrFrame
		}
	}
	if (o.ID == 0) != (o.Kind == Dnode) || o.ID>>48 != 0 || o.Levels < 1 || o.Levels > 32 ||
		o.Indirect < 512 || o.Indirect > 1<<24 || o.Block < 512 || o.Block > 1<<24 ||
		o.Span == 0 || o.Span>>63 != 0 || o.Span%o.Block != 0 || o.Disk>>63 != 0 {
		return Object{}, ErrFrame
	}
	return o, nil
}

type Catalog struct {
	Target Target
	Want   []uint64 // empty means the bounded -dd objset table
	Table
	headerSeen, tail, done bool
	last                   uint64
	seen                   int
}

func (c *Catalog) Line(row []byte) error {
	if len(row) == 0 {
		return nil
	}
	if c.Creation == 0 {
		var err error
		c.Creation, c.Count, err = c.Target.header(row)
		return err
	}
	if columns.Match(row) {
		if c.headerSeen || c.done {
			return ErrFrame
		}
		c.headerSeen = true
		return nil
	}
	if !c.headerSeen {
		return nil
	} // possible ZIL header before the object table
	if c.tail {
		if bytes.HasPrefix(row, []byte("\tPercent empty:")) {
			c.done = true
		}
		if row[0] != '\t' {
			return ErrFrame
		}
		return nil
	}
	if len(c.Want) == 0 {
		if bytes.Equal(row, []byte("    Dnode slots:")) {
			c.tail = true
			return nil
		}
		if bytes.HasPrefix(bytes.TrimSpace(row), []byte("-")) {
			return nil
		} // bookkeeping IDs
	}
	o, err := decodeRow(row)
	if err != nil {
		return err
	}
	if len(c.Want) > 0 {
		if c.seen >= len(c.Want) || o.ID != c.Want[c.seen] || o.Kind == "" {
			return ErrFrame
		}
	} else if c.seen == 0 && o.ID != 0 || c.seen > 0 && o.ID <= c.last {
		return ErrFrame
	}
	c.last = o.ID
	c.seen++
	if o.ID == 0 || o.Kind == "" {
		if o.ID != 0 {
			c.Other++
		}
		return nil
	}
	if c.Target.Zvol != (o.Kind == Volume) || c.Target.Zvol && o.ID != 1 {
		return ErrFrame
	}
	if len(c.Rows) >= 65536 {
		return fmt.Errorf("%w: over 65,536 payload objects; use Files", ErrLimit)
	}
	c.Rows = append(c.Rows, o)
	c.Eligible++
	return nil
}

func (c *Catalog) Finish() error {
	if c.Creation == 0 || !c.headerSeen || len(c.Want) > 0 && c.seen != len(c.Want) || len(c.Want) == 0 && (!c.done || c.seen < 1 || uint64(c.seen-1) != c.Count) {
		return ErrFrame
	}
	return nil
}
