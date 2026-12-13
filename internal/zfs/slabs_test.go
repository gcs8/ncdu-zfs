package zfs

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/runner"
)

func TestSlabFixtures(t *testing.T) {
	for _, tc := range []struct {
		lab          string
		vdevs, logs  int
		valid, total uint64
	}{{"linux", 3, 12, 369, 645}, {"core", 1, 9, 443, 801}} {
		b, err := os.ReadFile("../../testdata/metaslabs/" + tc.lab + "-mmm.txt")
		if err != nil {
			t.Fatal(err)
		}
		e, err := decodeFixture("-mmm", "tank", string(b))
		if err != nil {
			t.Fatal(err)
		}
		a := e.Allocator
		v := a.Vdevs[0]
		s := v.Slabs[0]
		h, r := a.Histograms()
		if len(a.Vdevs) != tc.vdevs || len(a.Logs) != tc.logs ||
			a.Stats.Valid != tc.valid || a.Stats.Total != tc.total || s.Size() != 1<<29 || v.Shift != nil || !v.Pending() {
			t.Fatal(tc.lab)
		}
		if tc.lab == "linux" {
			if s.Map != 0 || s.Fragmentation != nil || *s.Unflushed != 0 || s.Runs.Largest != 1<<29 ||
				v.Slabs[1].Offset != 0x20000000 || v.Slabs[1].Alloc != 0x10020000 ||
				h.Covered != 5 || r.Covered != 6 || r.Bins[29] == 0 ||
				a.Vdevs[1].Class != "special" || a.Vdevs[2].Class != "log" {
				t.Fatal(s)
			}
		} else if *s.Fragmentation != 3 || s.Length != 0x12e80 || s.Runs.Segments != 6 || s.Runs.Largest != 285200384 ||
			h.Bins[12] < 161 || r.Bins[12] >= h.Bins[12] {
			t.Fatal(s)
		}
		if _, err = decodeFixture("-mmm", "tank", string(b[:strings.LastIndex(string(b), "valid entries")])); err == nil {
			t.Fatal("truncated log accepted")
		}
	}
}

// 2.3.9 zdb.c:1771–1785, 1849–1872. dRAID usable size may be smaller
// than the nominal shift. An indirect top has no slabs.
const slab239 = `Metaslabs:
 vdev 0 special  metaslab shift   29
 metaslabs 1 offset spacemap free
 --------------- ------------------- --------------- ------------
 metaslab 0 offset 0 spacemap 123 free 4096
 On-disk histogram: fragmentation 18446744073709551615
 12: 1 *
space map object 123:
  smp_length = 0x28
  smp_alloc = 0x1ff00000
 vdev 1 metaslab shift 0
 metaslabs 0 offset spacemap free
 --------------- ------------------- --------------- ------------
indirect births obj 24:
    vib_count = 2
 offset 1000 -> txg 40
 offset 2000 -> txg 50
indirect mapping obj 22:
    vim_max_offset = 0x2000
    vim_bytes_mapped = 0x1800
    vim_count = 3
`

func TestSlabShapes(t *testing.T) {
	e, err := decodeFixture("-mm", "tank", slab239)
	if err != nil {
		t.Fatal(err)
	}
	v := e.Allocator.Vdevs[0]
	s := v.Slabs[0]
	x := e.Allocator.Vdevs[1].Indirect
	if *v.Shift != 29 || s.Size() != 0x1ff01000 || s.Fragmentation != nil || s.Unflushed != nil || v.Pending() ||
		v.Stored.Bins[12] != 1 || e.Allocator.Stats != nil {
		t.Fatal(s)
	}
	if x.Bytes != 6144 || x.Count != 3 || len(x.BirthTXGs) != 2 || x.BirthTXGs[1] != 50 {
		t.Fatal(x)
	}
	for _, change := range [][2]string{
		{"metaslabs 1", "metaslabs 2"}, {"map object 123", "map object 124"},
		{"18446744073709551615", "101"}, {"12: 1", "64: 1"},
		{"12: 1", "12: 1\n12: 1"}, {"1ff00000", "20000000"},
		{"vib_count = 2", "vib_count = 1"}, {"txg 50", "txg a"},
		{"vim_count = 3", ""}, {"smp_alloc", "checksum_salt"},
	} {
		if _, err := decodeFixture("-mm", "tank", strings.Replace(slab239, change[0], change[1], 1)); err == nil {
			t.Errorf("accepted %q", change)
		}
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	p := EvidencePlan{Query: runner.Inspection{Pool: "tank", GUID: "1000", Cache: "/data/cache", Flag: "-mm"}}
	e.At = time.Now()
	if err := p.Save(&e); err != nil {
		t.Fatal(err)
	}
	got, err := p.Cached()
	if err != nil || got == nil || got.Allocator.Vdevs[1].Indirect.Count != 3 {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "offset 1000") || strings.Contains(string(raw), "spacemap 123") {
		t.Fatal("raw capture retained")
	}
	p.Query.Flag = "-m"
	if got, err := p.Cached(); got != nil || err != nil {
		t.Fatal("cache shared across modes")
	}
}

func TestRemovedVdevMaps(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/metaslabs/linux-removal-m.txt")
	if err != nil {
		t.Fatal(err)
	}
	e, err := decodeFixture("-m", "tank", string(raw))
	if err != nil {
		t.Fatal(err)
	}
	x := e.Allocator.Vdevs[0].Indirect
	if x == nil || x.Bytes != 0x4d000 || x.Count != 6 || x.MappingObject != 72 || x.BirthObject != 74 ||
		len(x.BirthTXGs) != 1 || x.BirthTXGs[0] != 26 {
		t.Fatal(x)
	}
	if e.Allocator.Vdevs[1].Slabs[0].Size() != 1<<25 {
		t.Fatal("bad live sibling geometry")
	}
}
