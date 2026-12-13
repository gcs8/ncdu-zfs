package scan

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Tree struct {
	Plan
	Root          *Node
	Files, Inodes int
	Incomplete    bool
	ErrorCount    int
	StderrSample  string
	Histogram     map[int64]int // upper inclusive apparent size, unique regular files
	Completed     time.Time
	Duration      time.Duration
}

type Node struct {
	Name                         string
	Device, Inode, Changed, Size uint64
	Regular                      bool
	Apparent, Allocated          int64
	Items                        int // all descendants, including additional hard links
	Dir, Duplicate               bool
	Children                     []*Node
}

func (n *Node) Sort(apparent bool) {
	slices.SortFunc(n.Children, func(a, b *Node) int {
		order := cmp.Compare(b.Allocated, a.Allocated)
		if apparent {
			order = cmp.Compare(b.Apparent, a.Apparent)
		}
		if order == 0 {
			return strings.Compare(a.Name, b.Name)
		}
		return order
	})
}

// Both producers walk parents before children. Keep only the current path
// stack, not the full path of every file or a map of all inodes.
type frame struct {
	name string
	node *Node
}
type builder struct {
	*Tree
	device uint64
	links  map[uint64]bool
	stack  []frame
}

func (b *builder) pop() error {
	n := len(b.stack) - 1
	child := b.stack[n].node
	b.stack = b.stack[:n]
	if n > 0 {
		return add(b.stack[n-1].node, child)
	}
	return nil
}

func add(parent, child *Node) error {
	if child.Apparent > math.MaxInt64-parent.Apparent || child.Allocated > math.MaxInt64-parent.Allocated {
		return errors.New("size overflow")
	}
	parent.Apparent += child.Apparent
	parent.Allocated += child.Allocated
	parent.Items += 1 + child.Items
	return nil
}

func (b *builder) entry(meta, name string) error {
	f := strings.Split(meta, " ")
	if len(f) != 7 {
		return errors.New("malformed stat record")
	}
	var nums [7]uint64
	for i, s := range f {
		if i == 3 {
			continue
		}
		if i == 6 && b.OS == "Linux" {
			s, _, _ = strings.Cut(s, ".")
		}
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return fmt.Errorf("stat field %d: %w", i, err)
		}
		nums[i] = n
	}
	dev, ino, links, size, blocks := nums[0], nums[1], nums[2], nums[4], nums[5]
	if size > math.MaxInt64 || blocks > math.MaxInt64/512 || links == 0 {
		return errors.New("invalid stat counts")
	}
	dir, regular := f[3] == "d", f[3] == "f"
	if b.OS == "FreeBSD" {
		mode, err := strconv.ParseUint(f[3], 8, 16)
		if err != nil {
			return err
		}
		dir, regular = mode&0170000 == 0040000, mode&0170000 == 0100000
	} else if len(f[3]) != 1 || !strings.Contains("dfbclpsD", f[3]) {
		return errors.New("invalid file type")
	}
	if b.Root == nil {
		if name != b.Mount || !dir {
			return errors.New("scan root is not the expected directory")
		}
		b.device = dev
	} else {
		// -xdev reports a child mount but does not descend.
		if dev != b.device {
			return nil
		}
		parent := path.Dir(name)
		for len(b.stack) > 0 && b.stack[len(b.stack)-1].name != parent {
			if err := b.pop(); err != nil {
				return err
			}
		}
		if len(b.stack) == 0 || path.Clean(name) != name || parent == b.Mount && path.Base(name) == ".zfs" {
			return errors.New("unexpected walk path or order")
		}
	}
	base := path.Base(name)
	if len(base) > 255 {
		return errors.New("oversized ZFS file name")
	}
	node := &Node{Name: strings.Clone(base), Dir: dir, Regular: regular, Apparent: int64(size), Allocated: int64(blocks * 512), Device: dev, Inode: ino, Changed: nums[6], Size: size}
	if !dir && links > 1 {
		node.Duplicate = b.links[ino]
		b.links[ino] = true
	}
	if node.Duplicate {
		node.Apparent = 0
		node.Allocated = 0
	} else {
		b.Inodes++
		if regular {
			b.Files++
			var upper int64
			if size > 0 {
				upper = 1 << bits.Len64(size-1)
				if upper < 0 {
					upper = math.MaxInt64
				}
			}
			b.Histogram[upper]++
		}
	}
	if b.Root == nil {
		b.Root = node
	} else {
		parent := b.stack[len(b.stack)-1].node
		parent.Children = append(parent.Children, node)
		if !dir {
			return add(parent, node)
		}
	}
	b.stack = append(b.stack, frame{name, node})
	return nil
}

func (p Plan) parse(ctx context.Context, src io.Reader, limit int) (*Tree, error) {
	b := builder{Tree: &Tree{Plan: p, Histogram: make(map[int64]int)}, links: make(map[uint64]bool)}
	rd := bufio.NewReaderSize(src, 64<<10)
	read := func(delim byte) (string, error) {
		line, err := rd.ReadSlice(delim)
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		if err != nil {
			return "", err
		}
		return string(line[:len(line)-1]), nil
	}
	var batch []string
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if _, err := rd.Peek(1); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		if limit == 0 {
			return nil, ErrLimit
		}
		if p.OS == "FreeBSD" && len(batch) == 0 {
			count, err := read('\n')
			if err != nil {
				return nil, err
			}
			n, err := strconv.Atoi(count)
			if err != nil || n <= 0 || n > 65536 {
				return nil, errors.New("invalid stat batch")
			}
			if n > limit {
				return nil, ErrLimit
			}
			batch = make([]string, n)
			for i := range batch {
				row, err := read('\n')
				if err != nil {
					return nil, err
				}
				if len(row) > 160 {
					return nil, errors.New("oversized stat row")
				}
				batch[i] = row
			}
		}
		name, err := read(0)
		if err != nil {
			return nil, err
		}
		var meta string
		if p.OS == "FreeBSD" {
			meta, batch = batch[0], batch[1:]
		} else {
			record := name
			for range 7 {
				_, rest, ok := strings.Cut(name, " ")
				if !ok {
					return nil, errors.New("short find record")
				}
				name = rest
			}
			meta = record[:len(record)-len(name)-1]
		}
		if err = b.entry(meta, name); err != nil {
			return nil, err
		}
		limit--
		if p.Progress != nil {
			p.Progress.Add(1)
		}
	}
	if len(batch) > 0 || b.Root == nil {
		return nil, io.ErrUnexpectedEOF
	}
	for len(b.stack) > 0 {
		if err := b.pop(); err != nil {
			return nil, err
		}
	}
	return b.Tree, nil
}
