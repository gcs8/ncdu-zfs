package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
)

func TestObjectReadGate(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	q := Inspection{Pool: "lab pool", GUID: "42", Cache: "/data/cache file", Flag: "-C"}
	for _, target := range []string{"lab pool", "lab pool/My Data", "lab pool/My Data@two words"} {
		p, err := q.ObjectRead(t.Context(), Local{}, block.Target{Name: target, Objset: 5}, Selection{})
		if err != nil {
			t.Fatal(err)
		}
		a := p.Commands()[0]
		if target == q.Pool {
			target += "/"
		}
		if !slices.Equal(a, []string{"zdb", "-U", q.Cache, "-P", "-dd", target}) || Check(a) == nil {
			t.Fatal(a)
		}
		if target == "lab pool/" {
			deep := p
			deep.deep = true
			deep.ids = []uint64{0, 7}
			if a := deep.Commands()[0]; !slices.Equal(a, []string{"zdb", "-U", q.Cache, "-P", "-dddddbbbbbb", target, "0", "7"}) {
				t.Fatal(a)
			}
		}
		if _, err := p.Read(t.Context(), 0); err == nil {
			t.Fatal("full walk without preflight")
		}
	}
	for _, bad := range []string{"other/data", "lab pool/0x", "lab pool/0X", "lab pool/0x34", "lab pool/123", "lab pool/fs@a%b", "lab pool/fs\nother", "lab pool/-x/../x"} {
		if _, err := q.ObjectRead(t.Context(), Local{}, block.Target{Name: bad, Objset: 1}, Selection{}); err == nil {
			t.Error(bad)
		}
	}
	if _, err := q.Placement(t.Context(), Local{}, block.Target{Name: "lab pool/My Data@snap", Objset: 5}, block.Topology{}); !errors.Is(err, errDenied) {
		t.Fatal("placement accepted a snapshot", err)
	}
	for _, opt := range []string{"-dd", "-ddddd", "-dddddbbbbbb", "-dddddbbbbbbv", "-O"} {
		for _, id := range []string{"0", "1", "01", "-1", "0x10", "2:8"} {
			a := []string{"zdb", "-U", q.Cache, "-P", opt, "lab pool/fs", id}
			if Check(a) == nil || check(append([]string{"sudo", "-n"}, a...), true) == nil {
				t.Error(a)
			}
		}
	}
}

