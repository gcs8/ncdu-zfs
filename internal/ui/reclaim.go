package ui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"math/bits"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

// Percentages use exact rational arithmetic and round up to a whole byte.
// avail+X requests an increment, not a final absolute availability.
func parseTarget(text string, used *int64) (int64, error) {
	s := strings.TrimSpace(strings.ToLower(text))
	if percent, ok := strings.CutSuffix(s, "%"); ok {
		if used == nil || *used <= 0 {
			return 0, fmt.Errorf("percentage needs positive snapshot space")
		}
		if len(percent) > 32 || strings.Trim(percent, "0123456789.") != "" {
			return 0, fmt.Errorf("invalid percentage")
		}
		p, ok := new(big.Rat).SetString(percent)
		if !ok || p.Sign() <= 0 || p.Cmp(big.NewRat(100, 1)) > 0 {
			return 0, fmt.Errorf("percentage must be above 0 and at most 100")
		}
		p.Mul(p, big.NewRat(*used, 100))
		n, rem := new(big.Int), new(big.Int)
		n.QuoRem(p.Num(), p.Denom(), rem)
		return n.Int64() + int64(rem.Sign()), nil
	}
	n, err := zfs.ParseSize(strings.TrimPrefix(s, "avail+"))
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("enter a positive size, percentage or avail+size")
	}
	return n, nil
}

// Inclusive, zero-based indices always refer to creation order, never display order.
type span struct{ first, last int }

func contiguous(marks map[int]bool) (span, bool) {
	r := span{first: -1}
	for i := range marks {
		if r.first < 0 || i < r.first {
			r.first = i
		}
		r.last = max(i, r.last)
	}
	return r, r.first >= 0 && r.last-r.first+1 == len(marks)
}

// ZFS expands % by TXG, not by list position. Do not offer a command
// unless its expansion agrees with the selection, including tied endpoints.
func (r span) validate(snaps []*model.Snapshot) (*model.Snapshot, error) {
	if r.first < 0 || r.last < r.first || r.last >= len(snaps) {
		return nil, fmt.Errorf("invalid snapshot range")
	}
	for _, s := range snaps {
		if s.CreateTXG == nil {
			return nil, fmt.Errorf("unknown createtxg for %s; refresh before measuring", s.Name)
		}
	}
	lo, hi := *snaps[r.first].CreateTXG, *snaps[r.last].CreateTXG
	mismatch := false
	for i, s := range snaps {
		inside := lo <= *s.CreateTXG && *s.CreateTXG <= hi
		if inside {
			if reason := analyze.Blocker(s); reason != "" {
				return s, fmt.Errorf("blocked at @%s: %s", s.ShortName(), reason)
			}
		}
		if inside != (i >= r.first && i <= r.last) {
			mismatch = true
		}
	}
	if mismatch {
		return nil, fmt.Errorf("TXG range differs from highlighted snapshots; refresh and reselect")
	}
	return nil, nil
}

type rangeKey struct{ dataset, first, last string }
type curveKey struct {
	rangeKey
	exact bool
}

func keyFor(d *model.Dataset, r span) (rangeKey, bool) {
	a, b := d.Snapshots[r.first].GUID, d.Snapshots[r.last].GUID
	return rangeKey{d.Name, a, b}, a != "" && b != "" && a != "-" && b != "-"
}

// The runner token serializes access. Refresh swaps in a fresh cache, so
// even a late completion cannot populate another inventory's results.
// mu protects concurrent dry-run probes within one Reclaim invocation.
type reclaimCache struct {
	mu     sync.Mutex
	ranges map[rangeKey]int64
	curves map[curveKey]*analyze.Curve
}

func newCache() *reclaimCache {
	return &reclaimCache{ranges: make(map[rangeKey]int64), curves: make(map[curveKey]*analyze.Curve)}
}

// Before any dry run, observed command latency provides a rough baseline.
type timingRunner struct {
	runner.Runner
	total, count atomic.Int64
}

func (t *timingRunner) Run(ctx context.Context, a []string) (runner.Result, error) {
	r, err := t.Runner.Run(ctx, a)
	if err == nil && r.Duration > 0 {
		t.total.Add(int64(r.Duration))
		t.count.Add(1)
	}
	return r, err
}

func (t *timingRunner) Unwrap() runner.Runner { return t.Runner }

func (t *timingRunner) average() time.Duration {
	return time.Duration(t.total.Load()) / time.Duration(max(t.count.Load(), 1))
}

type progress struct {
	planned       int
	upper         bool
	calls, cached atomic.Int64
	elapsed       atomic.Int64 // cumulative probe duration in nanoseconds
}

func prefix(d *model.Dataset) int {
	for j, s := range d.Snapshots {
		if analyze.Blocker(s) != "" {
			return j
		}
	}
	return len(d.Snapshots)
}

