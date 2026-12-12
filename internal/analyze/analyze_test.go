package analyze

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

func history(k int) *model.Dataset {
	d := &model.Dataset{Name: "tank", Props: model.Properties{}}
	for n := 1; n <= k; n++ {
		txg := int64(n)
		d.Snapshots = append(d.Snapshots, &model.Snapshot{
			Bookmark: model.Bookmark{Name: "tank@" + strconv.Itoa(n), CreateTXG: &txg},
			UserRefs: new(int64),
		})
	}
	return d
}

func TestBlockOwnership(t *testing.T) {
	d := history(4)
	d.Props["usedbysnapshots"] = model.Property{Value: "100"}
	// A block survives until its last owner goes away, including the live head.
	blocks := []struct {
		size   int64
		owners string
	}{{5, "1"}, {25, "12"}, {60, "234"}, {10, "4"}, {80, "34H"}}
	dry := func(_ context.Context, ds, first, last string) (int64, error) {
		if ds != "tank" || first != "1" {
			t.Fatal("not an oldest prefix")
		}
		n, _ := strconv.Atoi(last)
		var freed int64
		for _, b := range blocks {
			if strings.Trim(b.owners, "1234"[:n]) == "" {
				freed += b.size
			}
		}
		return freed, nil
	}
	c, err := Reclaim(t.Context(), d, dry, Options{Target: 30})
	if err != nil || c.Minimum.N != 2 || *c.Gap != 0 || len(c.Points) != 4 {
		t.Fatalf("%+v %v", c, err)
	}
	for j, want := range []int64{5, 25, 0, 70} {
		if *c.Points[j].Marginal != want {
			t.Errorf("wrong attribution: %+v", c.Points[j])
		}
	}
	*d.Snapshots[2].UserRefs = 1
	c, err = Reclaim(t.Context(), d, dry, Options{Target: 31})
	if err != nil || len(c.Points) != 2 || c.Minimum != nil || !strings.Contains(c.Blocker, "hold") || c.Gap != nil {
		t.Fatalf("crossed hold: %+v %v", c, err)
	}
}

func TestSampledTarget(t *testing.T) {
	d := history(1025)
	calls := 0
	dry := func(_ context.Context, _, _, last string) (int64, error) {
		calls++
		n, _ := strconv.ParseInt(last, 10, 64)
		if n >= 800 {
			n += 10000
		}
		return n, nil
	}
	c, err := Reclaim(t.Context(), d, dry, Options{Target: 301, Budget: 24, Threshold: 500})
	if err != nil {
		t.Fatal(err)
	}
	if calls > 24 || len(c.Points) != calls || c.Minimum.N != 301 || c.Points[0].N != 1 || c.Points[calls-1].N != 1025 {
		t.Fatalf("lost target or exceeded budget: %+v", c)
	}
	for _, p := range c.Points {
		if p.N == 800 && p.Marginal != nil && *p.Marginal == 10001 {
			return
		}
	}
	t.Fatal("large jump was not resolved")
}

func TestUnknownSpaceAndAllocationOverhead(t *testing.T) {
	p := model.Properties{
		"used":            {Value: "100"},
		"logicalused":     {Value: "60"},
		"usedbydataset":   {Value: "70"},
		"usedbysnapshots": {Value: "20"},
		"usedbychildren":  {Value: "0"},
	}
	d := &model.Dataset{Props: p}
	compress := func() Compression { return ReservationCache{}.Compress(d) }
	if Breakdown(p).Gap != nil || compress().Physical != nil {
		t.Fatal("missing reservation treated as zero")
	}
	p["usedbyrefreservation"] = model.Property{Value: "12"}
	c := compress()
	if *Breakdown(p).Gap != -2 || *c.Physical != 88 || c.Saved != nil || *c.Overhead != 28 {
		t.Fatal("hidden space mismatch or reservation counted as overhead")
	}
	d.Children = []*model.Dataset{{Props: model.Properties{
		"used": {Value: "0"}, "usedbyrefreservation": {Value: "0"},
	}}}
	if compress().Physical != nil {
		t.Fatal("missing child reservation treated as zero")
	}
}

func TestSpecialSizing(t *testing.T) {
	// Two tiny blocks need two sectors; the 4K bucket already uses
	// more than a sector. The 8K bucket must not contribute at 4K.
	hist := []zfs.Bucket{
		{Size: 512, Physical: zfs.Distribution{Count: 2, Size: 1024}},
		{Size: 4096, Physical: zfs.Distribution{Count: 1, Size: 5120}},
		{Size: 8192, Physical: zfs.Distribution{Count: 1, Size: 8192}},
	}
	s, err := sizeSpecial(hist, 4096, 12, 4096)
	if err != nil || s.Small != 13312 || s.Used != (Range{13312, 17408}) ||
		s.Usable != (Range{17750, 23211}) || s.Mirror2 != (Range{35500, 46422}) || s.Mirror3 != (Range{53250, 69633}) {
		t.Fatal(s, err)
	}
	s, err = sizeSpecial(hist, 4096, 12, 0)
	if err != nil || s.Usable != (Range{5462, 5462}) {
		t.Fatal(s, err)
	}
}
