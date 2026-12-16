package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
)

const DefaultPlacementTimeout = 3 * time.Minute

// PlacementTimeout is the budget for one dataset table or one entire
// group (all batches). An unset --zdb-timeout is distinct from an explicit
// 12h, the default command limit for ordinary zdb traversals.
func PlacementTimeout(r Runner) time.Duration {
	var limit time.Duration
	switch b := r.(type) {
	case Local:
		limit = b.ZDBTimeout
	case *Local:
		limit = b.ZDBTimeout
	case *SSH:
		limit = b.zdbTimeout
	}
	return cmp.Or(limit, DefaultPlacementTimeout)
}

// Placement uses the same sealed argv builder as the block inspector. Even
// object zero is issued only from a complete table for the requested objset.
func (q Inspection) Placement(ctx context.Context, r Runner, t block.Target, top block.Topology) ([]PlacementGroup, error) {
	if !ValidDataset(t.Name) {
		return nil, errDenied
	}
	p, err := q.objectRead(ctx, r, t, Selection{}, true)
	if err != nil {
		return nil, err
	}
	p.ids = nil // full table, including on volumes; Commands appends / to a pool root
	samples := block.NewSamples()
	census := block.CensusDecoder{Target: t, Samples: samples}
	capBytes := placementBudget(r, "")
	budget := capBytes
	if _, err = q.inspectBounded(ctx, r, p.Commands()[0], census.Line, &budget, block.MaxCensusLine, PlacementTimeout(r)); err != nil {
		return nil, placementReadError(err, &budget, capBytes)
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
		m := &block.Measurement{Topology: top, Fixed: g.Fixed}
		measured, err := p.measure(ctx, table.Creation, g, m)
		if err != nil {
			if PlacementFatal(ctx, err) {
				return nil, err
			}
			// Do not extrapolate a prefix or treat the unmeasured group as zero.
			result.Sampled = 0
			result.Estimated = false
			result.Unavailable = cmp.Or(m.Failure, PlacementFailure(err))
		} else {
			result.Bytes = &measured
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

func PlacementFatal(ctx context.Context, err error) bool {
	var orphan *OrphanError
	return ctx.Err() != nil || errors.As(err, &orphan) || errors.Is(err, ErrTransport) && !errors.Is(err, context.DeadlineExceeded)
}

type placementLimit int

func (n placementLimit) Error() string { return fmt.Sprintf("output limit (%d bytes)", n) }
func (n placementLimit) Unwrap() error { return errOutputLimit }

// A line limit and a stream limit share the sink error. Only a stream
// overrun can be fixed by raising the byte budget. Never touch an orphan's sink.
func placementReadError(err error, remaining *int, limit int) error {
	if err == errOutputLimit && *remaining < 0 {
		return placementLimit(limit)
	}
	return err
}

func PlacementFailure(err error) string {
	var limit placementLimit
	switch {
	case errors.As(err, &limit):
		return limit.Error()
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

func placementBudget(r Runner, kind string) int {
	var n int
	switch b := r.(type) {
	case Local:
		n = b.ZDBOutputLimit
	case *Local:
		n = b.ZDBOutputLimit
	case *SSH:
		n = b.ZDBOutputLimit
	}
	if n > 0 {
		return n
	}
	// Charge actual output, not volsize: sparse volumes can be cheap.
	if kind == block.Volume {
		return min(8<<30, math.MaxInt)
	}
	return min(2<<30, math.MaxInt)
}

// The last ID is the widest. Allow for a space and two SSH quotes
// per decimal operand. Do not change the block inspector's batch size.
func placementBatch(last uint64) int {
	return min(3000, (32<<10)/(len(strconv.FormatUint(last, 10))+3))
}

func (p ObjectRead) measure(ctx context.Context, creation uint64, g block.Reservoir, m *block.Measurement) (block.Split, error) {
	var none block.Split
	rows := g.Rows
	capBytes := placementBudget(p.backend, rows[0].Kind)
	budget := capBytes
	limit := PlacementTimeout(p.backend)
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	p.deep = true
	p.ids = make([]uint64, len(rows))
	for i, o := range rows {
		p.ids[i] = o.ID
	}
	batch := placementBatch(p.ids[len(p.ids)-1])
	for i, argv := range p.commands(batch) {
		start := i * batch
		want := rows[start:min(start+batch, len(rows))]
		d := block.Decoder{Target: p.target, Creation: creation, Want: want, Measurement: m}
		if _, err := p.q.inspectBounded(ctx, p.backend, argv, d.Line, &budget, inspectionLine, limit); err != nil {
			return none, placementReadError(err, &budget, capBytes)
		}
		if err := d.Finish(); err != nil {
			return none, err
		}
	}
	var out block.Split
	k := len(g.Fixed)
	if err := out.AddSample(m.Exact, 1, 1); err != nil {
		return none, err
	}
	if err := out.AddSample(m.Bytes, len(rows)-k, g.Population-k); err != nil {
		return none, err
	}
	return out, ctx.Err()
}
