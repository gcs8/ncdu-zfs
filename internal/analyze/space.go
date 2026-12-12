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

func Compress(p model.Properties) Compression {
	c := Compression{
		LogicalUsed:       p.Number("logicalused"),
		LogicalReferenced: p.Number("logicalreferenced"),
		Physical:          difference(p.Number("used"), p.Number("usedbyrefreservation")),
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
