package runner

import (
	"context"
	"errors"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/block"
)

// FileID is a copy of a scan observation, not execution authority. A
// matching, no-follow stat on the inspected host must precede each read.
type FileID struct {
	Path                         string `json:"-"`
	Device, Inode, Size, Changed uint64
	Dir                          bool
}
type Selection struct {
	OS, Mount string
	Files     []FileID
	Ancestors map[string]uint64 `json:"-"`
}

var numericChild = regexp.MustCompile(`^(?:0[xX][a-fA-F0-9]*|[0-9][a-fA-F0-9]*)$`)
var errFile = errors.New("file or mount changed; rescan before inspecting")

// zdb prints names unescaped, so a newline in one can forge output lines.
// This is not a change: rescanning won't help, a different subtree will.
var errName = errors.New("a selected name contains a newline or carriage return, which zdb prints ambiguously; inspect a different subtree")

// No general stat command is admitted to Run or Replay. No path is printed
// by the fixed format. Never return diagnostics containing file names.
func (s Selection) verify(ctx context.Context, r Runner) error {
	if len(s.Files) == 0 {
		return nil
	}
	if _, err := Find(s.OS, s.Mount); err != nil || len(s.Files) > block.MaxObjects {
		return errDenied
	}
	// lstat follows intermediate symlinks. Validate the mount and then
	// each depth in separate calls before passing any descendant to stat.
	// This limits traversal, but cannot atomically pin a remote pathname.
	dev := s.Files[0].Device
	seen := make(map[string]bool)
	levels := make(map[int][]FileID)
	for _, f := range s.Files {
		if strings.ContainsAny(f.Path, "\n\r") {
			return errName
		}
		if !strings.HasPrefix(f.Path, s.Mount+"/") || path.Clean(f.Path) != f.Path ||
			strings.Contains(f.Path+"/", "/.zfs/") || strings.ContainsAny(f.Path, "\x00") ||
			f.Changed == 0 || f.Inode == 0 || f.Inode>>48 != 0 || f.Device != dev {
			return errFile
		}
		for dir := path.Dir(f.Path); !seen[dir]; dir = path.Dir(dir) {
			ino := s.Ancestors[dir]
			if ino == 0 || ino>>48 != 0 || len(seen) >= 65536 {
				return errFile
			}
			seen[dir] = true
			depth := strings.Count(dir[len(s.Mount):], "/")
			levels[depth] = append(levels[depth], FileID{Path: dir, Dir: true, Device: dev, Inode: ino})
			if dir == s.Mount {
				break
			}
		}
	}
	for i := 0; i < len(levels); i++ {
		if err := s.stat(ctx, r, levels[i], true); err != nil {
			return err
		}
	}
	return s.stat(ctx, r, s.Files, false)
}

func (s Selection) stat(ctx context.Context, r Runner, rows []FileID, ancestors bool) error {
	base := []string{"stat", "-c", "%d %i %f %s %Z", "--"}
	radix := 16
	if s.OS == "FreeBSD" {
		base = []string{"/usr/bin/stat", "-f", "%d %i %Op %z %c", "--"}
		radix = 8
	}
	for files := range slices.Chunk(rows, block.Batch) {
		a := slices.Clone(base)
		size := 0
		for _, f := range files {
			size += len(f.Path) + 1
			if size > 64<<10 {
				return errFile
			}
			a = append(a, f.Path)
		}
		var res Result
		var err error
		switch b := r.(type) {
		case Local:
			res, err = b.execute(ctx, commandTimeout(b.Timeout, 0, a), a, nil)
		case *Local:
			res, err = b.execute(ctx, commandTimeout(b.Timeout, 0, a), a, nil)
		case *SSH:
			res, err = b.run(ctx, a, nil)
		default:
			return ErrEvidenceMode
		}
		if err != nil || res.Exit != 0 || len(res.Stderr) > 0 {
			return errFile
		}
		lines := strings.Split(strings.TrimSuffix(string(res.Stdout), "\n"), "\n")
		if len(lines) != len(files) {
			return errFile
		}
		for i, row := range lines {
			f := files[i]
			fields := strings.Fields(row)
			if len(fields) != 5 {
				return errFile
			}
			mode, err := strconv.ParseUint(fields[2], radix, 32)
			kind := mode & 0170000
			if err != nil || f.Dir && kind != 0040000 || !f.Dir && kind != 0100000 {
				return errFile
			}
			if fields[0] != strconv.FormatUint(f.Device, 10) || fields[1] != strconv.FormatUint(f.Inode, 10) {
				return errFile
			}
			if !ancestors && (fields[3] != strconv.FormatUint(f.Size, 10) || fields[4] != strconv.FormatUint(f.Changed, 10)) {
				return errFile
			}
		}
	}
	return nil
}

