// Package zfs parses LC_ALL=C output from the OpenZFS command line tools.
package zfs

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
)

func ParseVersion(data []byte) string {
	v, _, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	return strings.TrimSuffix(v, "\r")
}

func trimLine(s string) string { return strings.TrimSuffix(strings.TrimSuffix(s, "\n"), "\r") }

func rows(data []byte, columns int, add func([]string) error) error {
	line := 0
	for raw := range strings.Lines(string(data)) {
		line++
		f := strings.Split(trimLine(raw), "\t")
		if len(f) != columns || f[0] == "" {
			return fmt.Errorf("line %d: expected %d tab-separated columns", line, columns)
		}
		if err := add(f); err != nil {
			return fmt.Errorf("line %d: %w", line, err)
		}
	}
	return nil
}

func ParsePools(data []byte) ([]*model.Pool, error) {
	if strings.TrimSpace(string(data)) == "no pools available" {
		return []*model.Pool{}, nil
	}
	var pools []*model.Pool
	err := rows(data, 11, func(f []string) error {
		pools = append(pools, &model.Pool{
			Name:          f[0],
			Size:          model.Number(f[1]),
			Allocated:     model.Number(f[2]),
			Free:          model.Number(f[3]),
			Checkpoint:    model.Number(f[4]),
			ExpandSize:    model.Number(f[5]),
			Fragmentation: model.Number(f[6]),
			Capacity:      model.Number(f[7]),
			DedupRatio:    model.Ratio(f[8]),
			Health:        f[9],
			GUID:          f[10],
		})
		return nil
	})
	return pools, err
}

func parseNames(data []byte) (map[string]bool, error) {
	names := make(map[string]bool)
	err := rows(data, 1, func(f []string) error {
		names[f[0]] = true
		return nil
	})
	return names, err
}

// Native properties, pool feature flags, and colon-qualified user properties.
var propertyName = regexp.MustCompile(`^([a-z][a-z0-9_]*|(feature|unsupported)@[a-zA-Z0-9_.:-]+|[a-z0-9_.:-]*:[a-z0-9_.:-]*)$`)

func validSource(name, s string) bool {
	switch s {
	case "-", "default", "local", "temporary", "received":
		return true
	}
	parent, ok := strings.CutPrefix(s, "inherited from ")
	// A delegated dataset may inherit from a parent hidden from zfs list.
	dataset, _, snapshot := strings.Cut(name, "@")
	return ok && parent != "" && (strings.HasPrefix(dataset, parent+"/") || snapshot && dataset == parent)
}

// Between list and get, accept new names only at the first property of
// a block. A targeted get has no such race and passes nil.
type propertyStart func(name, key, value string) bool

func datasetStart(pools map[string]bool) propertyStart {
	return func(name, key, value string) bool {
		pool, _, _ := strings.Cut(name, "/")
		return key == "type" && (value == "filesystem" || value == "volume") &&
			pools[pool] && runner.ValidDataset(name)
	}
}

func poolStart(name, key, value string) bool {
	return key == "size" && model.Number(value) != nil && !strings.Contains(name, "/") && runner.ValidDataset(name)
}

// ParseProperties reads name,property,source,value. A value deliberately
// embedding a complete row prefix or block start is indistinguishable from
// real output in the unescaped CLI format.
func ParseProperties(data []byte, names map[string]bool, start propertyStart) (map[string]model.Properties, error) {
	result := map[string]model.Properties{}
	var name, key, source string
	var value strings.Builder
	flush := func() {
		if name != "" {
			result[name][key] = model.Property{Value: value.String(), Source: source}
			value.Reset()
		}
	}
	startsRow := func(f []string) bool {
		if len(f) != 4 || !propertyName.MatchString(f[1]) || !validSource(f[0], f[2]) {
			return false
		}
		if names[f[0]] || result[f[0]] != nil {
			return true
		}
		return start != nil && f[2] == "-" && start(f[0], f[1], f[3])
	}
	for raw := range strings.Lines(string(data)) {
		line := trimLine(raw)
		f := strings.SplitN(line, "\t", 4)
		if startsRow(f) {
			flush()
			name, key, source = f[0], f[1], f[2]
			if result[name] == nil {
				result[name] = model.Properties{}
			}
			value.WriteString(f[3])
		} else {
			// Never append an unrecognized block to the previous value.
			if len(f) == 4 && f[2] == "-" && (f[1] == "type" || f[1] == "size") {
				return nil, fmt.Errorf("unexpected %s block for %q", f[1], f[0])
			}
			if name == "" {
				return nil, fmt.Errorf("invalid initial property row")
			}
			value.WriteByte('\n')
			value.WriteString(line)
		}
	}
	flush()
	return result, nil
}

func bookmark(f []string) model.Bookmark {
	return model.Bookmark{Name: f[0], GUID: f[1], CreateTXG: model.Number(f[2]), Creation: model.Number(f[3])}
}

func ParseBookmarks(data []byte) ([]model.Bookmark, error) {
	var marks []model.Bookmark
	err := rows(data, 4, func(f []string) error { marks = append(marks, bookmark(f)); return nil })
	return marks, err
}

func ParseSnapshots(data []byte) ([]*model.Snapshot, error) {
	var snaps []*model.Snapshot
	err := rows(data, 12, func(f []string) error {
		if ds, name, ok := strings.Cut(f[0], "@"); !ok || name == "" || ds == "" {
			return fmt.Errorf("invalid snapshot name")
		}
		s := &model.Snapshot{
			Bookmark:          bookmark(f),
			Used:              model.Number(f[4]),
			Referenced:        model.Number(f[5]),
			Written:           model.Number(f[6]),
			LogicalReferenced: model.Number(f[7]),
			CompressRatio:     model.Ratio(f[8]),
			UserRefs:          model.Number(f[9]),
		}
		if f[10] != "-" {
			s.Clones = strings.Split(f[10], ",")
		}
		if f[11] == "on" || f[11] == "off" {
			v := f[11] == "on"
			s.DeferDestroy = &v
		}
		snaps = append(snaps, s)
		return nil
	})
	return snaps, err
}

func ParseARC(data []byte) map[string]int64 {
	values := map[string]int64{}
	for line := range strings.Lines(string(data)) {
		var key, value string
		if rest, ok := strings.CutPrefix(line, "kstat.zfs.misc.arcstats."); ok {
			key, value, _ = strings.Cut(rest, ":")
		} else if f := strings.Fields(line); len(f) == 3 && model.Number(f[1]) != nil {
			key, value = f[0], f[2]
		}
		if n := model.Number(strings.TrimSpace(value)); n != nil && key != "" {
			values[key] = *n
		}
	}
	return values
}

func ParseReclaim(data []byte) (int64, error) {
	var human string
	for line := range strings.Lines(string(data)) {
		if v, ok := strings.CutPrefix(line, "reclaim\t"); ok {
			if n := model.Number(strings.TrimSpace(v)); n != nil {
				return *n, nil
			}
			return 0, fmt.Errorf("invalid reclaim count")
		}
		if v, ok := strings.CutPrefix(line, "would reclaim "); ok {
			human = strings.TrimSpace(v)
		}
	}
	if human != "" {
		return ParseSize(human)
	}
	return 0, fmt.Errorf("missing reclaim count")
}