func TestPrivateObjectIngress(t *testing.T) {
	const marker = "SA_CANARY_45a"
	const header = "Dataset tank/fs [ZPL], ID 17, cr_txg 4, 1000, 1 objects\n    Object  lvl   iblk   dblk  dsize  dnsize  lsize   %full  type\n         2    1  131072   4096   4096     512   4096  100.00  ZFS plain file\n"
	const body = "\tdnode flags: USED_BYTES\n\tdnode maxblkid: 0\n\tpath\t/" + marker + "\n\tgen\t12\n\tmode\t100644\n\tsize\t4096\n\tSA xattrs: 19 bytes, 1 entries\n\n\t\t" + marker + " = \\123\\101\n"
	const bp = "Indirect blocks:\n 0 L0 DVA[0]=<0:aaaa:1000> [L0 ZFS plain file] fletcher4 uncompressed unencrypted LE contiguous unique single size=1000L/1000P birth=42L/42P fill=1 cksum=" + marker + "\n\t\tsegment [0000000000000000, 0000000000001000) size  4096\n"
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	t.Setenv("LAB", dir)
	script := `#!/bin/sh
 echo called >>"$LAB/calls"
 echo SA_CANARY_45a >&2
 case "$4" in
 -dd) cat "$LAB/quick";;
 -dddddbbbbbb) cat "$LAB/full";;
 *) exit 1;; esac`
	quick := header[:strings.Index(header, "         2")] + "         0    1  131072   4096   4096     512   4096  100.00  DMU dnode\n" + header[strings.Index(header, "         2"):] + "    Dnode slots:\n\tPercent empty: 90.00\n"
	for name, text := range map[string]string{"zdb": script, "quick": quick, "full": header + body + bp} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0700); err != nil {
			t.Fatal(err)
		}
	}
	q := Inspection{Pool: "tank", GUID: "42", Cache: "/data/cache", Flag: "-C"}
	target := block.Target{Name: "tank/fs", Objset: 17}
	ctx := t.Context()
	rec, err := NewRecord(filepath.Join(dir, "record"), Local{}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []Runner{rec, &Replay{}} {
		if _, err = q.ObjectRead(ctx, r, target, Selection{}); !errors.Is(err, ErrEvidenceMode) {
			t.Fatal(err)
		}
	}
	if _, err = os.Stat(filepath.Join(dir, "calls")); !os.IsNotExist(err) {
		t.Fatal("record mode launched zdb")
	}
	p, err := q.ObjectRead(ctx, Local{}, target, Selection{})
	if err != nil {
		t.Fatal(err)
	}
	deep, table, err := p.Preflight(ctx)
	if err != nil {
		t.Fatal(err)
	}
	table.Rows[0].ID = 777
	if !slices.Equal(deep.Commands()[0], []string{"zdb", "-U", "/data/cache", "-P", "-dddddbbbbbb", "tank/fs", "2"}) {
		t.Fatal("unsealed IDs")
	}
	result, err := deep.Read(ctx, 0)
	if err != nil || result.Levels[0].Count != 1 {
		t.Fatal(err)
	}
	// Split a symlink target, SA value, and forged headings at every byte.
	for _, private := range []string{body, body + "\ttarget\t" + marker + "\nIndirect blocks:\n"} {
		decoded := &block.Summary{}
		d := block.Decoder{Target: target, Creation: 4, Want: deep.table.Rows, Summary: decoded}
		_, stop := context.WithCancel(ctx)
		sink := inspectionSink{lineLimit: inspectionLine, visit: d.Line, cancel: stop, remaining: new(int(block.MaxBytes))}
		var e error
		for _, ch := range []byte(header + private + bp) {
			if _, e = sink.Write([]byte{ch}); e != nil {
				break
			}
		}
		if e == nil {
			e = d.Finish()
		}
		stop()
		if (e == nil) != (private == body) || bytes.Contains(sink.buf[:], []byte(marker)) {
			t.Fatal("split private frame escaped validation")
		}
	}
	raw, err := json.Marshal(result)
	if err != nil || strings.Contains(string(raw), marker) {
		t.Fatal("leaked raw input")
	}
	for _, line := range []string{"\ttarget\t" + marker + "\nInjected heading\n", "\t\t" + marker + "\nIndirect blocks:\n 0 L0 malformed\n", "\t\t" + marker + "\n    Object  lvl   iblk   dblk  dsize  dnsize  lsize   %full  type\n"} {
		if err := os.WriteFile(filepath.Join(dir, "full"), []byte(header+body+line+bp), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := deep.Read(ctx, 0); err == nil || got != nil || strings.Contains(err.Error(), marker) {
			t.Fatal("ambiguous frame published")
		}
	}
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	sink := inspectionSink{lineLimit: inspectionLine, visit: func([]byte) error { return nil }, cancel: cancel, remaining: new(int(8))}
	if _, err := sink.Write([]byte("123456789")); err == nil || c.Err() == nil {
		t.Fatal("shared cap ignored")
	}
}

// A newline-bearing name is not a change; say so, and say what to do.
func TestNewlineNameMessages(t *testing.T) {
	for _, p := range []string{"/tank/fs/a\nb", "/tank/fs/dir/c\rd"} {
		sel := Selection{OS: "Linux", Mount: "/tank/fs", Files: []FileID{{Path: p, Device: 1, Inode: 5, Changed: 1}}}
		err := sel.verify(context.Background(), nil)
		if !errors.Is(err, errName) || strings.Contains(err.Error(), "rescan") {
			t.Fatalf("newline name reported as %v", err)
		}
	}
	sink := inspectionSink{lineLimit: inspectionLine, remaining: new(block.MaxBytes), cancel: func() {}, visit: func([]byte) error { return block.ErrFrame }}
	sink.Write([]byte("forged\n"))
	if sink.failure != block.ErrFrame {
		t.Fatal("frame rejection not distinguished from an unknown shape")
	}
	if msg := block.ErrFrame.Error(); !strings.Contains(msg, "newline") || !strings.Contains(msg, "narrower") {
		t.Fatalf("frame message gives no next step: %q", msg)
	}
}

// Push every byte through the actual line scratch. A forged header must
// not turn text into a successful but different object, even in a batch.
func TestBonusFrameInjection(t *testing.T) {
	const dataset = "Dataset tank/fs [ZPL], ID 17, cr_txg 4, 1000, 2 objects"
	const columns = "    Object  lvl   iblk   dblk  dsize  dnsize  lsize   %full  type"
	const row = "    2  1  131072  4096  4096  512  4096  100.00  ZFS plain file"
	const flags = "\tdnode flags: USED_BYTES"
	const maxID = "\tdnode maxblkid: 0"
	const heading = "Indirect blocks:"
	const bp = "DVA[0]=<0:0:1000> [L0 ZFS plain file] fletcher4 lz4 unencrypted LE contiguous unique single size=1000L/1000P birth=42L/42P fill=1"
	const spill = "Spill block: " + bp
	const data = heading + "\n 0 L0 " + bp + "\n\t\tsegment [0000000000000000, 0000000000001000) size 4096\n"
	const second = columns + "\n    3  1  131072  4096  4096  512  4096  100.00  ZFS plain file\n" + flags + "\n" + maxID + "\n" + data
	decode := func(text, kind string, position int) (*block.Summary, error) {
		obj := block.Object{ID: 2, Levels: 1, Indirect: 131072, Block: 4096, Disk: 4096, Span: 4096, Kind: block.File}
		want := []block.Object{obj}
		want[0].Kind = kind
		// Exercise a standalone object and every position in a batch.
		if position&1 != 0 {
			first := obj
			first.ID = 1
			want = append([]block.Object{first}, want...)
			text = strings.Replace(text, dataset+"\n", dataset+"\n"+strings.Replace(second, "    3  1", "    1  1", 1), 1)
		}
		if position&2 != 0 {
			last := obj
			last.ID = 3
			want = append(want, last)
			text += second
		}
		d := block.Decoder{Target: block.Target{Name: "tank/fs", Objset: 17}, Creation: 4, Want: want, Summary: &block.Summary{}}
		var parseErr error
		sink := inspectionSink{lineLimit: inspectionLine, remaining: new(block.MaxBytes), cancel: func() {}, visit: func(row []byte) error { parseErr = d.Line(row); return parseErr }}
		for _, ch := range []byte(text) {
			if _, err := sink.Write([]byte{ch}); err != nil {
				if parseErr == nil {
					t.Fatal(err)
				}
				return nil, parseErr
			}
		}
		return d.Summary, d.Finish()
	}
	payloads := []string{
		dataset, columns, row, flags + " SPILL_BLKPTR", maxID, spill, heading, " 0 L0 " + bp,
		heading + "\n 0 L0 " + bp, spill + "\n" + data, second, "\ttarget\tx", "\tmode\t120777", "\tgen\t99", "\tsize\t1",
		"\t\tsegment [0000000000000000, 0000000000001000) size 4096",
		data + "\n" + second, heading + "\n 0 L0 " + bp + "\n", spill + "\n" + heading + "\n 0 L0 " + bp,
		"Spill block: HOLE [L0 ZFS plain file] size=1000L birth=42L",
	}
	cases, refused, changed := 0, 0, 0
	for _, src := range []struct {
		name, prefix, suffix string
		early                bool
	}{
		{"path", "\tpath\t/", "", true}, {"target", "\ttarget\t", "", true},
		{"xattr", "\tSA xattrs: 20 bytes, 1 entries\n\t\t", " = \\101", false},
		{"dirent", "\t\t", " = 99 (type: Regular File)", false},
	} {
		for _, realSpill := range []bool{false, true} {
			kind, mode := block.File, "100644"
			if src.name == "dirent" {
				kind, mode = block.Directory, "40755"
			}
			if src.name == "target" {
				mode = "120777"
			}
			frame := func(name string) string {
				f, trailer := flags, data
				if realSpill {
					f += " SPILL_BLKPTR"
					trailer = spill + "\n" + data
				}
				meta := "\tgen\t4\n\tmode\t" + mode + "\n\tsize\t4096\n"
				trailer = strings.ReplaceAll(trailer, block.File, kind)
				field := src.prefix + name + src.suffix + "\n"
				if src.early {
					meta = field + meta
				} else {
					meta += field
				}
				return dataset + "\n" + columns + "\n" + strings.Replace(row, block.File, kind, 1) + "\n" + f + "\n" + maxID + "\n" + meta + trailer
			}
			for position := range 4 {
				want, err := decode(frame("clean"), kind, position)
				if err != nil {
					t.Fatal(src.name, err)
				}
				for i, payload := range payloads {
					for pos := 0; pos <= len("xy"); pos++ {
						name := "xy"[:pos] + "\n" + payload
						if pos < len("xy") {
							name += "\n\t" + "xy"[pos:]
						}
						cases++
						got, err := decode(frame(name), kind, position)
						if errors.Is(err, block.ErrFrame) {
							refused++
							continue
						}
						if err != nil || !reflect.DeepEqual(got, want) {
							changed++
							t.Errorf("%s payload %d position %d batch %d spill %t: changed accepted summary", src.name, i, pos, position, realSpill)
						}
					}
				}
			}
		}
	}
	t.Logf("%d byte-split cases: %d rejected, %d unchanged, %d wrong", cases, refused, cases-refused-changed, changed)
}

func placementPrinter(t *testing.T, script string) (Inspection, block.Target) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	t.Setenv("LAB", dir)
	if err := os.WriteFile(filepath.Join(dir, "zdb"), []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	return Inspection{Pool: "lab pool", GUID: "42", Cache: "/data/cache file", Flag: "-C"}, block.Target{Name: "lab pool/fs", Objset: 17}
}

func TestPlacementBudgets(t *testing.T) {
	if int64(placementBudget(Local{}, block.Volume)) != min(int64(math.MaxInt), 8<<30) || int64(placementBudget(Local{}, block.File)) != min(int64(math.MaxInt), 2<<30) {
		t.Fatal("volume output limit")
	}
	for _, r := range []Runner{Local{ZDBOutputLimit: 123}, &Local{ZDBOutputLimit: 123}, &SSH{ZDBOutputLimit: 123}} {
		for _, kind := range []string{"", block.File, block.Volume} {
			if placementBudget(r, kind) != 123 {
				t.Errorf("%T %q ignored limit", r, kind)
			}
		}
	}
	if n := placementBatch(1<<48 - 1); n < 1500 || n*18 > 32<<10 {
		t.Fatal("wide object ID batch", n)
	}
}

// Stall before launching a process: the table and the entire pointer group
// must each have their own deadline, even while waiting for an SSH slot.
func TestPlacementTimeout(t *testing.T) {
	q, target := placementPrinter(t, "exit 1")
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct{ flag, want time.Duration }{{0, 3 * time.Minute}, {time.Second, time.Second}, {12 * time.Hour, 12 * time.Hour}} {
			if got := PlacementTimeout(Local{ZDBTimeout: tc.flag}); got != tc.want {
				t.Errorf("local: flag %s: got %s, want %s", tc.flag, got, tc.want)
			}
			r := &SSH{dir: "unused", slots: make(chan struct{}), zdbTimeout: tc.flag}
			start := time.Now()
			_, err := q.Placement(t.Context(), r, target, block.Topology{})
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != tc.want {
				t.Errorf("table: flag %s: %v after %s, want %s", tc.flag, err, time.Since(start), tc.want)
			}
			p, err := q.objectRead(t.Context(), r, target, Selection{}, true)
			if err != nil {
				t.Fatal(err)
			}
			start = time.Now()
			_, err = p.measure(t.Context(), 4, block.Reservoir{Rows: []block.Object{{ID: 1}}}, new(block.Measurement))
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != tc.want {
				t.Errorf("group: flag %s: %v after %s, want %s", tc.flag, err, time.Since(start), tc.want)
			}
		}
	})
}

