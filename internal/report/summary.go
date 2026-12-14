// Package report builds the same summaries for JSON and the terminal.
package report

import (
	"fmt"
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
	Name           string            `json:"name"`
	Display        string            `json:"display"`
	Health         string            `json:"health"`
	Size           *int64            `json:"size"`
	Allocated      *int64            `json:"allocated"`
	Free           *int64            `json:"free"`
	Gap            *int64            `json:"gap"`
	Classes        map[string]*int64 `json:"allocated_by_class"`
	Devices        auxiliaryDevices  `json:"auxiliary_devices,omitempty"`
	UserProperties map[string]string `json:"user_properties,omitempty"`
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
	if props := p.UserProperties(); len(props) > 0 {
		out.UserProperties = make(map[string]string, len(props))
		for k, v := range props {
			out.UserProperties[k] = v.Value
		}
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

func summarize(i *model.Inventory, scope string) (summary, error) {
	out := summary{Version: i.Version, Pools: []pool{}, ARC: arcSummary(i.ARC), Warnings: i.Warnings}
	poolName, _, _ := strings.Cut(scope, "/")
	for _, p := range i.Pools {
		if scope == "" || poolName == p.Name {
			out.Pools = append(out.Pools, poolSummary(p))
		}
	}
	if scope != "" && i.Datasets[scope] == nil && !(scope == poolName && len(out.Pools) > 0) {
		return out, fmt.Errorf("unknown pool or dataset %q", scope)
	}
	var used, retained model.Top[*model.Dataset]
	var unique model.Top[*model.Snapshot]
	for name, d := range i.Datasets {
		if scope != "" && name != scope && !strings.HasPrefix(name, scope+"/") {
			continue
		}
		u, uok := model.ParseNumber(d.Props["used"].Value)
		if !uok {
			u = -1
		}
		used = used.AddValue(d, name, u)
		s, sok := model.ParseNumber(d.Props["usedbysnapshots"].Value)
		if !sok {
			s = -1
		}
		retained = retained.AddValue(d, name, s)
		for _, snap := range d.Snapshots {
			unique = unique.Add(snap, snap.Name, snap.Used)
		}
	}
	reservations := analyze.ReservationCache{}
	details := func(rows model.Top[*model.Dataset]) []dataset {
		var result []dataset
		for _, r := range rows {
			d := r.Item
			result = append(result, dataset{r.Name, d.DisplayName(), analyze.Breakdown(d.Props), reservations.Compress(d)})
		}
		return result
	}
	out.ByUsed, out.BySnapshots = details(used), details(retained)
	for _, r := range unique {
		out.ByUnique = append(out.ByUnique, snapshot{r.Name, r.Item.DisplayName(), r.Item.Used})
	}
	return out, nil
}
