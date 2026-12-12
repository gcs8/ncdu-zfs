package zfs

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/model"
)

// ParseVdevs requires -vp, not -Hvp: -H destroys nesting.
func ParseVdevs(data []byte, pools []*model.Pool) (map[string][]*model.Vdev, error) {
	trees := map[string][]*model.Vdev{}
	if strings.TrimSpace(string(data)) == "no pools available" {
		return trees, nil
	}
	var header []string
	var poolWidth, health int
	var pool, class string
	var stack []*model.Vdev
	for line := range strings.Lines(string(data)) {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if header == nil {
			if f[0] != "NAME" || !slices.Contains(f, "ALLOC") {
				return nil, fmt.Errorf("missing zpool list -vp header")
			}
			header = f
			if j := slices.Index(header, "STATE"); j >= 0 && !slices.Contains(header, "HEALTH") {
				header[j] = "HEALTH"
			}
			poolWidth, health = len(header)-1, slices.Index(header, "HEALTH")-1
			if health < 0 {
				return nil, fmt.Errorf("missing HEALTH in zpool list -vp header")
			}
			if header[len(header)-1] == "ALTROOT" {
				header = header[:len(header)-1] // Only pool rows have ALTROOT.
			}
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if indent == 0 {
			stack = nil
			// An all-dash class header can share its name with a pool.
			switch f[0] {
			case "special", "dedup", "logs", "cache", "spare", "spares":
				if pool != "" && len(f) == len(header) &&
					!slices.ContainsFunc(f[1:], func(s string) bool { return s != "-" }) {
					class = f[0]
					continue
				}
			}
			pool = matchPool(line, pools)
			if pool == "" {
				return nil, fmt.Errorf("unknown pool or class %q", f[0])
			}
			// A newly created pool can share a known name prefix. Check
			// the state at its expected offset, ignoring spaces in ALTROOT.
			values := strings.Fields(line[len(pool):])
			if len(values) < poolWidth {
				return nil, fmt.Errorf("short pool row for %q", pool)
			}
			switch values[health] {
			case "ONLINE", "DEGRADED", "FAULTED", "OFFLINE", "UNAVAIL", "REMOVED", "SUSPENDED":
			default:
				return nil, fmt.Errorf("invalid pool health for %q", pool)
			}
			class = "normal"
			trees[pool] = nil
			continue
		}
		// Count vdev columns from the right: file paths can contain spaces.
		width := len(header)
		if len(f) < width {
			return nil, fmt.Errorf("short zpool list -vp row for %q", f[0])
		}
		extra := len(f) - width
		f[extra] = strings.Join(f[:extra+1], " ")
		f = f[extra:]
		col := func(key string) string {
			j := slices.Index(header, key)
			if j < 0 || j >= len(f) {
				return ""
			}
			return f[j]
		}
		depth := indent / 2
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

// Match the longest name from the tab-separated listing. Neither the
// first word (possibly a class keyword) nor the spaced ALTROOT is reliable.
func matchPool(line string, pools []*model.Pool) string {
	var name string
	for _, p := range pools {
		rest, ok := strings.CutPrefix(line, p.Name)
		if ok && len(p.Name) > len(name) && strings.IndexAny(rest, " \t") == 0 {
			name = p.Name
		}
	}
	return name
}
