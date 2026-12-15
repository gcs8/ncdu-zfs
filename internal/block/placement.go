package block

import (
	"cmp"
	"math"
	"math/bits"
	"math/rand/v2"
	"slices"
)

const Dnode = "DMU dnode"
const maxPlacementObjects = 32_000_000

// HasDataLeaves is shared with the pool-wide metadata traversal.
func HasDataLeaves(kind string) bool {
	switch kind {
	case File, Volume, "other uint8[]", "other uint64[]", "other ZAP":
		return true
	}
	return false
}

// Reservoirs keep a uniform sample without retaining a large object table.
// Separate deterministic streams keep a change in one group from reshuffling another.
type Reservoir struct {
	Type       string
	Population int
	Rows       []Object
	capacity   int
	rng        *rand.Rand
}

type Samples [5]Reservoir

func NewSamples() *Samples {
	s := &Samples{
		{Type: "dnodes", capacity: 1},
		{Type: "directories", capacity: 3000},
		{Type: "file_indirect", capacity: 300},
		{Type: "zvol_indirect", capacity: 1},
		{Type: "other", capacity: 300},
	}
	for i := range s {
		s[i].rng = rand.New(rand.NewPCG(42, uint64(i)))
	}
	return s
}

func (s *Samples) observe(o Object) {
	i := 4
	switch o.Kind {
	case Dnode:
		i = 0
	case Directory:
		i = 1
	case File:
		if o.Levels < 2 {
			return
		}
		i = 2
	case Volume:
		i = 3
	}
	g := &s[i]
	g.Population++
	if len(g.Rows) < g.capacity {
		g.Rows = append(g.Rows, o)
	} else if j := g.rng.IntN(g.Population); j < g.capacity {
		g.Rows[j] = o
	}
}

func (s *Samples) Sort() {
	for _, g := range s {
		slices.SortFunc(g.Rows, func(a, b Object) int { return cmp.Compare(a.ID, b.ID) })
	}
}

// Split counts allocated bytes per reference, not unique physical extents.
// Aggregate fields are derived after scaling the disjoint buckets.
type Split struct {
	Special int64 `json:"special"`
	Normal  int64 `json:"normal"`
	Before  int64 `json:"normal_before"`
	Since   int64 `json:"normal_since"`
	Unknown int64 `json:"normal_unknown"`
	Other   int64 `json:"other_vdev"`
	Total   int64 `json:"total"`
}

type Topology struct {
	Classes map[uint64]string
	Created uint64 // earliest active special; zero means unavailable
}

type Measurement struct {
	Topology
	Bytes Split
}

func (m *Measurement) add(p pointer, kind string, spill bool) {
	if p.hole || p.redacted || p.embedded || !spill && p.level == 0 && HasDataLeaves(kind) {
		return
	}
	// The streamed byte budget and parseBP's size bound keep raw sums in range.
	for _, a := range p.addresses[:p.copies] {
		n := int64(a.asize)
		switch m.Classes[a.top] {
		case "special":
			m.Bytes.Special += n
		case "normal":
			switch {
			case m.Created == 0:
				m.Bytes.Unknown += n
			case p.birth < m.Created:
				m.Bytes.Before += n
			default:
				m.Bytes.Since += n
			}
		default:
			m.Bytes.Other += n
		}
	}
}

// AddSample scales once per group, rounding each bucket to the nearest byte.
// Use a double-width product: even a representable estimate may overflow int64
// before division. A failed addition leaves the accumulated totals unchanged.
func (s *Split) AddSample(raw Split, sampled, population int) error {
	if sampled <= 0 || population < sampled {
		return ErrFrame
	}
	out := *s
	for _, v := range []struct {
		dst *int64
		n   int64
	}{
		{&out.Special, raw.Special}, {&out.Before, raw.Before}, {&out.Since, raw.Since},
		{&out.Unknown, raw.Unknown}, {&out.Other, raw.Other},
	} {
		hi, lo := bits.Mul64(uint64(v.n), uint64(population))
		if hi >= uint64(sampled) {
			return ErrLimit
		}
		q, rem := bits.Div64(hi, lo, uint64(sampled))
		if q > math.MaxInt64 {
			return ErrLimit
		}
		if rem*2 >= uint64(sampled) {
			q++
		}
		if q > uint64(math.MaxInt64-out.Total) {
			return ErrLimit
		}
		*v.dst += int64(q)
		out.Total += int64(q)
	}
	out.Normal = out.Before + out.Since + out.Unknown
	*s = out
	return nil
}
