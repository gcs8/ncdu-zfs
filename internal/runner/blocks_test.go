package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gcs8/ncdu-zfs/internal/block"
)

func TestObjectReadGate(t *testing.T) {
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
