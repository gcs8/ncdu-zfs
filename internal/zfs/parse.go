// Package zfs parses LC_ALL=C output from the OpenZFS command line tools.
package zfs

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/model"
)

func ParseVersion(data []byte) string {
	v, _, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	return v
}

func ratio(s string) *float64 {
	n, err := strconv.ParseFloat(strings.TrimSuffix(s, "x"), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
		return nil
	}
	return &n
}

func rows(data []byte, columns int, add func([]string) error) error {
	line := 0
	for raw := range strings.Lines(string(data)) {
		line++
		f := strings.Split(strings.TrimSuffix(raw, "\n"), "\t")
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
			DedupRatio:    ratio(f[8]),
			Health:        f[9],
			GUID:          f[10],
		})
		return nil
	})
	return pools, err
}

func ParseProperties(data []byte) (map[string]model.Properties, error) {
	result := map[string]model.Properties{}
	for line := range strings.Lines(string(data)) {
		f := strings.SplitN(strings.TrimSuffix(line, "\n"), "\t", 3)
		if len(f) != 3 || f[0] == "" || f[1] == "" {
			return nil, fmt.Errorf("invalid property row")
		}
		// User properties may contain tabs. Source is always the last field.
		j := strings.LastIndexByte(f[2], '\t')
		if j < 0 {
			return nil, fmt.Errorf("missing source for %q", f[1])
		}
		if result[f[0]] == nil {
			result[f[0]] = model.Properties{}
		}
		result[f[0]][f[1]] = model.Property{Value: f[2][:j], Source: f[2][j+1:]}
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
			CompressRatio:     ratio(f[8]),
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
