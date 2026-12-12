// Package zfs parses LC_ALL=C output from the OpenZFS command line tools.
package zfs

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/model"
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

func validSource(s string, names map[string]bool) bool {
	switch s {
	case "-", "default", "local", "temporary", "received":
		return true
	}
	parent, ok := strings.CutPrefix(s, "inherited from ")
	return ok && (names == nil || names[parent])
}

// ParseProperties reads name,property,source,value. Only a complete prefix
// starts a row. A value deliberately embedding such a prefix for a known
// name is indistinguishable from a real row in the unescaped CLI output.
func ParseProperties(data []byte, names map[string]bool) (map[string]model.Properties, error) {
	result := map[string]model.Properties{}
	var name, key, source string
	var value strings.Builder
	flush := func() {
		if name != "" {
			result[name][key] = model.Property{Value: value.String(), Source: source}
			value.Reset()
		}
	}
	for raw := range strings.Lines(string(data)) {
		line := trimLine(raw)
		f := strings.SplitN(line, "\t", 4)
		if len(f) == 4 && names[f[0]] && propertyName.MatchString(f[1]) && validSource(f[2], names) {
			flush()
			name, key, source = f[0], f[1], f[2]
			if result[name] == nil {
				result[name] = model.Properties{}
			}
			value.WriteString(f[3])
		} else {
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

// Old replays have no name listing and put the source after the value.
func parseLegacyProperties(data []byte) (map[string]model.Properties, error) {
	result := map[string]model.Properties{}
	var name, key string
	var pending strings.Builder
	for raw := range strings.Lines(string(data)) {
		line := trimLine(raw)
		if pending.Len() == 0 {
			fields := strings.SplitN(line, "\t", 3)
			if len(fields) != 3 || fields[0] == "" || fields[1] == "" {
				return nil, fmt.Errorf("invalid property row")
			}
			name, key, line = fields[0], fields[1], fields[2]
		}
		j := strings.LastIndexByte(line, '\t')
		if j < 0 || !validSource(line[j+1:], nil) {
			pending.WriteString(line)
			pending.WriteByte('\n')
			continue
		}
		value := line[:j]
		if pending.Len() != 0 {
			pending.WriteString(value)
			value = pending.String()
			pending.Reset()
		}
		if result[name] == nil {
			result[name] = model.Properties{}
		}
		result[name][key] = model.Property{Value: value, Source: line[j+1:]}
	}
	if pending.Len() != 0 {
		return nil, fmt.Errorf("missing source for %q", key)
	}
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
