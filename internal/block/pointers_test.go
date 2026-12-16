package block

import (
	"fmt"
	"math"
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

// Linux 2.2.2: -P -dd followed by -P -dddddbbbbbb for object 0 and
// the multi-level file. The sparse dnode segments are occupied slots, not
// full leaves. Both dnode and file-indirect DVAs are on the special mirror.
func TestPlacementFrames(t *testing.T) {
	s := NewSamples()
	c := CensusDecoder{Target: Target{Name: "tank/tiny", Objset: 398}, Samples: s}
	for l := range strings.Lines(sample(t, "placement-quick")) {
		if err := c.Line([]byte(strings.TrimSuffix(l, "\n"))); err != nil {
			t.Fatal(err)
		}
	}
	table, err := c.Finish()
	if err != nil {
		t.Fatal(err)
	}
	if s[1].Population != 2 || s[2].Population != 1 || s[4].Population != 5 {
		t.Fatal(s)
	}
	decode := func(text string) (Split, error) {
		m := &Measurement{Topology: Topology{Classes: map[uint64]string{0: "normal", 1: "special"}, Created: 27}}
		d := Decoder{Target: c.Target, Creation: table.Creation, Want: slices.Concat(s[0].Rows, s[2].Rows), Measurement: m}
		for l := range strings.Lines(text) {
			if err := d.Line([]byte(strings.TrimSuffix(l, "\n"))); err != nil {
				return Split{}, err
			}
		}
		return m.Bytes, d.Finish()
	}
	full := sample(t, "placement-full")
	if got, err := decode(full); err != nil || got != (Split{Special: 73728}) {
		t.Fatal(got, err)
	}
	for _, bad := range []string{strings.Replace(full, "ID 398", "ID 399", 1), strings.Replace(full, "fill=8", "fill=9", 1), full[:strings.LastIndex(full, "\t\tsegment")]} {
		if _, err := decode(bad); err == nil {
			t.Fatal("accepted changed or incomplete batch")
		}
	}
}

func TestPlacementCopies(t *testing.T) {
	m := Measurement{Topology: Topology{Classes: map[uint64]string{0: "normal", 1: "special", 2: "special", 3: "log"}, Created: 42}}
	for _, line := range []string{
		"DVA[0]=<0:0:1000> DVA[1]=<0:1:2000> [L0 ZFS directory] fletcher4 lz4 unencrypted LE gang dedup single size=1000L/1000P birth=41L/41P fill=1",
		"DVA[0]=<0:0:2000> DVA[1]=<1:1:1000> DVA[2]=<2:2:1000> [L0 ZFS directory] fletcher4 lz4 unencrypted LE contiguous unique triple size=1000L/1000P birth=42L/40P fill=1",
		"DVA[0]=<3:0:1000> DVA[1]=<4:1:2000> [L0 ZFS directory] fletcher4 lz4 unencrypted LE contiguous unique double size=1000L/1000P birth=45L/45P fill=1",
		"EMBEDDED [L0 ZFS directory] et=0 lz4 size=200L/2cP birth=43L",
		"HOLE [L0 ZFS directory] size=1000L birth=42L",
	} {
		p, err := (Target{Build: "zfs-2.2.2"}).parseBP([]byte(line), 0, Directory)
		if err != nil {
			t.Fatal(err)
		}
		m.add(p, Object{Kind: Directory}, false)
		m.add(p, Object{Kind: Volume}, false)
	}
	if m.Bytes != (Split{Before: 12288, Since: 8192, Special: 8192, Other: 12288}) {
		t.Fatal(m.Bytes)
	}
	m.Created = 0
	m.add(pointer{level: 1, copies: 1, birth: 12, addresses: [3]address{{0, 4096}}}, Object{Kind: Volume}, false)
	if m.Bytes.Unknown != 4096 {
		t.Fatal(m.Bytes)
	}
	m.Bytes.Special = math.MaxInt64 - 4096
	p := pointer{copies: 2, addresses: [3]address{{1, 4096}, {2, 4096}}}
	if err := m.add(p, Object{Kind: Directory}, false); err != ErrLimit {
		t.Error("accepted overflowing placement copies", err)
	}
}

func TestPlacementScale(t *testing.T) {
	a, b := NewSamples(), NewSamples()
	for i := range 6000 {
		for _, s := range []*Samples{a, b} {
			for _, kind := range []string{File, Directory} {
				s.observe(Object{Kind: kind, ID: uint64(i + 1), Levels: 2})
			}
			s.observe(Object{Kind: File, Levels: 1})
		}
	}
	for i, n := range map[int]int{1: 3000, 2: 300} {
		if a[i].Population != 6000 || len(a[i].Rows) != n || !slices.Equal(a[i].Rows, b[i].Rows) || !slices.ContainsFunc(a[i].Rows, func(o Object) bool { return o.ID > 3000 }) {
			t.Fatal(i)
		}
	}
	a.Sort()
	for _, g := range a {
		for i := 1; i < len(g.Rows); i++ {
			if g.Rows[i-1].ID >= g.Rows[i].ID {
				t.Fatal("duplicate or unsorted IDs")
			}
		}
	}
	var out Split
	if err := out.AddSample(Split{Special: 1, Before: 4096, Since: 8192}, 2, 5); err != nil || out != (Split{Special: 3, Before: 10240, Since: 20480, Normal: 30720, Total: 30723}) {
		t.Fatal(out, err)
	}
	if err := out.AddSample(Split{Before: 1 << 60}, 20, 40); err != nil || out.Normal != 1<<61+30720 {
		t.Fatal(out, err)
	}
	saved := out
	if out.AddSample(Split{Before: 1}, 3, 2) != ErrFrame || out.AddSample(Split{Special: 1, Before: 7 << 60}, 1, 1) != ErrLimit || out != saved {
		t.Fatal("invalid sample changed totals", out)
	}
	if out.AddSample(Split{Special: 1 << 60}, 1, 100) == nil || out.AddSample(Split{Special: 7 << 60}, 1, 1) == nil || out.AddSample(Split{}, 0, 5) == nil {
		t.Fatal("unrepresentable sample")
	}
}

const leaf = "DVA[0]=<0:0:1000> [L0 %s] fletcher4 lz4 unencrypted LE contiguous unique single size=1000L/1000P birth=42L/42P fill=1"

func TestPlacementDnodeSegments(t *testing.T) {
	// On 2.1 and 2.2 a full block of large dnodes can stop segment
	// enumeration early. The pointer tree must still reconcile in full.
	for _, build := range []string{"zfs-2.1.14", "zfs-2.2.2", "zfs-2.3.9"} {
		for _, tc := range []struct {
			fill, segment int
			ok            bool
		}{
			{8, 4096, true}, {8, 512, build != "zfs-2.3.9"}, {8, 0, false}, {8, 513, false}, {8, 4608, false}, {9, 4096, false},
		} {
			d := Decoder{Target: Target{Build: build}, obj: Object{Kind: Dnode, Levels: 1, Block: 4096, Span: 8192, Disk: 4096}, state: "bp", Measurement: &Measurement{}}
			err := d.Line([]byte(strings.Replace(fmt.Sprintf("0 L0 "+leaf, Dnode), "fill=1", fmt.Sprintf("fill=%d", tc.fill), 1)))
			if err == nil && tc.segment > 0 {
				err = d.Line([]byte(fmt.Sprintf("\t\tsegment [0, %x) size %d", tc.segment, tc.segment)))
			}
			if err == nil {
				err = d.Finish()
			}
			if (err == nil) != tc.ok {
				t.Errorf("%s %+v: %v", build, tc, err)
			}
		}
	}
}

func TestPlacementTailHoles(t *testing.T) {
	for _, kind := range []string{File, Volume} {
		for _, inspection := range []bool{false, true} {
			d := Decoder{state: "bp", obj: Object{Levels: 2, Block: 4096, Span: 4096, Kind: kind}, Summary: &Summary{}}
			if !inspection {
				d.Measurement = &Measurement{}
			}
			hole := " L0 HOLE [L0 " + kind + "] size=1000L birth=31L"
			for _, bad := range []string{fmt.Sprintf("1000 L0 "+leaf, kind), "1001" + hole, "8000000000000000" + hole, "1000 L0 REDACTED [L0 " + kind + "] size=1000L birth=31L"} {
				if d.Line([]byte(bad)) != ErrFrame {
					t.Errorf("accepted %s", bad)
				}
			}
			if err := d.Line([]byte("1000" + hole)); err != nil {
				t.Errorf("%s inspection=%t: %v", kind, inspection, err)
				continue
			}
			if d.Line([]byte("1000"+hole)) != ErrFrame || d.Line([]byte("c7000"+hole)) != nil || d.Finish() != nil || inspection && d.Summary.Holes != 2 {
				t.Fatal("tail hole ordering or accounting")
			}
		}
	}
}

func TestPlacementObjectKinds(t *testing.T) {
	const quota = "ZFS user/group/project quota"
	for _, tc := range []struct {
		kind, bp string
		want     int64
	}{
		{quota, "EMBEDDED [L0 ZFS user/group/project quota] et=0 lz4 size=200L/29P birth=28L", 0},
		{"other ZAP", fmt.Sprintf(leaf, "other ZAP"), 4096},
		{"zap", fmt.Sprintf(leaf, "bswap metadata zap"), 4096}, {"uint8", fmt.Sprintf(leaf, "bswap data uint8"), 0},
		{"zap", fmt.Sprintf(leaf, "bswap metadata uint8"), -1}, {File, fmt.Sprintf(leaf, "bswap data "+File), -1},
	} {
		d := Decoder{state: "bp", obj: Object{Kind: tc.kind, Block: 4096, Levels: 1, Span: 4096}, Measurement: &Measurement{}}
		if tc.kind == quota {
			d.obj.Block = 512
		}
		err := d.Line([]byte("0 L0 " + tc.bp))
		if (err == nil) != (tc.want >= 0) || err == nil && d.Measurement.Bytes.Other != tc.want {
			t.Errorf("%s: %v %+v", tc.kind, err, d.Measurement.Bytes)
		}
	}
	for _, kind := range []string{"FUID table", "packed nvlist", Directory} {
		d := Decoder{state: "bonus", obj: Object{Kind: kind}, Measurement: &Measurement{}}
		if (d.Line([]byte("        fuid_nvlist[0]:")) == nil) != (kind != Directory) || d.Line([]byte("       name:")) != ErrFrame || d.Line([]byte("\tdnode flags:")) != ErrFrame {
			t.Errorf("%s bonus indentation", kind)
		}
	}
	for _, row := range []string{"0 1 4096 4096 4096 512 4096 100.00 ZFS directory", "1 1 4096 4096 4096 512 4096 100.00 unknown"} {
		if _, err := objectFields(objRow.FindSubmatch([]byte(row)), true); err != ErrFrame {
			t.Error(row)
		}
	}
	d := Decoder{state: "bonus", obj: Object{Kind: File}, spillFlag: true, Measurement: &Measurement{}}
	if err := d.Line([]byte(fmt.Sprintf("Spill block: "+leaf, "System attributes"))); err != nil || d.Measurement.Bytes.Other != 4096 {
		t.Fatal("file spill omitted", err)
	}
}

// A keyless 2.1.14 printer can walk encrypted pointers but fail its
// separate segment lookup when it needs the parent of an L1 block.
func TestPlacementEncryptedTree(t *testing.T) {
	for _, kind := range []string{File, Directory, Volume, "ZFS delete queue"} {
		const header = "		(object encrypted)\nIndirect blocks:\n"
		row := func(level int, crypt string) string {
			return strings.NewReplacer("L0", fmt.Sprintf("L%d", level), "unencrypted", crypt).Replace(fmt.Sprintf("0 L0 "+leaf+"\n", kind))
		}
		root, mid, data := row(2, "indirect-MAC"), row(1, "indirect-MAC"), row(0, "encrypted")
		tree := header + root + mid + data
		decode := func(text string, levels uint64, inspect bool) (Split, error) {
			m := &Measurement{}
			d := Decoder{Target: Target{Build: "zfs-2.1.14-1"}, obj: Object{ID: 7, Kind: kind, Levels: levels, Indirect: 4096, Block: 4096, Span: 8192, Disk: 12288}, state: "bonus", Measurement: m, Summary: &Summary{}}
			if inspect {
				d.Measurement = nil
			}
			for line := range strings.Lines(text) {
				if err := d.Line([]byte(strings.TrimSuffix(line, "\n"))); err != nil {
					return Split{}, err
				}
			}
			return m.Bytes, d.Finish()
		}
		want := int64(12288)
		if kind == File || kind == Volume {
			want = 8192
		}
		if got, err := decode(tree, 3, false); err != nil || got.Other != want {
			t.Error(kind, got, err)
		}
		fill := func(line, n string) string { return strings.Replace(line, "fill=1", "fill="+n, 1) }
		second := strings.Replace(data, "0 L0", "1000 L0", 1)
		pair := header + fill(root, "2") + fill(mid, "2")
		if _, err := decode(pair+data+second, 3, false); err != nil {
			t.Error(kind, err)
		}
		for name, bad := range map[string]string{
			"missing marker":      strings.TrimPrefix(tree, "		(object encrypted)\n"),
			"unprotected root":    strings.Replace(tree, "indirect-MAC", "unencrypted", 1),
			"root fill":           header + fill(root, "2") + mid + data,
			"missing leaf":        header + root + mid,
			"partial segment":     tree + "		segment [0, 200) size 512\n",
			"missing L1":          header + root + data,
			"L1 fill":             header + root + fill(mid, "2") + data,
			"swapped protection":  header + root + row(1, "encrypted") + row(0, "indirect-MAC"),
			"balanced leaf fills": pair + fill(data, "0") + fill(second, "2"),
		} {
			if _, err := decode(bad, 3, false); err != ErrFrame {
				t.Errorf("%s: %s: got %v, want ErrFrame", kind, name, err)
			}
		}
		if _, err := decode(header+mid+data, 2, false); err != ErrFrame {
			t.Errorf("%s: two levels without segments: got %v, want ErrFrame", kind, err)
		}
		if _, err := decode(tree, 3, true); err != ErrFrame {
			t.Fatal("changed inspector framing")
		}
	}
}
