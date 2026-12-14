// Package analyze computes space and reclaim measures from a single inventory.
package analyze

import (
	"math"

	"github.com/gcs8/ncdu-zfs/internal/model"
)

type Space struct {
	Used        *int64 `json:"used"`
	Dataset     *int64 `json:"usedbydataset"`
	Snapshots   *int64 `json:"usedbysnapshots"`
	Children    *int64 `json:"usedbychildren"`
	Reservation *int64 `json:"usedbyrefreservation"`
	Gap         *int64 `json:"gap"`
}

func Breakdown(p model.Properties) Space {
	s := Space{
		Used:        p.Number("used"),
		Dataset:     p.Number("usedbydataset"),
		Snapshots:   p.Number("usedbysnapshots"),
		Children:    p.Number("usedbychildren"),
		Reservation: p.Number("usedbyrefreservation"),
	}
	if s.Used == nil {
		return s
	}
	gap := *s.Used
	for _, n := range []*int64{s.Dataset, s.Snapshots, s.Children, s.Reservation} {
		if n == nil || gap < math.MinInt64+*n {
			return s
		}
		gap -= *n
	}
	s.Gap = &gap
	return s
}

func PoolGap(p *model.Pool) *int64 {
	if p.Root == nil {
		return nil
	}
	return difference(p.Allocated, p.Root.Props.Number("used"))
}

func difference(a, b *int64) *int64 {
	if a == nil || b == nil {
		return nil
	}
	n := *a - *b
	return &n
}

type Compression struct {
	LogicalUsed       *int64   `json:"logicalused"`
	LogicalReferenced *int64   `json:"logicalreferenced"`
	Physical          *int64   `json:"physical"`
	CompressRatio     *float64 `json:"compressratio"`
	RefCompressRatio  *float64 `json:"refcompressratio"`
	Saved             *int64   `json:"saved"`
	Overhead          *int64   `json:"allocation_overhead"`
}

type slackEntry struct {
	val int64
	ok  bool
}

// ReservationCache memoizes non-physical bytes in used for one inventory.
type ReservationCache map[*model.Dataset]slackEntry

func (cache ReservationCache) slack(d *model.Dataset) (int64, bool) {
	if len(d.Children) == 0 {
		return model.ParseNumber(d.Props["usedbyrefreservation"].Value)
	}
	if e, seen := cache[d]; seen {
		return e.val, e.ok
	}
	cache[d] = slackEntry{} // Unknown results are cached too.
	total, ok := model.ParseNumber(d.Props["usedbyrefreservation"].Value)
	if !ok {
		return 0, false
	}
	for _, child := range d.Children {
		// Only the parent is charged max(child.used, child.reservation).
		resv, rok := model.ParseNumber(child.Props["reservation"].Value)
		used, uok := model.ParseNumber(child.Props["used"].Value)
		n, nok := cache.slack(child)
		if !nok || !rok || !uok {
			return 0, false
		}
		unused := max(int64(0), resv-used)
		if n > math.MaxInt64-total-unused {
			return 0, false
		}
		total += n + unused
	}
	cache[d] = slackEntry{val: total, ok: true}
	return total, true
}

func (cache ReservationCache) Compress(d *model.Dataset) Compression {
	p := d.Props
	used := p.Number("used")
	var physical *int64
	if used != nil {
		if s, ok := cache.slack(d); ok {
			if diff := *used - s; diff >= 0 {
				physical = &diff
			}
		}
	}
	c := Compression{
		LogicalUsed:       p.Number("logicalused"),
		LogicalReferenced: p.Number("logicalreferenced"),
		Physical:          physical,
		CompressRatio:     model.Ratio(p["compressratio"].Value),
		RefCompressRatio:  model.Ratio(p["refcompressratio"].Value),
	}
	if delta := difference(c.LogicalUsed, c.Physical); delta != nil && *delta < 0 {
		c.Overhead = new(-*delta)
	} else {
		c.Saved = delta
	}
	return c
}
