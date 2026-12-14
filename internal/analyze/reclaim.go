package analyze

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/gcs8/ncdu-zfs/internal/model"
)

const maxReclaimWorkers = 3

type DryRun func(ctx context.Context, dataset, first, last string) (int64, error)

type Options struct {
	Exact      bool
	SearchOnly bool // bisect to a target without refining unrelated jumps
	Target     int64
	Budget     int // sampled mode only
	Threshold  int64
}

type Point struct {
	N        int    `json:"n"`
	Snapshot string `json:"snapshot"`
	Unique   *int64 `json:"unique"`
	Reclaim  int64  `json:"reclaim"`
	Marginal *int64 `json:"marginal"` // nil across a sampling gap
}

type Curve struct {
	Dataset         string  `json:"dataset"`
	Total           int     `json:"total"`
	Sampled         bool    `json:"sampled"`
	Points          []Point `json:"points"`
	Blocker         string  `json:"blocker,omitempty"`
	UsedBySnapshots *int64  `json:"usedbysnapshots"`
	Gap             *int64  `json:"gap"` // usedbysnapshots - C(K), only for a full range
	Target          int64   `json:"target,omitempty"`
	Minimum         *Point  `json:"minimum,omitempty"`
}

// Blocker returns the reason a snapshot cannot be included in a dry run.
func Blocker(s *model.Snapshot) string {
	var reasons []string
	if len(s.Clones) > 0 {
		reasons = append(reasons, "clones: "+strings.Join(s.Clones, ", "))
	}
	switch {
	case s.UserRefs == nil:
		reasons = append(reasons, "unknown hold count")
	case *s.UserRefs == 1:
		reasons = append(reasons, "1 user hold")
	case *s.UserRefs > 1:
		reasons = append(reasons, fmt.Sprintf("%d user holds", *s.UserRefs))
	}
	return strings.Join(reasons, "; ")
}

