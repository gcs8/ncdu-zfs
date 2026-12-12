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

// ReservationCache memoizes non-physical bytes in used for one inventory.
type ReservationCache map[*model.Dataset]*int64

func (cache ReservationCache) slack(d *model.Dataset) *int64 {
	if n, ok := cache[d]; ok {
		return n
	}
	cache[d] = nil // Unknown results are cached too.
	total := d.Props.Number("usedbyrefreservation")
	if total == nil {
		return nil
	}
	for _, child := range d.Children {
		// Only the parent is charged max(child.used, child.reservation).
		excess := difference(child.Props.Number("reservation"), child.Props.Number("used"))
		n := cache.slack(child)
		if n == nil || excess == nil {
			return nil
		}
		unused := max(0, *excess)
		if *n > math.MaxInt64-*total-unused {
			return nil
		}
		*total += *n + unused
	}
	cache[d] = total
	return total
}

func (cache ReservationCache) Compress(d *model.Dataset) Compression {
	p := d.Props
	c := Compression{
		LogicalUsed:       p.Number("logicalused"),
		LogicalReferenced: p.Number("logicalreferenced"),
		Physical:          difference(p.Number("used"), cache.slack(d)),
		CompressRatio:     model.Ratio(p["compressratio"].Value),
		RefCompressRatio:  model.Ratio(p["refcompressratio"].Value),
	}
	if c.Physical != nil && *c.Physical < 0 {
		c.Physical = nil
	}
	if delta := difference(c.LogicalUsed, c.Physical); delta != nil && *delta < 0 {
		c.Overhead = new(-*delta)
	} else {
		c.Saved = delta
	}
	return c
}
