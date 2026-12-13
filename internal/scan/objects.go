package scan

import (
	"cmp"
	"context"
	"errors"
	"path"
	"slices"

	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/runner"
)

// Select only completed, same-device observations. Revisit the tree to
// recover paths only for sampled objects. Directory totals are not sizes.
func (t *Tree) Objects(ctx context.Context, parents []*Node, node *Node) (runner.Selection, int, error) {
	var none runner.Selection
	if t == nil || t.Root == nil || t.Completed.IsZero() || t.Incomplete || node == nil || len(parents) == 0 || parents[0] != t.Root {
		return none, 0, errors.New("complete file scan required")
	}
	root := t.Mount
	dirs := make(map[string]uint64)
	for i, p := range parents {
		next := node
		if i+1 < len(parents) {
			next = parents[i+1]
		}
		if !p.Dir || p.Device != t.Root.Device || !slices.Contains(p.Children, next) {
			return none, 0, errors.New("file selection changed")
		}
		dirs[root] = p.Inode
		root = path.Join(root, next.Name)
	}
	if !node.Regular && !node.Dir {
		return none, 0, errors.New("symlinks and special files are not inspectable")
	}
	seen := make(map[uint64]*Node)
	var objects []block.Object
	var walk func(*Node) error
	walk = func(n *Node) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if n.Device != t.Root.Device || !n.Dir && !n.Regular {
			return nil
		}
		if n.Inode == 0 || n.Inode>>48 != 0 || n.Changed == 0 {
			return errors.New("unknown inode identity")
		}
		if seen[n.Inode] != nil {
			return nil
		}
		seen[n.Inode] = n
		if len(seen) > 65536 {
			return errors.New("over 65,536 eligible objects; select a smaller subtree")
		}
		if n != node {
			objects = append(objects, block.Object{ID: n.Inode, Span: n.Size})
		}
		for _, child := range n.Children {
			if err := walk(child); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(node); err != nil {
		return none, 0, err
	}
	objects = block.Sample(objects, block.MaxObjects-1)
	picked := map[*Node]bool{node: true}
	for _, o := range objects {
		picked[seen[o.ID]] = true
	}
	out := runner.Selection{OS: t.OS, Mount: t.Mount, Ancestors: dirs}
	// Keep directories on selected paths even if sampling excluded their
	// own ZAPs. Only selected objects become zdb arguments.
	var visit func(*Node, string) bool
	visit = func(n *Node, name string) bool {
		if picked[n] {
			out.Files = append(out.Files, runner.FileID{Path: name, Device: n.Device, Inode: n.Inode, Changed: n.Changed, Size: n.Size, Dir: n.Dir})
		}
		ancestor := false
		for _, child := range n.Children {
			if (child.Dir || picked[child]) && visit(child, path.Join(name, child.Name)) {
				ancestor = true
			}
		}
		if ancestor {
			dirs[name] = n.Inode
		}
		return ancestor || picked[n]
	}
	visit(node, root)
	slices.SortFunc(out.Files, func(a, b runner.FileID) int { return cmp.Compare(a.Inode, b.Inode) })
	return out, len(seen), ctx.Err()
}
