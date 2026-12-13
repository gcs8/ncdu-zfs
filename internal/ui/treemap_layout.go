package ui

import (
	"cmp"
	"image"
	"math"
	"slices"
	"sort"
)

// Each tile owns its border, a name line and a size line.
const tileW, tileH = 15, 4

type tile struct {
	row     int // list cursor, including 0 for the parent's residual
	size    int64
	smaller int // a rollup keeps a real cursor for Tab / Enter
	box     image.Rectangle
}

// layout consumes the positive weights in list order. Choose the smallest
// rows to fold by size, not by their position in the user's sort.
func layout(items []tile, w, h, at int) []tile {
	if w <= 0 || h <= 0 || len(items) == 0 {
		return nil
	}
	var total float64
	for _, t := range items {
		total += float64(t.size)
	}
	capacity := max(1, (w/tileW)*(h/tileH))
	minSize := total * (tileW * tileH) / (float64(w) * float64(h))
	slices.SortFunc(items, func(a, b tile) int { return cmp.Or(cmp.Compare(b.size, a.size), cmp.Compare(a.row, b.row)) })
	keep := min(capacity, len(items))
	for keep > 0 && float64(items[keep-1].size) < minSize {
		keep--
	}
	// When no individual row earns a label, use up to half the slots
	// for the largest rows, leaving room for the combined tail.
	if keep == 0 && capacity > 1 {
		keep = min(capacity/2, len(items))
	}
	var groupWeight float64
	// A single small row can use the reserved slot under its own name.
	if keep < len(items)-1 || len(items) > capacity {
		keep = min(keep, capacity-1)
		tail := items[keep:]
		group := tile{row: tail[0].row, smaller: len(tail)}
		for _, t := range tail {
			if t.row == at {
				group.row = at
			}
			groupWeight += float64(t.size)
			if group.size < 0 || group.size > math.MaxInt64-t.size {
				group.size = -1 // cannot display the sum as an int64 byte count
			} else {
				group.size += t.size
			}
		}
		items = append(items[:keep], group)
	}
	slices.SortFunc(items, func(a, b tile) int { return cmp.Or(cmp.Compare(a.smaller, b.smaller), cmp.Compare(a.row, b.row)) })
	// Prefixes let even very skewed splits find the half-weight boundary
	// without repeatedly scanning the remainder.
	sums := make([]float64, len(items)+1)
	for i, t := range items {
		weight := float64(t.size)
		if t.smaller > 0 {
			weight = groupWeight
		}
		sums[i+1] = sums[i] + weight
	}
	sliceTiles(items, sums, image.Rect(0, 0, w, h))
	return items
}

// Binary slice-and-dice. Split the longer axis in label units near half
// the weight. Round the first span to nearest (ties up); its sibling owns
// the exact remainder. Reserve enough complete label slots on each side.
func sliceTiles(items []tile, sums []float64, box image.Rectangle) {
	n := len(items)
	if n == 1 {
		items[0].box = box
		return
	}
	span, unit, across := box.Dx(), tileW, box.Dy()/tileH
	vertical := box.Dx()/tileW >= across
	if !vertical {
		span, unit, across = box.Dy(), tileH, box.Dx()/tileW
	}
	total := sums[n] - sums[0]
	i := sort.Search(n, func(j int) bool { return sums[j]+sums[j+1] >= sums[0]+sums[n] })
	i = max(1, min(n-1, i))
	need := func(count int) int { return ((count + across - 1) / across) * unit }
	if need(i)+need(n-i) > span {
		// A partly occupied strip on both sides would waste a slot.
		i = max(across, i/across*across)
	}
	cut := int(math.Round(float64(span) * ((sums[i] - sums[0]) / total)))
	cut = max(need(i), min(span-need(n-i), cut))
	a, b := box, box
	if vertical {
		a.Max.X = box.Min.X + cut
		b.Min.X = a.Max.X
	} else {
		a.Max.Y = box.Min.Y + cut
		b.Min.Y = a.Max.Y
	}
	sliceTiles(items[:i], sums[:i+1], a)
	sliceTiles(items[i:], sums[i:], b)
}
