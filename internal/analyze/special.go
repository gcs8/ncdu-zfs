package analyze

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

type destination int

const (
	specialMetadata  destination = iota
	possibleMetadata             // other and deferred frees
	fileData
	notSpecial
)

type mirrorPlan struct {
	sector               int64
	metadata             Range // Includes metadata ditto copies, but no RAIDZ overhead.
	oneCopy              int64 // Maximum metadata overlap with the physical histogram.
	fileMax, excludedMax int64
	excludedCount        int64
}

// Leave room for ceil(used / 0.75) and a three-way mirror.
const maxUsed = math.MaxInt64 / 4

var errCapacity = errors.New("special vdev estimate exceeds sizing range")

func roundup(n, sector int64) int64 { return (n + sector - 1) / sector * sector }

// MOS blocks always have three copies. Dataset blocks may have only
// one: neither the root policy nor today's settings describe old blocks.
func minCopies(name string) int64 {
	for _, prefix := range []string{
		"object directory", "object array", "packed nvlist", "bpobj", "SPA ", "DSL ",
		"Pool properties", "persistent error log", "scan ", "DDT", "FDT",
		"snapshot refcount tags", "deduplicated block", "dedup ditto",
	} {
		if strings.HasPrefix(name, prefix) {
			return 3
		}
	}
	return 1
}

// Type totals have no individual sizes. At least the aggregate PSIZE
// needs space. Don't charge every counted object a sector on the low
// side: embedded blocks can contribute to Count without taking space.
// On the high side each physical block can waste up to S-512 bytes.
func (p *mirrorPlan) account(r zfs.TypeRow, kind destination) error {
	if r.PSize == 0 {
		return nil
	}
	s := p.sector
	phys := min(r.Count, r.PSize/512)
	if r.PSize > maxUsed || phys > (maxUsed-r.PSize)/s {
		return errCapacity
	}
	low := roundup(r.PSize, s)
	high := (r.PSize + phys*(s-512)) / s * s
	if high < low || phys == 0 {
		return fmt.Errorf("invalid PSIZE or count for %q", r.Type)
	}
	switch kind {
	case fileData:
		if high > maxUsed-p.fileMax {
			return errCapacity
		}
		p.fileMax += high
	case specialMetadata, possibleMetadata:
		if high > (maxUsed-p.metadata.High)/3 {
			return errCapacity
		}
		if kind == specialMetadata {
			p.metadata.Low += minCopies(r.Type) * low
		}
		p.metadata.High += 3 * high
		// Pending frees may be from any class. Exclude them once at
		// the threshold cap, not again as live metadata overlap.
		if r.Type != "deferred free" {
			p.oneCopy += high
			return nil
		}
		fallthrough
	case notSpecial:
		if high > maxUsed-p.excludedMax {
			return errCapacity
		}
		p.excludedMax += high
		p.excludedCount += phys
	}
	return nil
}

// Physical buckets are floors. At the boundary only exact T qualifies.
// Each larger block consumes between 512 and T-512 bytes of the excess
// above C*T, so bound the number of larger blocks in both directions.
func bucketBytes(bucket zfs.Bucket, t, s int64) (Range, error) {
	b, c, n := bucket.Size, bucket.Physical.Count, bucket.Physical.Size
	if b > t {
		return Range{}, nil
	}
	if b < 512 || b > 128<<10 || c > maxUsed/(2*b+s) || n < c*b || n > c*(2*b-512) || n%512 != 0 {
		return Range{}, fmt.Errorf("invalid PSIZE bucket %d", b)
	}
	floor := roundup(b, s)
	if b == t && b > 512 {
		extra := n - c*b
		maxExtra := b - 512
		leastLarger := (extra + maxExtra - 1) / maxExtra
		return Range{max(0, c-extra/512) * floor, (c - leastLarger) * floor}, nil
	}
	// Both endpoints describe whole sectors; round inward.
	low := max(roundup(n, s), c*floor)
	high := min((n+c*(s-512))/s*s, c*roundup(2*b-512, s))
	return Range{low, high}, nil
}

func (p mirrorPlan) size(hist []zfs.Bucket, t, priorLow, copies int64) (Sizing, error) {
	var small Range
	for _, b := range hist {
		r, err := bucketBytes(b, t, p.sector)
		if err != nil {
			return Sizing{}, err
		}
		if r.High > maxUsed-small.High {
			return Sizing{}, errCapacity
		}
		small.Low += r.Low
		small.High += r.High
	}
	// The histogram includes one PSIZE per reference, not the extra
	// metadata copies. It cannot identify which buckets contain zvols.
	excluded := p.excludedMax
	// Even if all excluded blocks fit T, each takes at most roundup(T,S).
	if per := roundup(t, p.sector); per > 0 && p.excludedCount <= excluded/per {
		excluded = p.excludedCount * per
	}
	// A larger threshold can loosen the exclusion bound, but cannot
	// disqualify file blocks already guaranteed at a lower threshold.
	small.Low = max(priorLow, small.Low-excluded-p.oneCopy)
	small.High = min(small.High, p.fileMax)
	if small.Low > small.High {
		return Sizing{}, fmt.Errorf("histogram exceeds plain-file L0 footprint")
	}
	// PSIZE counts each file block once. Only the data upper bound
	// scales with the largest filesystem copies setting.
	if small.High > (maxUsed-p.metadata.High)/copies {
		return Sizing{}, errCapacity
	}
	small.High *= copies
	used := Range{p.metadata.Low + small.Low, p.metadata.High + small.High}
	usable := Range{(4*used.Low + 2) / 3, (4*used.High + 2) / 3}
	return Sizing{Threshold: t, Small: small, Used: used, Usable: usable,
		Mirror2: Range{2 * usable.Low, 2 * usable.High}, Mirror3: Range{3 * usable.Low, 3 * usable.High}}, nil
}
