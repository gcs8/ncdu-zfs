package block

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func sample(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../testdata/blocks/" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func TestPairedLabFrames(t *testing.T) {
	for _, tc := range []struct {
		lab, name string
		id        uint64
		ids       []uint64
	}{{"linux", "tank/small", 951, []uint64{49714, 49715, 50087, 50088, 50089}}, {"core", "Dev-Pool/ncdu-zfs-lab", 122932, []uint64{28099, 28100, 28101, 28102, 28103}}} {
		c := Catalog{Target: Target{Name: tc.name, Objset: tc.id}, Want: tc.ids}
		for line := range strings.Lines(sample(t, tc.lab+"-quick")) {
			if err := c.Line([]byte(strings.TrimSuffix(line, "\n"))); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.Finish(); err != nil {
			t.Fatal(err)
		}
		decode := func(text string) (*Summary, error) {
			s := &Summary{Boundary: 15035}
			d := Decoder{Target: c.Target, Creation: c.Creation, Want: c.Rows, Summary: s}
			for l := range strings.Lines(text) {
				if err := d.Line([]byte(strings.TrimSuffix(l, "\n"))); err != nil {
					return nil, err
				}
			}
			return s, d.Finish()
		}
		frame := sample(t, tc.lab+"-full")
		s, err := decode(frame)
		if err != nil {
			t.Fatal(tc.lab, err)
		}
		if s.Objects != 5 || s.Directories.Count != 1 || s.Levels[1].Count != 2 || s.Ditto != 3 {
			t.Fatal(tc.lab, s.Pointers)
		}
		if tc.lab == "linux" && (s.Levels[0].Codecs["lz4"] != 7 || s.Embedded != 1 || s.Top[1].Data.Count != 6 || s.Relative[1].Count != 3) {
			t.Fatal(s.Levels[0], s.Top, s.Relative)
		}
		if tc.lab == "core" && (s.Top[0].Data.Count != 5 || s.Generations != 0 || s.Levels[0].Logical != 524800) {
			t.Fatal(s.Levels[0])
		}
		for _, bad := range []string{strings.Replace(frame, tc.name, "other/data", 1), strings.Replace(frame, "Indirect blocks:", "Indirect blocks:\nIndirect blocks:", 1), strings.Replace(frame, "[L0", "[L1", 1), strings.Replace(frame, "segment [", "truncated [", 1), frame + frame} {
			if _, err := decode(bad); err == nil {
				t.Fatal("ambiguous frame accepted")
			}
		}
	}
}
func TestBlockVariants(t *testing.T) {
	for _, name := range []string{"linux-zstd", "linux-clone", "linux-zvol", "core-large", "linux-snap"} {
		var s Summary
		for l := range strings.Lines(sample(t, name)) {
			m := offsetRow.FindStringSubmatch(strings.TrimSuffix(l, "\n"))
			if m == nil {
				t.Fatal(name)
			}
			p, err := (Target{}).parseBP([]byte(m[3]), num([]byte(m[2]), 16), "")
			if err != nil {
				t.Fatal(name, err)
			}
			if err = s.add(p, false, false); err != nil {
				t.Fatal(err)
			}
		}
		if s.Levels[0].Count == 0 || s.Levels[1].Count == 0 {
			t.Fatal(name)
		}
		if name == "linux-zstd" && (s.Levels[0].Codecs["zstd"] != 4 || s.Top[0].Data.Count != 4 || s.Top[1].Metadata.Count != 2) {
			t.Fatal(name, s.Top)
		}
	}
	// 2.3.9 spa.h:638–708. Redaction takes the embedded branch first.
	var s Summary
	for _, row := range []string{
		"EMBEDDED [L0 ZFS plain file] et=2 lz4 size=1000L/10P birth=66L",
		"HOLE [L0 ZFS plain file] size=1000L birth=66L",
		"DVA[0]=<2:0:2000> salt=dead iv=dead:beef [L0 ZFS plain file] fletcher4 lz4 encrypted LE gang dedup single size=10000L/1000P birth=65L/63P fill=1 cksum=unused",
	} {
		p, err := (Target{}).parseBP([]byte(row), 0, File)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.add(p, false, false); err != nil {
			t.Fatal(err)
		}
	}
	if s.Redacted != 1 || s.Holes != 1 || s.Embedded != 0 || s.Gang != 1 || s.Dedup != 1 || s.Levels[0].Allocated != 8192 || len(s.Top) != 1 {
		t.Fatal(s.Top)
	}
}
func TestBoundedSelection(t *testing.T) {
	var rows []Object
	for i := range 8192 {
		rows = append(rows, Object{ID: uint64(i + 1), Span: 4096})
	}
	rows[8191].Span = 1 << 30
	a := Sample(slices.Clone(rows), MaxObjects)
	slices.Reverse(rows)
	b := Sample(rows, MaxObjects)
	if len(a) != 1024 || !slices.Equal(a, b) || a[1023].ID != 8192 {
		t.Fatal("biased by traversal order or lost rare stratum")
	}
	v := Table{Rows: []Object{{Block: 16384, Indirect: 131072, Span: 314572800, Levels: 3}}}
	n, err := v.Estimate()
	if err != nil || n != 19220 {
		t.Fatal(n, err)
	}
	v.Rows[0].Span = 100 << 30
	if _, err = v.Estimate(); err == nil {
		t.Fatal("dense volume admitted")
	}
}

func TestLegacyGangLevels(t *testing.T) {
	for _, tc := range []struct {
		level uint64
		row   string
	}{
		{0, "DVA[0]=<0:1000:2000> [L0 ZFS plain file] fletcher4 lz4 unencrypted LE gang unique zero size=10000L/2000P birth=65L/65P fill=1 cksum=1:2:3:4"},
		{1, "DVA[0]=<0:1000:2000> DVA[1]=<1:2000:2000> [L1 ZFS plain file] fletcher4 lz4 unencrypted LE gang unique single size=20000L/2000P birth=65L/65P fill=4 cksum=1:2:3:4"},
	} {
		for _, build := range []string{"zfs-2.1.14-1", "zfs-2.2.2", "zfs-2.3.9", ""} {
			p, err := (Target{Build: build}).parseBP([]byte(tc.row), tc.level, File)
			legacy := build == "zfs-2.1.14-1" || build == "zfs-2.2.2"
			if (err == nil) != legacy || legacy && (!p.gang || p.copies != int(tc.level)+1) {
				t.Error(build, tc.level, err)
			}
		}
	}
}
