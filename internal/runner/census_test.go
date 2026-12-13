package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
)

func TestCensusBoundary(t *testing.T) {
	ctx := t.Context()
	q := Inspection{Pool: "lab pool", GUID: "42", Cache: "/data/cache file", Flag: "-C", Sudo: true}
	for _, name := range []string{"lab pool", "lab pool/my fs", "lab pool/my fs@two words"} {
		p, err := q.CensusRead(ctx, Local{Sudo: true}, block.Target{Name: name, Objset: 17})
		if err != nil {
			t.Fatal(err)
		}
		if name == q.Pool {
			name += "/"
		}
		if _, err := p.Detail(true); err == nil {
			t.Fatal("no count")
		}
		for _, flag := range []string{"-d", "-dd", "-ddd"} {
			if flag != "-d" {
				p.at = time.Now()
				p.header.Objects = block.MaxCensus
				p, err = p.Detail(flag == "-ddd")
				if err != nil {
					t.Fatal(err)
				}
			}
			argv := p.Command()
			if !slices.Equal(argv, []string{"sudo", "-n", "zdb", "-U", q.Cache, "-P", flag, name}) || Check(argv[2:]) == nil || check(argv, true) == nil {
				t.Fatal(argv)
			}
		}
	}
	for _, name := range []string{"lab pool/0x", "lab pool/123", "elsewhere/fs", "lab pool/fs@a%b", "lab pool/fs\nforged"} {
		if _, err := q.CensusRead(ctx, Local{}, block.Target{Name: name, Objset: 1}); err == nil {
			t.Fatal(name)
		}
	}
	rec, err := NewRecord(filepath.Join(t.TempDir(), "rec"), Local{}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []Runner{rec, &Replay{}} {
		if _, err := q.CensusRead(ctx, r, block.Target{Name: "lab pool/fs", Objset: 1}); !errors.Is(err, ErrEvidenceMode) {
			t.Fatal(err)
		}
	}
}

func TestCensusLimits(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	t.Setenv("LAB", dir)
	const script = `#!/bin/sh
 if [ "$4" = -d ];then printf 'Dataset tank/fs [ZPL], ID 7, cr_txg 12, 0, %s objects\n' "$N";exit;fi
 touch "$LAB/launched"
 if [ "$4" = -ddd ];then exec sleep 20;fi
 printf 'Dataset tank/fs [ZPL], ID 7, cr_txg 12, 0, 1 objects\n    ZIL header: claim_txg 0, claim_blk_seq 0, claim_lr_seq 0 replay_seq 0, flags 0x0\n\t\tTX_CREATE len 64, txg 7, seq 1\n\t\t\tprivate-canary\n    Deadlist: 999 (0/0 comp), 1 entries\n'`
	if err := os.WriteFile(filepath.Join(dir, "zdb"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	q := Inspection{Pool: "tank", GUID: "42", Cache: "/data/cache", Flag: "-C"}
	ctx := t.Context()
	p, err := q.CensusRead(ctx, Local{}, block.Target{Name: "tank/fs", Objset: 7})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("N", "65537")
	large, h, err := p.Count(ctx)
	if err != nil || h.Objects != 65537 {
		t.Fatal(err)
	}
	h.Objects = 1
	if _, err := large.Detail(false); err == nil || !strings.Contains(err.Error(), "65536") {
		t.Fatal("oversize")
	}
	if data, err := large.Read(ctx); data != nil || err == nil {
		t.Fatal("bypassed count")
	}
	if _, err := os.Stat(filepath.Join(dir, "launched")); !os.IsNotExist(err) {
		t.Fatal("launched oversized walk")
	}
	t.Setenv("N", "1")
	small, _, err := p.Count(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := small.Read(ctx); err == nil {
		t.Fatal("count granted implicit detail")
	}
	objects, err := small.Detail(false)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := objects.Read(ctx); data != nil || !errors.Is(err, block.ErrFrame) || strings.Contains(err.Error(), "private-canary") {
		t.Fatal("bad framing or disclosure")
	}
	lists, err := small.Detail(true)
	if err != nil {
		t.Fatal(err)
	}
	stop, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if data, err := lists.Read(stop); data != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("cancellation lost", err)
	}
	small.at = time.Now().Add(-6 * time.Minute)
	if _, err := small.Detail(true); err == nil {
		t.Fatal("stale sizing")
	}
}

func TestCensusStreamLimits(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	t.Setenv("DATA", filepath.Join(dir, "out"))
	if err := os.WriteFile(filepath.Join(dir, "zdb"), []byte("#!/bin/sh\nexec cat \"$DATA\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	emit := func(raw string) {
		t.Helper()
		if err := os.WriteFile(os.Getenv("DATA"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile("../../testdata/census/linux-volume-ddd.txt")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	q := Inspection{Pool: "tank", GUID: "42", Cache: "/data/cache", Flag: "-C"}
	p, err := q.CensusRead(ctx, Local{}, block.Target{Name: "tank/vol-thin", Objset: 729, Zvol: true})
	if err != nil {
		t.Fatal(err)
	}
	header, _, _ := strings.Cut(string(raw), "\n")
	emit(header + "\n")
	p, _, err = p.Count(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p, err = p.Detail(true)
	if err != nil {
		t.Fatal(err)
	}
	const dead = "    Deadlist: 0 (0/0 comp), 3 entries"
	padded := func(n int) string {
		return strings.Replace(string(raw), dead, dead+strings.Repeat(" ", n-len(dead)), 1)
	}
	emit(padded(4096))
	if _, err := p.Read(ctx); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{padded(4097), strings.Repeat("x", 4097), strings.Repeat("x", 4097) + "\n"} {
		emit(input)
		if v, err := p.Read(ctx); v != nil || err == nil || !strings.Contains(err.Error(), "inspection output limit") {
			t.Errorf("raw line: %v", err)
		}
	}
	emit("row\n")
	if _, err := q.Inspect(ctx, Local{}, func([]byte) error { return block.ErrLimit }); err == nil || strings.Contains(err.Error(), "block") || !strings.Contains(err.Error(), "inspection limit") {
		t.Errorf("decoder limit: %v", err)
	}
	emit(strings.Replace(string(raw), dead, "\t\tTX_CREATE len 88, txg 1, seq 1\n\t\t\t(encrypted)\n"+dead, 1))
	if v, err := p.Read(ctx); v != nil || err == nil || !strings.Contains(err.Error(), "o (-dd)") || !strings.Contains(err.Error(), "TXG sync") || !strings.Contains(err.Error(), "snapshot") {
		t.Errorf("unsafe header: %v", err)
	}
}
