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
	policy               string
	raidzOnly            bool
	likely               int64
	overlap              []metadataRow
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

type metadataRow struct{ avg, bytes int64 }

// Approximate dmu_write_policy with the root's redundant_metadata and
// copies=1. The type table does not identify individual object sets.
func metadataCopies(r zfs.TypeRow, policy string) int64 {
	for _, prefix := range []string{
		"object directory", "object array", "packed nvlist", "bpobj", "SPA ", "DSL ",
		"Pool properties", "persistent error log", "scan ", "DDT", "FDT",
	} {
		if strings.HasPrefix(r.Type, prefix) {
			return 3
		}
	}
	if r.Type == "other" {
		return 3
	}
	switch policy {
	case "most":
		if nonMetadata(r.Type) && r.Level == "L1" {
			return 1
		}
	case "some":
		if nonMetadata(r.Type) || r.Type == "DMU dnode" || r.Type == "ZFS directory" || r.Type == "System attributes" {
			return 1
		}
	case "none":
		return 1
	}
	return 2
}

func (r Range) clamp(n int64) int64 { return min(r.High, max(r.Low, n)) }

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
	case notSpecial:
		if high > maxUsed-p.excludedMax {
			return errCapacity
		}
		p.excludedMax += high
		p.excludedCount += phys
	case specialMetadata, possibleMetadata:
		if high > (maxUsed-p.metadata.High)/3 {
			return errCapacity
		}
		copies := metadataCopies(r, p.policy)
		if kind == specialMetadata {
			p.metadata.Low += min(2, copies) * low
		}
		if r.Type != "deferred free" {
			// Count may include embedded leaves even when PSIZE/512 is
			// large. On an all-RAIDZ source each physical copy needs
			// at least a data and a parity sector. Use that constraint
			// only for Likely: the actual source ashift can differ.
			if p.raidzOnly {
				phys = max(1, min(phys, r.ASize/(2*s*copies)))
			}
			one := max(low, phys*s)
			p.likely += copies * one
			p.overlap = append(p.overlap, metadataRow{(r.PSize + phys - 1) / phys, one})
		}
		p.oneCopy += high
		p.metadata.High += 3 * high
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
	return Range{max(n, c*floor), min(n+c*(s-512), c*roundup(2*b-512, s))}, nil
}

// For the boundary bucket estimate the number above T assuming an
// average excess of T/2. Inside a full bucket estimate half-sector
// padding for non-exact sizes. Neither assumption affects the bounds.
func likelyBucket(bucket zfs.Bucket, t, s int64, bounds Range) int64 {
	b, c, n := bucket.Size, bucket.Physical.Count, bucket.Physical.Size
	if b > t || bounds.Low == bounds.High {
		return bounds.Low
	}
	extra := n - c*b
	switch {
	case b == t:
		larger := min(c, (extra+b/4)/(b/2))
		return bounds.clamp((c - larger) * roundup(b, s))
	case b == s:
		return bounds.clamp(n + extra)
	default:
		return bounds.clamp(n + min(c, extra/512)*(s-512)/2)
	}
}

func (p mirrorPlan) size(hist []zfs.Bucket, t, priorLow int64) (Sizing, error) {
	var small Range
	var estimated, physical int64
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
		estimated += likelyBucket(b, t, p.sector, r)
		// Gate on guaranteed eligible histogram PSIZE, before rounding.
		if b.Size < t {
			physical += b.Physical.Size
		} else if b.Size == t {
			physical += r.Low / roundup(t, p.sector) * t
		}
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
	if small.High > maxUsed-p.metadata.High {
		return Sizing{}, errCapacity
	}
	used := Range{p.metadata.Low + small.Low, p.metadata.High + small.High}
	usable := Range{(4*used.Low + 2) / 3, (4*used.High + 2) / 3}
	result := Sizing{Threshold: t, Small: small, Used: used, Usable: usable,
		Mirror2: Range{2 * usable.Low, 2 * usable.High}, Mirror3: Range{3 * usable.Low, 3 * usable.High}}
	// Compare without multiplying a possibly large exclusion by 20.
	if t > 0 && p.excludedMax > 0 && p.excludedMax >= (physical+19)/20 {
		result.Reason = "zvol or other excluded blocks may account for at least 5% of eligible histogram bytes"
		return result, nil
	}
	for _, row := range p.overlap {
		if row.avg <= t {
			estimated -= row.bytes
		}
	}
	result.Likely = new(p.metadata.clamp(p.likely) + small.clamp(estimated))
	return result, nil
}
