package analyze

import (
	"math"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/model"
)

// Capacity is an estimate for normal-class capacity, not an explanation
// of actual ALLOC. Kernel inventory cannot tell us the block mix, current
// slop tunables, embedded log size or individual vdev sector sizes.
type Capacity struct {
	Raw, Top, Deflated, Slop int64
	// Parity and padding in the 128 KiB model, scaled over top-level SIZE.
	Parity, Padding int64
}

// Match vdev_raidz_asize and vdev_set_deflate_ratio for a 128 KiB record.
func raidz(width, parity, shift int64) (data, check, pad int64) {
	data = (128 << 10) >> shift
	cols := width - parity
	check = parity * ((data + cols - 1) / cols)
	pad = (parity + 1 - (data+check)%(parity+1)) % (parity + 1)
	return
}

func NormalCapacity(p *model.Pool) *Capacity {
	var c Capacity
	leafOnly := false
	for _, v := range p.Vdevs {
		if v.Class != "normal" {
			continue
		}
		if v.Size == nil || *v.Size <= 0 || *v.Size > math.MaxInt64-c.Top {
			return nil
		}
		size := *v.Size
		c.Top += size
		leaves := v.Children
		if len(leaves) == 0 {
			leaves = []*model.Vdev{v}
		}
		for _, l := range leaves {
			if l.Size == nil || len(l.Children) != 0 || *l.Size <= 0 || *l.Size > math.MaxInt64-c.Raw {
				return nil
			}
			c.Raw += *l.Size
		}
		kind, _, _ := strings.Cut(v.Name, "-")
		switch kind {
		case "raidz1", "raidz2", "raidz3":
			parity := int64(kind[5] - '0')
			shift := p.Props.Number("ashift")
			if shift == nil || *shift < 9 || *shift > 16 || int64(len(v.Children)) <= parity {
				return nil
			}
			d, q, pad := raidz(int64(len(v.Children)), parity, *shift)
			n := d + q + pad
			c.Parity += size/n*q + size%n*q/n
			c.Padding += size/n*pad + size%n*pad/n
			ratio := (128 << 10) / (n << (*shift - 9))
			if ratio == 0 {
				return nil
			}
			c.Deflated += size / 512 * ratio
		case "mirror":
			if len(v.Children) < 2 {
				return nil
			}
			c.Deflated += size
		default:
			if len(v.Children) != 0 || strings.HasPrefix(kind, "draid") || kind == "indirect" || strings.HasPrefix(kind, "raidz") {
				return nil
			}
			leafOnly = true
			c.Deflated += size
		}
	}
	// For a direct disk, -vp prints the leaf size including reserved ends.
	// Use the pool's allocator SIZE only when all capacity is normal class.
	if leafOnly {
		if p.Size == nil || *p.Size <= 0 || *p.Size > c.Top {
			return nil
		}
		for _, v := range p.Vdevs {
			if v.AuxiliaryClass() == "" && v.Class != "normal" && v.Class != "logs" {
				return nil
			}
		}
		if c.Deflated != c.Top {
			return nil
		}
		c.Top, c.Deflated = *p.Size, *p.Size
	}
	if c.Top == 0 || c.Raw < c.Top {
		return nil
	}
	// Default policy, normal class only; no embedded-log discount.
	c.Slop = max(min(c.Deflated>>5, 128<<30), min(c.Deflated/2, 128<<20))
	return &c
}
