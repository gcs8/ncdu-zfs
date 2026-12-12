package zfs

import (
	"testing"

	"github.com/gcs8/ncdu-zfs/internal/model"
)

func TestVdevClasses(t *testing.T) {
	trees, err := ParseVdevs([]byte(`NAME FREE SIZE ALLOC HEALTH ALTROOT
tank 40 80 40 ONLINE -
  raidz1-0 30 60 30 ONLINE
special - - - -
  mirror-1 10 20 10 ONLINE
    a - 20 - ONLINE
    b - 20 - ONLINE
dedup - - - -
  dedup0 2 4 2 ONLINE
cache - - - -
  cache0 - 4 - ONLINE
spare - - - -
  c - 20 - AVAIL
next pool 1 2 1 ONLINE -
  /mnt/file vdev 1 2 1 ONLINE
`), []*model.Pool{{Name: "tank"}, {Name: "next pool"}})
	if err != nil {
		t.Fatal(err)
	}
	mirror := trees["tank"][1]
	if *mirror.Size != 20 ||
		*mirror.Allocated != 10 ||
		mirror.Children[1].Class != "special" ||
		mirror.Children[0].Allocated != nil ||
		trees["tank"][2].Class != "dedup" || trees["tank"][3].Class != "cache" ||
		len(trees["next pool"]) != 1 || trees["next pool"][0].Class != "normal" ||
		trees["next pool"][0].Name != "/mnt/file vdev" || trees["next pool"][0].Health != "ONLINE" {
		t.Fatal("misattributed allocation")
	}
}

func TestVdevPoolNames(t *testing.T) {
	for _, tc := range []struct{ name, values string }{
		{"cache", "- - - UNAVAIL -"},
		{"special", "- - - UNAVAIL -"},
		{"NAME ALLOC", "80 40 40 ONLINE -"},
		{"lab pool", "80 40 40 ONLINE /alt root"},
	} {
		data := "NAME SIZE ALLOC FREE HEALTH ALTROOT\n" + tc.name + " " + tc.values + "\n  disk 80 40 40 ONLINE\n"
		trees, err := ParseVdevs([]byte(data), []*model.Pool{{Name: "lab"}, {Name: tc.name}})
		if err != nil || len(trees[tc.name]) != 1 || trees[tc.name][0].Class != "normal" {
			t.Errorf("pool %q: %v, %v", tc.name, trees, err)
		}
	}
}

func TestSnapshotGraph(t *testing.T) {
	props, err := ParseProperties([]byte("tank/a\torigin\ttank@base\t-\n" +
		"tank/a\tquantastor:name\tpool\tinherited from tank\n" +
		"tank/a\torg.truenas:description\tfirst\r\nsecond\tline\tinherited from tank\r\n" +
		"tank/a\tused\t-\t-\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	p := props["tank/a"]
	if _, ok := p["absent"]; ok ||
		p["used"].Value != "-" || p["org.truenas:description"].Value != "first\nsecond\tline" ||
		p.Number("used") != nil ||
		p["quantastor:name"].Source != "inherited from tank" {
		t.Fatal("property information lost")
	}
	snaps, err := ParseSnapshots([]byte("tank@later\t1\t45\t0\t1\t2\t3\t4\t1.25\t1\t-\ton\n" +
		"tank@base\t2\t9\t1\t-\t2\t3\t4\t1.00\t0\ttank/a,tank/b\toff\n"))
	if err != nil {
		t.Fatal(err)
	}
	a := &model.Dataset{Name: "tank/a", Props: p}
	root := &model.Dataset{Name: "tank"}
	i := model.Inventory{Datasets: map[string]*model.Dataset{"tank": root, "tank/a": a}}
	i.Link(snaps, nil)
	if a.DisplayName() != "a" ||
		i.OriginChain(a)[0] != root.Snapshots[0] ||
		len(a.Origin.Clones) != 2 ||
		a.Origin.Used != nil ||
		*snaps[0].CompressRatio != 1.25 ||
		!*snaps[0].DeferDestroy {
		t.Fatal("snapshot graph or order")
	}
}

func TestReclaimOutput(t *testing.T) {
	for input, want := range map[string]int64{
		"destroy\ttank@s\nreclaim\t0\n":   0,
		"would reclaim 1.5G":              1536 << 20,
		"would reclaim 1K\nreclaim\t1025": 1025,
	} {
		if n, err := ParseReclaim([]byte(input)); err != nil || n != want {
			t.Errorf("%q: %d %v", input, n, err)
		}
	}
	for _, input := range []string{"destroy\ttank@s", "reclaim\t-", "would reclaim 8EiB"} {
		if _, err := ParseReclaim([]byte(input)); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}

func TestFreeBSDARC(t *testing.T) {
	arc := ParseARC([]byte("kstat.zfs.misc.arcstats.size: 1024\nkstat.zfs.misc.arcstats.c_max: -\n"))
	if len(arc) != 1 || arc["size"] != 1024 {
		t.Fatal(arc)
	}
}
