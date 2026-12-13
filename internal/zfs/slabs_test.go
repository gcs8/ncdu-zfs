package zfs

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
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
		// Project one header at a time, retaining the pool-wide log trailer.
		prefix, logs, ok := strings.Cut(string(b), "Log Space Maps in Pool:")
		if !ok {
			t.Fatal(tc.lab)
		}
		groups := strings.Split(prefix, "\tvdev ")[1:]
		if len(groups) != tc.vdevs {
			t.Fatal(tc.lab)
		}
		for index, g := range groups {
			text := "Metaslabs:\n\tvdev " + g + "Log Space Maps in Pool:" + logs
			parse := func(data string) (*Allocator, error) {
				d := slabDecoder{mode: "-mmm", budget: runner.VdevCost{ID: uint64(index), Slabs: 2}}
				for _, line := range strings.Split(data, "\n") {
					if err := d.line([]byte(line)); err != nil {
						return nil, err
					}
				}
				if !d.complete() {
					return nil, errEvidence
				}
				return &d.result, nil
			}
			a, err := parse(text)
			if err != nil {
				t.Fatal(err)
			}
			v := a.Vdevs[0]
			s := v.Slabs[0]
			h, r := a.Histograms()
			if len(a.Vdevs) != 1 || v.ID != uint64(index) || len(a.Logs) != tc.logs ||
				a.Stats.Valid != tc.valid || a.Stats.Total != tc.total || s.Size() != 1<<29 || v.Shift != nil || !v.Pending() {
				t.Fatal(tc.lab, index)
			}
			if tc.lab == "linux" {
				if v.Class != []string{"normal", "special", "log"}[index] {
					t.Fatal(v.Class)
				}
				if index == 0 && (s.Map != 0 || s.Fragmentation != nil || *s.Unflushed != 0 || s.Runs.Largest != 1<<29 ||
					v.Slabs[1].Offset != 0x20000000 || v.Slabs[1].Alloc != 0x10020000 || h.Covered != 1 || r.Covered != 2 || r.Bins[29] == 0) {
					t.Fatal(s)
				}
			} else if *s.Fragmentation != 3 || s.Length != 0x12e80 || s.Runs.Segments != 6 || s.Runs.Largest != 285200384 ||
				h.Bins[12] < 161 || r.Bins[12] >= h.Bins[12] {
				t.Fatal(s)
			}
			for _, bad := range []string{
				text[:strings.LastIndex(text, "valid entries")],
				strings.Replace(text, "metaslabs     2", "metaslabs     1", 1),
				strings.Replace(text, fmt.Sprintf("vdev %10d", index), "vdev 99", 1),
				text + g,
			} {
				if _, err = parse(bad); err == nil {
					t.Fatal("accepted wrong or incomplete scope")
				}
			}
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

func TestRebuildPreflight(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	t.Setenv("LAB", dir)
	for name, body := range map[string]string{
		"cache": "fixture",
		"zpool": `case "$5" in guid) echo 1000;; cachefile) echo "$LAB/cache";; *) exit 1;; esac`,
		"zdb":   `touch "$LAB/ran";exit 1`,
	} {
		if err := os.WriteFile(dir+"/"+name, []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	c := Collector{Runner: runner.Local{}}
	ctx := t.Context()
	p, err := c.PlanEvidence(ctx, EvidencePlan{Query: runner.Inspection{Pool: "tank", GUID: "1000", Flag: "-m"}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	rows := make([]Metaslab, 4097)
	for i := range rows {
		rows[i] = Metaslab{Offset: uint64(i) << 30, Map: uint64(i + 1), Free: 1 << 30}
	}
	rows[0].Length = 512 << 20
	e := &Evidence{At: time.Now(), Allocator: &Allocator{Vdevs: []SlabGroup{{Class: "normal", Slabs: rows[:4096]}}}}
	save := func() {
		t.Helper()
		if err := p.Save(e); err != nil {
			t.Fatal(err)
		}
	}
	refuse := func(expected string) {
		t.Helper()
		if _, err := c.PlanRebuild(ctx, p, e.At, 0); err == nil || !strings.Contains(err.Error(), expected) {
			t.Fatalf("want %s, got %v", expected, err)
		}
	}
	refuse("missing")
	save()
	plan, err := c.PlanRebuild(ctx, p, e.At, 0)
	if err != nil {
		t.Fatal(err)
	}
	argv, err := plan.Query.Argv()
	if err != nil || !slices.Equal(argv, []string{"zdb", "-U", dir + "/cache", "-P", "-mmm", "tank", "0"}) || runner.Check(argv) == nil {
		t.Fatal(argv, err)
	}
	q := plan.Query
	q.GUID = "2000"
	if _, err := q.Argv(); err == nil {
		t.Fatal("foreign pool")
	}
	foreign := p
	foreign.Build = "other"
	if _, err := c.PlanRebuild(ctx, foreign, e.At, 0); err == nil {
		t.Fatal("wrong source build")
	}
	foreign = p
	foreign.Host = "other"
	if _, err := c.PlanRebuild(ctx, foreign, e.At, 0); err == nil {
		t.Fatal("foreign host")
	}
	rows[1].Length = 1
	save()
	refuse("512 MiB")
	if _, _, err := c.RunEvidence(ctx, plan); err == nil {
		t.Fatal("stale authorization")
	}
	if _, err := os.Stat(dir + "/ran"); !os.IsNotExist(err) {
		t.Fatal("zdb ran after replacement")
	}
	rows[1].Length = ^uint64(0)
	save()
	refuse("changed")
	rows[1].Length = 0
	e.Allocator.Vdevs[0].Slabs = rows
	save()
	refuse("4096")
	e.Allocator.Vdevs[0].Slabs = nil
	save()
	refuse("no slabs")
	e.Allocator.Vdevs[0].Slabs = rows[:1]
	e.At = time.Now().Add(-6 * time.Minute)
	save()
	refuse("expired")
}