// ObjectRead is sealed: the only route to the six-b printer is a successful
// -dd table for this objset. No free-form flags, path selectors or ranges.
type ObjectRead struct {
	q         Inspection
	target    block.Target
	backend   Runner
	selection Selection
	ids       []uint64
	table     block.Table
	deep      bool
	byID      bool
}

func (q Inspection) ObjectRead(ctx context.Context, r Runner, t block.Target, s Selection) (ObjectRead, error) {
	return q.objectRead(ctx, r, t, s, false)
}

func (q Inspection) objectRead(ctx context.Context, r Runner, t block.Target, s Selection, placement bool) (ObjectRead, error) {
	var empty ObjectRead
	dataset, _, snap := strings.Cut(t.Name, "@")
	pool, child, _ := strings.Cut(dataset, "/")
	if _, err := q.Argv(); err != nil || q.Flag != "-C" || t.Objset == 0 || !diffOperand.MatchString(t.Name) ||
		pool != q.Pool || path.Clean(dataset) != dataset || len(t.Name) > 255 || snap && len(s.Files) > 0 {
		return empty, errDenied
	}
	switch r.(type) {
	case Local, *Local, *SSH:
	default:
		return empty, ErrEvidenceMode
	}
	// zdb retries a missing numeric name as an ID, and zero opens
	// the MOS. Only placement can use -N with a live, nonzero objset ID.
	byID := !snap && numericChild.MatchString(child)
	if byID && (!placement || t.Objset>>48 != 0 || len(s.Files) > 0 || len(pool)+1+len(strconv.FormatUint(t.Objset, 10)) > 255) {
		return empty, errDenied
	}
	s.Files = slices.Clone(s.Files)
	s.Ancestors = maps.Clone(s.Ancestors)
	if len(s.Files) > 0 {
		if err := s.mountMatches(ctx, r, t); err != nil {
			return empty, err
		}
	}
	if err := s.verify(ctx, r); err != nil {
		return empty, err
	}
	p := ObjectRead{q: q, backend: r, target: t, selection: s, byID: byID}
	if t.Zvol {
		if len(s.Files) != 0 {
			return empty, errDenied
		}
		p.ids = []uint64{1}
	}
	for _, f := range s.Files {
		if len(p.ids) > 0 && p.ids[len(p.ids)-1] >= f.Inode {
			return empty, errDenied
		}
		p.ids = append(p.ids, f.Inode)
	}
	return p, nil
}

func (p ObjectRead) Commands() [][]string { return p.commands(block.Batch) }

