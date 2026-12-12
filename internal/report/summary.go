// Package report builds the same summaries for JSON and the terminal.
package report

import (
	"fmt"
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
	Devices   auxiliaryDevices  `json:"auxiliary_devices,omitempty"`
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
		Devices:   Auxiliary(p),
	}
	if p.Root != nil {
		out.Display = p.Root.DisplayName()
	}
	return out
}

type auxiliaryDevices map[string]*deviceGroup

type deviceGroup struct {
	Count  int            `json:"count"`
	States map[string]int `json:"states"`
}

func Auxiliary(p *model.Pool) auxiliaryDevices {
	groups := auxiliaryDevices{}
	for _, v := range p.Vdevs {
		class := v.AuxiliaryClass()
		if class == "" {
			continue
		}
		if groups[class] == nil {
			groups[class] = &deviceGroup{States: map[string]int{}}
		}
		state := v.Health
		if state == "" || state == "-" {
			state = "unknown"
		}
		groups[class].Count++
		groups[class].States[state]++
	}
	return groups
}

func Allocations(p *model.Pool) map[string]*int64 {
	totals := map[string]*int64{}
	for name, space := range model.ClassSpaceByName(p.Vdevs) {
		totals[name] = space.Allocated
	}
	return totals
}

// Rank lightweight references first. Only the winners need full summaries.
type ranked[T any] struct {
	item  T
	name  string
	bytes int64
}

type top[T any] []ranked[T]

func (rows top[T]) add(item T, name string, n *int64) top[T] {
	// Byte counts are nonnegative; unknown ranks below zero.
	value := int64(-1)
	if n != nil {
		value = *n
	}
	pos := len(rows)
	for pos > 0 {
		prev := rows[pos-1]
		if prev.bytes > value || prev.bytes == value && prev.name <= name {
			break
		}
		pos--
	}
	if pos == 10 {
		return rows
	}
	return slices.Insert(rows[:min(len(rows), 9)], pos, ranked[T]{item, name, value})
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
	var used, retained top[*model.Dataset]
	var unique top[*model.Snapshot]
	for name, d := range i.Datasets {
		if scope != "" && name != scope && !strings.HasPrefix(name, scope+"/") {
			continue
		}
		used = used.add(d, name, d.Props.Number("used"))
		retained = retained.add(d, name, d.Props.Number("usedbysnapshots"))
		for _, s := range d.Snapshots {
			unique = unique.add(s, s.Name, s.Used)
		}
	}
	reservations := analyze.ReservationCache{}
	details := func(rows top[*model.Dataset]) []dataset {
		var result []dataset
		for _, r := range rows {
			d := r.item
			result = append(result, dataset{r.name, d.DisplayName(), analyze.Breakdown(d.Props), reservations.Compress(d)})
		}
		return result
	}
	out.ByUsed, out.BySnapshots = details(used), details(retained)
	for _, r := range unique {
		out.ByUnique = append(out.ByUnique, snapshot{r.name, r.item.DisplayName(), r.item.Used})
	}
	return out, nil
}