func Reclaim(ctx context.Context, d *model.Dataset, run DryRun, opt Options) (Curve, error) {
	snaps := d.Snapshots
	c := Curve{
		Dataset:         d.Name,
		Total:           len(snaps),
		Target:          opt.Target,
		UsedBySnapshots: d.Props.Number("usedbysnapshots"),
		Points:          []Point{},
	}
	for j, s := range snaps {
		if s.CreateTXG == nil {
			return c, fmt.Errorf("%s: unknown createtxg", s.Name)
		}
		if reason := Blocker(s); reason != "" {
			c.Blocker = s.Name + ": " + reason
			snaps = snaps[:j]
			break
		}
	}
	k := len(snaps)
	if k == 0 {
		if c.Total == 0 {
			c.Gap = c.UsedBySnapshots
		}
		return c, ctx.Err()
	}
	// Within this immutable dataset and fixed first snapshot, each N names
	// exactly one range. Target search and sampling share the same dry runs.
	values := map[int]int64{0: 0}
	probeMany := func(points []int) error {
		var todo []int
		seen := make(map[int]bool, len(points))
		for _, n := range points {
			if _, ok := values[n]; ok || seen[n] {
				continue
			}
			seen[n] = true
			todo = append(todo, n)
		}
		if len(todo) == 0 {
			return ctx.Err()
		}
		if len(todo) == 1 {
			if err := ctx.Err(); err != nil {
				return err
			}
			v, err := run(ctx, d.Name, snaps[0].ShortName(), snaps[todo[0]-1].ShortName())
			if err != nil {
				return fmt.Errorf("oldest %d: %w", todo[0], err)
			}
			values[todo[0]] = v
			return nil
		}
		bctx, cancel := context.WithCancel(ctx)
		defer cancel()
		vals := make([]int64, len(todo))
		errs := make([]error, len(todo))
		sem := make(chan struct{}, maxReclaimWorkers)
		var wg sync.WaitGroup
		for i, n := range todo {
			select {
			case <-bctx.Done():
				errs[i] = bctx.Err()
				continue
			case sem <- struct{}{}:
			}
			if err := bctx.Err(); err != nil {
				<-sem
				errs[i] = err
				continue
			}
			wg.Add(1)
			go func(idx, n int) {
				defer wg.Done()
				defer func() { <-sem }()
				v, err := run(bctx, d.Name, snaps[0].ShortName(), snaps[n-1].ShortName())
				if err != nil {
					errs[idx] = fmt.Errorf("oldest %d: %w", n, err)
					cancel()
					return
				}
				vals[idx] = v
			}(i, n)
		}
		wg.Wait()
		var firstCancel error
		for _, err := range errs {
			if err == nil {
				continue
			}
			if !errors.Is(err, context.Canceled) {
				return err
			}
			if firstCancel == nil {
				firstCancel = err
			}
		}
		if firstCancel != nil {
			return firstCancel
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		for i, n := range todo {
			values[n] = vals[i]
		}
		return nil
	}
	if k == 1 || !opt.SearchOnly && (k <= 64 || opt.Exact) {
		all := make([]int, k)
		for n := range k {
			all[n] = n + 1
		}
		if err := probeMany(all); err != nil {
			return c, err
		}
	} else if err := sample(k, opt, values, probeMany); err != nil {
		return c, err
	}
	c.Sampled = len(values)-1 < k
	prev := int64(0)
	for _, n := range slices.Sorted(maps.Keys(values)) {
		if n == 0 {
			continue
		}
		v := values[n]
		if v < prev {
			return c, fmt.Errorf("reclaim decreased at N=%d; refresh the inventory", n)
		}
		prev = v
		s := snaps[n-1]
		p := Point{N: n, Snapshot: s.Name, Unique: s.Used, Reclaim: v}
		if before, ok := values[n-1]; ok {
			m := v - before
			p.Marginal = &m
		}
		c.Points = append(c.Points, p)
		if opt.Target > 0 && v >= opt.Target && c.Minimum == nil {
			c.Minimum = &p
		}
	}
	if k == c.Total {
		c.Gap = difference(c.UsedBySnapshots, &prev)
	}
	return c, nil
}

// Begin with a linear grid. Resolve the target exactly before spending
// remaining calls bisecting the largest jumps.
func sample(k int, opt Options, values map[int]int64, probeMany func([]int) error) error {
	budget := opt.Budget
	if budget <= 0 {
		budget = 64
	}
	if budget < 2 {
		return fmt.Errorf("sampling needs at least two calls")
	}
	intervals := min(8, budget-1)
	if opt.SearchOnly {
		intervals = 1
	}
	grid := make([]int, intervals+1)
	for j := 0; j <= intervals; j++ {
		grid[j] = 1 + j*(k-1)/intervals
	}
	if err := probeMany(grid); err != nil {
		return err
	}
	threshold := opt.Threshold
	if threshold <= 0 {
		threshold = max(1<<20, values[k]/64)
	}
	type jump struct {
		lo, mid int
		delta   int64
	}
	for {
		var targetMid int
		var jumps []jump
		points := slices.Sorted(maps.Keys(values))
		for i, hi := range points[1:] {
			lo := points[i]
			if hi == lo+1 {
				continue
			}
			if values[lo] < opt.Target && opt.Target <= values[hi] {
				if len(values)-1 >= budget {
					return fmt.Errorf("sampling budget exhausted resolving target; use --exact")
				}
				targetMid = (lo + hi) / 2
				break
			}
			if delta := values[hi] - values[lo]; !opt.SearchOnly && delta > threshold {
				jumps = append(jumps, jump{lo: lo, mid: (lo + hi) / 2, delta: delta})
			}
		}
		if targetMid != 0 {
			if err := probeMany([]int{targetMid}); err != nil {
				return err
			}
			continue
		}
		remaining := budget - (len(values) - 1)
		if len(jumps) == 0 || remaining <= 0 {
			break
		}
		slices.SortFunc(jumps, func(a, b jump) int {
			return cmp.Or(cmp.Compare(b.delta, a.delta), cmp.Compare(a.lo, b.lo))
		})
		take := min(maxReclaimWorkers, remaining, len(jumps))
		batch := make([]int, take)
		for i := range take {
			batch[i] = jumps[i].mid
		}
		if err := probeMany(batch); err != nil {
			return err
		}
	}
	return nil
}