func (p ObjectRead) commands(batchSize int) [][]string {
	if p.backend == nil {
		return nil
	}
	prefix, _ := p.q.Argv()
	prefix = prefix[:len(prefix)-2]
	flag := "-dd"
	if p.deep {
		flag = "-dddddbbbbbb"
	}
	name := p.target.Name
	// The slash selects the root objset. Bare pool names dispatch to MOS.
	if name == p.q.Pool {
		name += "/"
	} else if p.byID {
		prefix = append(prefix, "-N")
		name = p.q.Pool + "/" + strconv.FormatUint(p.target.Objset, 10)
	}
	prefix = append(prefix, flag, name)
	if len(p.ids) == 0 {
		if p.deep {
			return nil
		}
		return [][]string{prefix}
	}
	var out [][]string
	for batch := range slices.Chunk(p.ids, batchSize) {
		a := slices.Clone(prefix)
		for _, id := range batch {
			a = append(a, strconv.FormatUint(id, 10))
		}
		out = append(out, a)
	}
	return out
}
func (s Selection) mountMatches(ctx context.Context, r Runner, t block.Target) error {
	res, err := Poll(ctx, r, []string{"zfs", "list", "-Hp", "-o", "name,objsetid,mounted,mountpoint", s.Mount})
	want := t.Name + "\t" + strconv.FormatUint(t.Objset, 10) + "\tyes\t" + s.Mount + "\n"
	if err != nil || res.Exit != 0 || string(res.Stdout) != want {
		return errFile
	}
	return nil
}
func (p ObjectRead) verify(ctx context.Context) error {
	if len(p.selection.Files) > 0 {
		if err := p.selection.mountMatches(ctx, p.backend, p.target); err != nil {
			return err
		}
	}
	return p.selection.verify(ctx, p.backend)
}

func (p ObjectRead) Preflight(ctx context.Context) (ObjectRead, block.Table, error) {
	var none ObjectRead
	var table block.Table
	if p.backend == nil || p.deep {
		return none, table, errDenied
	}
	if err := p.verify(ctx); err != nil {
		return none, table, err
	}
	budget := block.MaxBytes
	for i, a := range p.Commands() {
		ids := p.ids[i*block.Batch : min(len(p.ids), (i+1)*block.Batch)]
		c := block.Catalog{Target: p.target, Want: ids}
		if _, err := p.q.inspect(ctx, p.backend, a, c.Line, &budget, inspectionLine); err != nil {
			return none, table, err
		}
		if err := c.Finish(); err != nil {
			return none, table, err
		}
		if i > 0 && table.Creation != c.Creation {
			return none, table, block.ErrFrame
		}
		table.Count = c.Count
		table.Creation = c.Creation
		table.Eligible += c.Eligible
		table.Other += c.Other
		table.Rows = append(table.Rows, c.Rows...)
	}
	if err := p.verify(ctx); err != nil {
		return none, table, err
	}
	table.Rows = block.Sample(table.Rows, block.MaxObjects)
	if len(table.Rows) == 0 {
		return none, table, errors.New("no eligible file, directory or zvol objects")
	}
	if _, err := table.Estimate(); err != nil {
		return none, table, err
	}
	p.ids = nil
	for i, row := range table.Rows {
		if len(p.selection.Files) > 0 {
			f := p.selection.Files[i]
			if f.Dir != (row.Kind == block.Directory) || !f.Dir && row.Kind != block.File {
				return none, table, errFile
			}
		}
		p.ids = append(p.ids, row.ID)
	}
	p.deep = true
	p.table = table
	p.table.Rows = slices.Clone(table.Rows)
	return p, table, nil
}

func (p ObjectRead) Read(ctx context.Context, boundary uint64) (*block.Summary, error) {
	if !p.deep || p.backend == nil {
		return nil, errDenied
	}
	if err := p.verify(ctx); err != nil {
		return nil, err
	}
	s := &block.Summary{Boundary: boundary}
	budget := block.MaxBytes
	for i, a := range p.Commands() {
		lo := i * block.Batch
		hi := min(lo+block.Batch, len(p.ids))
		d := block.Decoder{Summary: s, Target: p.target, Creation: p.table.Creation, Want: p.table.Rows[lo:hi]}
		if len(p.selection.Files) > 0 {
			for _, f := range p.selection.Files[lo:hi] {
				d.Sizes = append(d.Sizes, f.Size)
			}
		}
		if _, err := p.q.inspect(ctx, p.backend, a, d.Line, &budget, inspectionLine); err != nil {
			return nil, err
		}
		if err := d.Finish(); err != nil {
			return nil, err
		}
	}
	if err := p.verify(ctx); err != nil {
		return nil, err
	}
	return s, ctx.Err()
}