func plan(d *model.Dataset, exact bool, target int64, marked bool) *progress {
	if marked {
		return &progress{planned: 1}
	}
	k := prefix(d)
	if target > 0 && k > 1 {
		return &progress{planned: min(k, 2+bits.Len(uint(k-2))), upper: true}
	}
	if !exact && k > 64 {
		return &progress{planned: 64, upper: true}
	}
	return &progress{planned: k}
}

func (p *progress) status() string {
	count := fmt.Sprint(p.planned)
	if p.upper {
		count = "≤" + count
	}
	hits := p.cached.Load()
	if hits > int64(p.planned) {
		return fmt.Sprintf("Cached curve · %d points", hits)
	}
	return fmt.Sprintf("Dry runs %d/%s  ·  %d cached  ·  Esc cancel", p.calls.Load()+hits, count, hits)
}

// Only the background command touches the cache or calls ZFS. Stage probe
// results per measurement and publish only after validation and checks pass.
func (cache *reclaimCache) measure(ctx context.Context, c zfs.Collector, d *model.Dataset, opt analyze.Options, marked *span, p *progress) result {
	out := result{job: ctx}
	snaps := d.Snapshots
	var stageMu sync.Mutex
	staged := make(map[rangeKey]int64)
	probe := func(pctx context.Context, r span) (int64, error) {
		key, ok := keyFor(d, r)
		if ok {
			cache.mu.Lock()
			v, found := cache.ranges[key]
			cache.mu.Unlock()
			if !found {
				stageMu.Lock()
				v, found = staged[key]
				stageMu.Unlock()
			}
			if found {
				p.cached.Add(1)
				return v, nil
			}
		}
		start := time.Now()
		n, err := c.DryRun(pctx, d.Name, snaps[r.first].ShortName(), snaps[r.last].ShortName())
		if err != nil {
			return 0, err
		}
		p.elapsed.Add(int64(time.Since(start)))
		p.calls.Add(1)
		if ok {
			stageMu.Lock()
			staged[key] = n
			stageMu.Unlock()
		}
		return n, nil
	}
	if marked != nil {
		if blocked, err := marked.validate(snaps); err != nil {
			out.err = err
			if blocked != nil {
				extra, tagErr := holdDetail(ctx, c, blocked)
				out.err = errors.Join(fmt.Errorf("%w%s", err, extra), tagErr)
			}
			return out
		}
		n, err := probe(ctx, *marked)
		if err != nil {
			out.err = err
			return out
		}
		if err := ctx.Err(); err != nil {
			out.err = err
			return out
		}
		cache.mu.Lock()
		maps.Copy(cache.ranges, staged)
		cache.mu.Unlock()
		out.freed = &n
		return out
	}
	k := prefix(d)
	key := curveKey{exact: opt.Exact}
	var valid bool
	if k > 0 {
		key.rangeKey, valid = keyFor(d, span{0, k - 1})
	}
	cache.mu.Lock()
	saved := cache.curves[key]
	cache.mu.Unlock()
	if valid && saved != nil && (!saved.Sampled || saved.Target == opt.Target) {
		// A full curve answers every new target without dropping known held values.
		curve := *saved
		curve.Target, curve.Minimum = opt.Target, nil
		if opt.Target > 0 {
			for j, point := range curve.Points {
				if point.Reclaim >= opt.Target {
					curve.Minimum = &curve.Points[j]
					break
				}
			}
		}
		out.curve = &curve
		p.cached.Store(int64(len(curve.Points)))
		return out
	}
	// Reclaim supplies short names. Bind them back to immutable snapshot GUIDs.
	indices := make(map[string]int, k)
	for i, s := range snaps[:k] {
		indices[s.ShortName()] = i
	}
	curve, err := analyze.Reclaim(ctx, d, func(pctx context.Context, _, _, last string) (int64, error) {
		return probe(pctx, span{0, indices[last]})
	}, opt)
	if err != nil {
		out.err = err
		return out
	}
	if k < len(snaps) {
		extra, err := holdDetail(ctx, c, snaps[k])
		if err != nil {
			out.err = err
			return out
		}
		curve.Blocker += extra
	}
	if err := ctx.Err(); err != nil {
		out.err = err
		return out
	}
	cache.mu.Lock()
	maps.Copy(cache.ranges, staged)
	if valid {
		cache.curves[key] = &curve
	}
	cache.mu.Unlock()
	out.curve = &curve
	return out
}

func holdDetail(ctx context.Context, c zfs.Collector, s *model.Snapshot) (string, error) {
	if s.UserRefs == nil || *s.UserRefs == 0 {
		return "", nil
	}
	tags, err := c.HoldTags(ctx, s.Name)
	if errors.Is(err, runner.ErrTransport) || errors.Is(err, runner.ErrRecord) {
		return "", err
	}
	if err != nil || len(tags) == 0 {
		return " (tags unavailable)", nil
	}
	return " [" + strings.Join(tags, ", ") + "]", nil
}
