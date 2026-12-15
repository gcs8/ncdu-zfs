package runner

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
)

// Placement uses the same sealed argv builder as the block inspector. Even
// object zero is issued only from a complete table for the requested objset.
func (q Inspection) Placement(ctx context.Context, r Runner, t block.Target, top block.Topology) ([]PlacementGroup, error) {
	if !ValidDataset(t.Name) {
		return nil, errDenied
	}
	p, err := q.ObjectRead(ctx, r, t, Selection{})
	if err != nil {
		return nil, err
	}
	p.ids = nil // full table, including on volumes; Commands appends / to a pool root
	samples := block.NewSamples()
	census := block.CensusDecoder{Target: t, Samples: samples}
	budget := placementBudget(2)
	if _, err = q.inspectBounded(ctx, r, p.Commands()[0], census.Line, &budget, block.MaxCensusLine, 3*time.Minute); err != nil {
		return nil, err
	}
	table, err := census.Finish()
	if err != nil {
		return nil, err
	}
	samples.Sort()
	var groups []PlacementGroup
	for _, g := range samples {
		if g.Population == 0 {
			continue
		}
		result := PlacementGroup{Type: g.Type, Population: g.Population, Sampled: len(g.Rows), Estimated: len(g.Rows) < g.Population}
		raw, err := p.measure(ctx, table.Creation, g.Rows, top)
		if err != nil {
			if PlacementFatal(ctx, err) {
				return nil, err
			}
			// Do not extrapolate a prefix or treat the unmeasured group as zero.
			result.Sampled = 0
			result.Estimated = false
			result.Unavailable = PlacementFailure(err)
		} else {
			result.Bytes = new(block.Split)
			if err = result.Bytes.AddSample(raw, result.Sampled, result.Population); err != nil {
				return nil, err
			}
		}
		groups = append(groups, result)
	}
	return groups, ctx.Err()
}

type PlacementGroup struct {
	Type        string       `json:"type"`
	Population  int          `json:"population"`
	Sampled     int          `json:"sampled"`
	Estimated   bool         `json:"estimated"`
	Bytes       *block.Split `json:"bytes"`
	Unavailable string       `json:"unavailable,omitempty"`
}

func placementBudget(gib int64) int { return int(min(gib<<30, math.MaxInt)) }

func PlacementFatal(ctx context.Context, err error) bool {
	var orphan *OrphanError
	return ctx.Err() != nil || errors.As(err, &orphan) || errors.Is(err, ErrTransport) && !errors.Is(err, context.DeadlineExceeded)
}

func PlacementFailure(err error) string {
	switch {
	case errors.Is(err, errOutputLimit), errors.Is(err, block.ErrLimit):
		return "output limit"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, errDenied):
		return "unsupported dataset operand"
	case errors.Is(err, block.ErrFrame):
		return "changed or unrecognized object output"
	default:
		return "inspection failed"
	}
}

func (p ObjectRead) measure(ctx context.Context, creation uint64, rows []block.Object, top block.Topology) (block.Split, error) {
	var none block.Split
	// A volume can emit millions of data BPs to reach the indirect tree.
	// Charge actual output (not volsize, which overstates sparse volumes).
	budget := placementBudget(2)
	if rows[0].Kind == block.Volume {
		budget = placementBudget(8)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	p.deep = true
	p.ids = make([]uint64, len(rows))
	for i, o := range rows {
		p.ids[i] = o.ID
	}
	m := &block.Measurement{Topology: top}
	for i, argv := range p.Commands() {
		start := i * block.Batch
		want := rows[start:min(start+block.Batch, len(rows))]
		d := block.Decoder{Target: p.target, Creation: creation, Want: want, Measurement: m}
		if _, err := p.q.inspectBounded(ctx, p.backend, argv, d.Line, &budget, inspectionLine, 3*time.Minute); err != nil {
			return none, err
		}
		if err := d.Finish(); err != nil {
			return none, err
		}
	}
	return m.Bytes, ctx.Err()
}