func TestPlacementLimits(t *testing.T) {
	q, target := placementPrinter(t, `echo 'Dataset lab pool/fs [ZPL], ID 17, cr_txg 4, 1234, 32000001 objects'`)
	_, err := q.Placement(t.Context(), Local{}, target, block.Topology{})
	if !errors.Is(err, block.ErrLimit) || err.Error() != "inspection limit exceeded; no result saved" || PlacementFailure(err) != "output limit" {
		t.Error(err, PlacementFailure(err))
	}
	p, err := q.objectRead(t.Context(), Local{ZDBOutputLimit: 10}, target, Selection{}, true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.measure(t.Context(), 4, block.Reservoir{Rows: []block.Object{{ID: 1, Kind: block.Volume}}}, new(block.Measurement))
	if PlacementFailure(err) != "output limit (10 bytes)" {
		t.Error("volume", err)
	}
	if !PlacementFatal(t.Context(), ErrTransport) || PlacementFatal(t.Context(), errors.Join(context.DeadlineExceeded, ErrTransport)) || !PlacementFatal(t.Context(), &OrphanError{}) {
		t.Error("transport or timeout misclassified")
	}
}

func TestPlacementNumericOperand(t *testing.T) {
	q, target := placementPrinter(t, `[ "$1" = -U ] && [ "$2" = '/data/cache file' ] && [ "$3" = -P ] && [ "$4" = -N ] && [ "$6" = 'lab pool/17' ] || exit 1
 echo "Dataset $DS [ZPL], ID 17, cr_txg 4, 1234, 1 objects"
 echo '    Object lvl iblk dblk dsize dnsize lsize %full type'
 echo ' 0 1 131072 512 0 512 512 100.00 DMU dnode'
 case "$5:$#:${7-}" in
 -dd:6:) printf ' 1 1 131072 512 0 512 512 100.00 ZFS plain file\n    Dnode slots:\n\tTotal used: 1\n\tMax used: 1\n\tPercent empty: 0.000000\n';;
 -dddddbbbbbb:7:0) printf '\tdnode flags: USED_BYTES\n\tdnode maxblkid: 0\nIndirect blocks:\n';;
 *) exit 1;; esac`)
	for _, child := range []string{"123", "0", "0x34"} {
		target.Name = "lab pool/" + child
		t.Setenv("DS", target.Name)
		g, err := q.Placement(t.Context(), Local{}, target, block.Topology{})
		if err != nil || len(g) != 1 || g[0].Bytes == nil {
			t.Errorf("%s: %v %+v", child, err, g)
		}
	}
	if _, err := q.Placement(t.Context(), Local{ZDBOutputLimit: 10}, target, block.Topology{}); PlacementFailure(err) != "output limit (10 bytes)" {
		t.Error(err)
	}
	t.Setenv("DS", "lab pool/other")
	if _, err := q.Placement(t.Context(), Local{}, target, block.Topology{}); !errors.Is(err, block.ErrFrame) {
		t.Error("wrong dataset", err)
	}
	for _, bad := range []block.Target{{Name: "lab pool/0"}, {Name: "lab pool/123", Objset: 1 << 48}, {Name: "other/123", Objset: 17}, {Name: "lab pool/123@s", Objset: 17}} {
		if _, err := q.Placement(t.Context(), Local{}, bad, block.Topology{}); !errors.Is(err, errDenied) {
			t.Error(bad, err)
		}
	}
	long := q
	long.Pool = strings.Repeat("a", 253)
	if _, err := long.Placement(t.Context(), Local{}, block.Target{Name: long.Pool + "/0", Objset: 17}, block.Topology{}); !errors.Is(err, errDenied) {
		t.Error("oversize numeric operand", err)
	}
	for _, args := range [][]string{{"-N", "-dd", "lab pool/17"}, {"-N", "-dddddbbbbbb", "lab pool/17", "0"}, {"-N", "-dd", "lab pool/0"}, {"-N", "-dd", "lab pool/0x11"}} {
		a := append([]string{"zdb", "-U", q.Cache, "-P"}, args...)
		if Check(a) == nil || check(append([]string{"sudo", "-n"}, a...), true) == nil {
			t.Error(a)
		}
	}
}

// One dominant directory and one dominant file. The remaining objects
// have a constant metadata charge, so extrapolation should be exact.
func TestPlacementSkewAndBatches(t *testing.T) {
	q, target := placementPrinter(t, `echo 'Dataset lab pool/fs [ZPL], ID 17, cr_txg 4, 1234, 10084 objects'
 cols='    Object lvl iblk dblk dsize dnsize lsize %full type'
 case "$4" in
 -dd) echo "$cols"; echo ' 0 1 131072 512 0 512 512 100.00 DMU dnode'
 awk 'BEGIN{for(i=1;i<=10084;i++) print i,2,131072,4096,(i==3||i==10084?1048576:8192),512,4096,"100.00",(i<=5042?"ZFS directory":"ZFS plain file")}'
 printf '    Dnode slots:\n\tTotal used: 10084\n\tMax used: 10084\n\tPercent empty: 0.000000\n';;
 -dddddbbbbbb) [ "$5" = 'lab pool/fs' ]; shift 5; echo "$#" >> "$LAB/batches"
 if [ "$1" = 0 ]; then echo "$cols"; printf ' 0 1 131072 512 0 512 512 100.00 DMU dnode\n\tdnode flags: USED_BYTES\n\tdnode maxblkid: 0\nIndirect blocks:\n';exit;fi
 printf '%s\n' "$@" | awk -v cols="$cols" '{
 i=$1;big=(i==3||i==10084);kind=(i<=5042?"ZFS directory":"ZFS plain file"); print cols
 print i,2,131072,4096,(big?1048576:8192),512,4096,"100.00",kind
 print "\tdnode flags: USED_BYTES\n\tdnode maxblkid: 0\nIndirect blocks:"
 for(j=1;j>=0;j--) printf "0 L%d DVA[0]=<%s> [L%d %s] fletcher4 lz4 unencrypted LE contiguous unique single size=%sL/1000P birth=42L/42P fill=1\n",j,(big?"1:0:20000":"0:0:1000"),j,kind,(j?"20000":"1000")
 print "\t\tsegment [0, 1000) size 4096"}' ;;
 *) exit 1;; esac`)
	g, err := q.Placement(t.Context(), Local{}, target, block.Topology{Classes: map[uint64]string{1: "special", 0: "normal"}})
	if err != nil || len(g) != 3 {
		t.Fatal(g, err)
	}
	for i, n := range map[int]int64{1: 2, 2: 1} {
		if v := g[i]; !v.Estimated || v.Population != 5042 || v.Bytes == nil || v.Bytes.Special != n*131072 || v.Bytes.Normal != n*5041*4096 {
			t.Errorf("%s: %+v", v.Type, v.Bytes)
		}
	}
	if b, err := os.ReadFile(filepath.Join(os.Getenv("LAB"), "batches")); err != nil || string(b) != "1\n3000\n300\n" {
		t.Error("batch sizes", string(b), err)
	}
}

func TestPlacementDiagnostic(t *testing.T) {
	q, target := placementPrinter(t, `echo 'Dataset lab pool/fs [ZPL], ID 17, cr_txg 4, 1234, 1 objects'
 echo '    Object lvl iblk dblk dsize dnsize lsize %full type'
 if [ "$4" = -dd ] || [ "$6" = 0 ];then echo ' 0 1 131072 512 0 512 512 100.00 DMU dnode';fi
 if [ "$4" = -dd ] || [ "$6" = 7 ];then echo ' 7 1 131072 512 0 512 512 100.00 ZFS directory';fi
 if [ "$4" = -dd ];then printf '    Dnode slots:\n\tTotal used: 1\n\tMax used: 7\n\tPercent empty: 85.714286\n';exit;fi
 printf '\tdnode flags: USED_BYTES\n\tdnode maxblkid: 0\nIndirect blocks:\n'
 if [ "$6" = 7 ];then echo ' 0 L0 PRIVATE_MARKER';fi`)
	groups, err := q.Placement(t.Context(), Local{}, target, block.Topology{})
	if err != nil || len(groups) != 2 || groups[0].Bytes == nil || groups[1].Unavailable != "object 7: block pointer syntax" || groups[1].Bytes != nil {
		t.Fatal(groups, err)
	}
	b, err := json.Marshal(groups)
	if err != nil || bytes.Contains(b, []byte("PRIVATE_MARKER")) {
		t.Fatal("raw printer text in diagnostic")
	}
}
