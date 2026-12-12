package zfs

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/model"
)

// ParseVdevs requires -vp, not -Hvp: -H destroys nesting. ALTROOT and
// other trailing pool-only columns need not appear on child rows.
func ParseVdevs(data []byte) (map[string][]*model.Vdev, error) {
	trees := map[string][]*model.Vdev{}
	if strings.TrimSpace(string(data)) == "no pools available" {
		return trees, nil
	}
	var header []string
	var pool, class string
	var stack []*model.Vdev
	for line := range strings.Lines(string(data)) {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if f[0] == "NAME" && slices.Contains(f, "ALLOC") {
			header = f
			continue
		}
		if header == nil {
			return nil, fmt.Errorf("missing zpool list -vp header")
		}
		col := func(key string) string {
			j := slices.Index(header, key)
			if j < 0 || j >= len(f) {
				return ""
			}
			return f[j]
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		depth := indent / 2
		if depth == 0 {
			stack = nil
			switch f[0] {
			case "special", "dedup", "logs", "cache", "spare", "spares":
				if col("SIZE") == "-" {
					class = f[0]
					continue
				}
			}
			pool, class = f[0], "normal"
			trees[pool] = nil
			continue
		}
		if pool == "" || indent%2 != 0 || depth > len(stack)+1 || col("ALLOC") == "" {
			return nil, fmt.Errorf("invalid vdev row for %q", f[0])
		}
		v := &model.Vdev{
			Name:      f[0],
			Class:     class,
			Health:    col("HEALTH"),
			Size:      model.Number(col("SIZE")),
			Allocated: model.Number(col("ALLOC")),
			Free:      model.Number(col("FREE")),
		}
		stack = stack[:depth-1]
		if depth == 1 {
			trees[pool] = append(trees[pool], v)
		} else {
			parent := stack[depth-2]
			parent.Children = append(parent.Children, v)
		}
		stack = append(stack, v)
	}
	return trees, nil
}
