// Package report builds the same summaries for JSON and the terminal.
package report

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/model"
)

type summary struct {
	Version     string     `json:"version"`
	Pools       []pool     `json:"pools"`
	ByUsed      []dataset  `json:"top_by_used"`
	BySnapshots []dataset  `json:"top_by_usedbysnapshots"`
	ByUnique    []snapshot `json:"top_snapshots_by_unique"`
	ARC         arc        `json:"arc"`
	Warnings    []string   `json:"warnings,omitempty"`
}

type pool struct {
	Name      string            `json:"name"`
	Display   string            `json:"display"`
	Health    string            `json:"health"`
	Size      *int64            `json:"size"`
	Allocated *int64            `json:"allocated"`
	Free      *int64            `json:"free"`
	Gap       *int64            `json:"gap"`
	Classes   map[string]*int64 `json:"allocated_by_class"`
}

type dataset struct {
	Name        string              `json:"name"`
	Display     string              `json:"display"`
	Space       analyze.Space       `json:"space"`
	Compression analyze.Compression `json:"compression"`
}

type snapshot struct {
	Name    string `json:"name"`
	Display string `json:"display"`
	Unique  *int64 `json:"unique"`
}

type arc struct {
	Size     *int64   `json:"size"`
	Target   *int64   `json:"target"`
	Max      *int64   `json:"max"`
	Metadata *int64   `json:"metadata_size"`
	Data     *int64   `json:"data_size"`
	HitRate  *float64 `json:"demand_metadata_hit_rate"`
}

func arcSummary(stats map[string]int64) arc {
	a := arc{Size: Counter(stats, "size"), Target: Counter(stats, "c"), Max: Counter(stats, "c_max"), Metadata: Counter(stats, "metadata_size"), Data: Counter(stats, "data_size")}
	a.HitRate = HitRate(stats, "metadata")
	return a
}

func Counter(stats map[string]int64, k string) *int64 {
	v, ok := stats[k]
	if !ok {
		return nil
	}
	return &v
}

// HitRate is the demand hit fraction for data or metadata.
func HitRate(stats map[string]int64, kind string) *float64 {
	prefix := "demand_" + kind
	hits, misses := Counter(stats, prefix+"_hits"), Counter(stats, prefix+"_misses")
	if hits == nil || misses == nil || *hits == 0 && *misses == 0 {
		return nil
	}
	return new(float64(*hits) / (float64(*hits) + float64(*misses)))
}

func poolSummary(p *model.Pool) pool {
	out := pool{
		Name:      p.Name,
		Display:   p.Name,
		Health:    p.Health,
		Size:      p.Size,
		Allocated: p.Allocated,
		Free:      p.Free,
		Gap:       analyze.PoolGap(p),
		Classes:   Allocations(p),
	}
	if p.Root != nil {
		out.Display = p.Root.DisplayName()
	}
	return out
}

func Allocations(p *model.Pool) map[string]*int64 {
	totals := map[string]*int64{}
	// Only top-level vdevs count. A missing member makes the sum unknown.
	for _, v := range p.Vdevs {
		if strings.HasPrefix(v.Name, "indirect-") && v.Allocated == nil {
			continue
		}
		total, ok := totals[v.Class]
		if !ok {
			total = new(int64)
		}
		if total == nil || v.Allocated == nil || *v.Allocated > math.MaxInt64-*total {
			totals[v.Class] = nil
			continue
		}
		*total += *v.Allocated
		totals[v.Class] = total
	}
	return totals
}

func top[T any](rows []T, key func(T) (*int64, string)) []T {
	slices.SortFunc(rows, func(a, b T) int {
		x, s := key(a)
		y, t := key(b)
		if x == nil && y != nil {
			return 1
		}
		if x != nil && y == nil {
			return -1
		}
		if x != nil && *x != *y {
			return cmp.Compare(*y, *x)
		}
		return strings.Compare(s, t)
	})
	return rows[:min(len(rows), 10)]
}

func summarize(i *model.Inventory, scope string) (summary, error) {
	out := summary{Version: i.Version, ARC: arcSummary(i.ARC), Warnings: i.Warnings}
	poolName, _, _ := strings.Cut(scope, "/")
	for _, p := range i.Pools {
		if scope == "" || poolName == p.Name {
			out.Pools = append(out.Pools, poolSummary(p))
		}
	}
	if scope != "" && i.Datasets[scope] == nil && !(scope == poolName && len(out.Pools) > 0) {
		return out, fmt.Errorf("unknown pool or dataset %q", scope)
	}
	var datasets []dataset
	var snaps []snapshot
	reservations := analyze.ReservationCache{}
	for name, d := range i.Datasets {
		if scope != "" && name != scope && !strings.HasPrefix(name, scope+"/") {
			continue
		}
		datasets = append(datasets, dataset{name, d.DisplayName(), analyze.Breakdown(d.Props), reservations.Compress(d)})
		for _, s := range d.Snapshots {
			snaps = append(snaps, snapshot{s.Name, s.DisplayName(), s.Used})
		}
	}
	out.ByUsed = top(slices.Clone(datasets), func(d dataset) (*int64, string) { return d.Space.Used, d.Name })
	out.BySnapshots = top(datasets, func(d dataset) (*int64, string) { return d.Space.Snapshots, d.Name })
	out.ByUnique = top(snaps, func(s snapshot) (*int64, string) { return s.Unique, s.Name })
	return out, nil
}
