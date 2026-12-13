package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
		if _, err := p.Read(t.Context(), 0); err == nil {
			t.Fatal("full walk without preflight")
		}
	}
	for _, bad := range []string{"other/data", "lab pool/0x34", "lab pool/123", "lab pool/fs@a%b", "lab pool/fs\nother", "lab pool/-x/../x"} {
		if _, err := q.ObjectRead(t.Context(), Local{}, block.Target{Name: bad, Objset: 1}, Selection{}); err == nil {
			t.Error(bad)
		}
	}
	for _, opt := range []string{"-dd", "-ddddd", "-dddddbbbbbb", "-dddddbbbbbbv", "-O"} {
		for _, id := range []string{"1", "01", "-1", "0x10", "2:8"} {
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
		sink := inspectionSink{visit: d.Line, cancel: stop, remaining: new(int(block.MaxBytes))}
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
	sink := inspectionSink{visit: func([]byte) error { return nil }, cancel: cancel, remaining: new(int(8))}
	if _, err := sink.Write([]byte("123456789")); err == nil || c.Err() == nil {
		t.Fatal("shared cap ignored")
	}
}
