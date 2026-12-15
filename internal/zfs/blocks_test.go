package zfs

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/runner"
)

func TestSanitizedBlockCache(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	const canary = "MUST_NOT_APPEAR"
	// A symlink bonus and xattr containing the same private marker.
	raw := `Dataset tank/fs [ZPL], ID 9, cr_txg 4, 1234, 1 objects, rootbp MUST_NOT_APPEAR
    Object  lvl   iblk   dblk  dsize  dnsize  lsize   %full  type
         9    1  131072    512      0     512    512    0.00  ZFS plain file
	dnode flags: USED_BYTES
	dnode maxblkid: 0
	path	/MUST_NOT_APPEAR
	target	MUST_NOT_APPEAR
	gen	12
	mode	120777
	size	15
	SA xattrs: 19 bytes, 1 entries
		MUST_NOT_APPEAR = \115\125
Indirect blocks:
`
	s := &block.Summary{}
	d := block.Decoder{Target: block.Target{Name: "tank/fs", Objset: 9}, Creation: 4, Summary: s, Want: []block.Object{{ID: 9, Levels: 1, Indirect: 131072, Block: 512, Span: 512, Kind: block.File}}}
	for line := range strings.Lines(raw) {
		if err := d.Line([]byte(strings.TrimSuffix(line, "\n"))); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Finish(); err != nil || s.Skipped != 1 || s.Objects != 0 {
		t.Fatal(err)
	}
	p := BlockPlan{Scope: BlockScope{PoolGUID: "123"}, key: "blocks-v1-synthetic.json"}
	r := &BlockReport{At: time.Now(), Source: p.key, Summary: s, Selected: 1, Eligible: 1}
	if err := p.SaveBlocks(r); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "ncdu-zfs", "123", p.key)
	b, err := os.ReadFile(file)
	if err != nil || bytes.Contains(b, []byte(canary)) || bytes.Contains(b, []byte(`\115`)) {
		t.Fatal("disclosure")
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("not private")
	}
	if got, err := p.CachedBlocks(); err != nil || got == nil || got.Summary.Skipped != 1 {
		t.Fatal(err)
	}
}

type frameIdentity struct{}

func (frameIdentity) Run(_ context.Context, a []string) (runner.Result, error) {
	if a[3] == "-o" {
		return runner.Result{Stdout: []byte("tank/fs\t9\t17\tfilesystem\n")}, nil
	}
	return runner.Result{}, nil
}

func printerFrame(t *testing.T, version, flags, mode, tail string) (*block.Summary, error) {
	t.Helper()
	scope := BlockScope{Name: "tank/fs", GUID: "9", Build: "zfs-" + version}
	target, _, err := (Collector{Runner: frameIdentity{}}).blockIdentity(t.Context(), scope)
	if err != nil {
		t.Fatal(err)
	}
	text := `Dataset tank/fs [ZPL], ID 17, cr_txg 4, 4096, 1 objects
    Object  lvl   iblk   dblk  dsize  dnsize  lsize   %full  type
    2  1  131072  4096  4096  512  4096  100.00  ZFS plain file
` + "\tdnode flags: USED_BYTES" + flags + "\n\tdnode maxblkid: 0\n\tgen\t12\n\tmode\t" + mode + "\n\tsize\t0\n" + tail
	d := block.Decoder{Target: target, Creation: 4, Summary: &block.Summary{}, Want: []block.Object{{ID: 2, Levels: 1, Indirect: 131072, Block: 4096, Disk: 4096, Span: 4096, Kind: block.File}}}
	for l := range strings.Lines(text) {
		if err := d.Line([]byte(strings.TrimSuffix(l, "\n"))); err != nil {
			return nil, err
		}
	}
	return d.Summary, d.Finish()
}

func TestGangCopyLabels(t *testing.T) {
	for _, version := range []string{"2.1.14-1", "2.2.2-0ubuntu9.5", "2.3.9+qs1"} {
		for n, prefix := range []string{
			"DVA[0]=<0:1000:2000>",
			"DVA[0]=<0:1000:2000> DVA[1]=<1:2000:2000>",
			"DVA[0]=<0:1000:2000> DVA[1]=<1:2000:2000> DVA[2]=<2:3000:1000>",
		} {
			for _, layout := range []string{"contiguous", "gang"} {
				for i, label := range []string{"zero", "single", "double", "triple"} {
					row := fmt.Sprintf("Indirect blocks:\n 0 L0 %s [L0 ZFS plain file] fletcher4 lz4 unencrypted LE %s unique %s "+
						"size=1000L/1000P birth=65L/65P fill=1 cksum=1:2:3:4\n\t\tsegment [0000000000000000, 0000000000001000) size 4096\n", prefix, layout, label)
					s, err := printerFrame(t, version, "", "100644", row)
					want := i == n+1 || layout == "gang" && i == n && !strings.HasPrefix(version, "2.3.")
					if (err == nil) != want || want && (s.Copies[n+1] != 1 || len(s.Top) != n+1) {
						t.Errorf("%s %d-DVA %s %s: %v", version, n+1, layout, label, err)
					}
				}
			}
		}
	}
}

func TestLegacySpillOnly(t *testing.T) {
	for _, version := range []string{"2.1.14-1", "2.2.2", "2.3.9"} {
		for _, flag := range []string{"", " SPILL_BLKPTR"} {
			s, err := printerFrame(t, version, flag, "100644", "Indirect blocks:\n")
			want := flag != "" && version == "2.1.14-1"
			if (err == nil) != want || want && (s.Pointers != 0 || s.Objects != 1) {
				t.Errorf("%s flags %q: %v", version, flag, err)
			}
		}
	}
}

func TestSkippedObjectAccounting(t *testing.T) {
	const spill = "Spill block: DVA[0]=<0:1000:1000> [L0 System attributes] fletcher4 lz4 unencrypted LE contiguous unique single size=1000L/1000P birth=42L/42P fill=1\n"
	const hole = " 0 L0 HOLE [L0 ZFS plain file] size=1000L birth=42L\n"
	for _, suffix := range []string{"", hole} {
		s, err := printerFrame(t, "2.2.2", " SPILL_BLKPTR", "120777", spill+"Indirect blocks:\n"+suffix)
		if err != nil || !reflect.DeepEqual(s, &block.Summary{Skipped: 1}) {
			t.Errorf("skipped object contributed: %v", err)
		}
	}
}

func TestPlacementTopology(t *testing.T) {
	nodes := []DiskNode{
		{Depth: 1, ID: 0, GUID: "10"}, {Depth: 1, ID: 1, GUID: "11", Created: 70},
		{Depth: 2, ID: 0, GUID: "15", Created: 2}, {Depth: 1, ID: 2, GUID: "12", Created: 42},
		{Depth: 1, ID: 3, GUID: "13", Removing: true, Created: 3},
		{Depth: 1, ID: 4, GUID: "14", Kind: "indirect", Created: 4},
		{Depth: 1, ID: 5, GUID: "16", Kind: "hole", Created: 5},
	}
	classes := map[string]string{"10": "normal", "11": "special", "12": "special", "13": "special", "14": "special", "15": "special", "16": "special"}
	top := blockTopology(nodes, classes)
	if top.Created != 42 || !reflect.DeepEqual(top.Classes, map[uint64]string{0: "normal", 1: "special", 2: "special", 3: "unresolved", 4: "unresolved", 5: "unresolved"}) {
		t.Fatal(top)
	}
	nodes[1].Created = 0
	if blockTopology(nodes, classes).Created != 0 {
		t.Fatal("invented a birth boundary")
	}
}

func TestPlacementCache(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	p := PlacementPlan{config: EvidencePlan{Query: runner.Inspection{Pool: "tank", GUID: "123", Cache: "/cache", Flag: "-C"}}}
	now := time.Now().Add(-time.Minute)
	total := PlacementTotal{Bytes: &block.Split{Special: 4096, Total: 4096}}
	v := Placement{Pool: "tank", SpecialIDs: []uint64{1}, PlacementTotal: total,
		StartedAt: now.Add(-time.Second), FinishedAt: now, Duration: time.Second,
		Datasets: []DatasetPlacement{{Name: "tank", PlacementTotal: total,
			Types: []runner.PlacementGroup{{Type: "dnodes", Population: 1, Sampled: 1, Bytes: total.Bytes}},
		}},
	}
	if err := p.Save(&v); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ncdu-zfs", "123", p.file(false))
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := p.Cached(); got != nil || err == nil {
		t.Fatal("accepted noncanonical cache")
	}
	v.Datasets[0].Partial = true
	if err := p.Save(&v); err != nil {
		t.Fatal(err)
	}
	if got, err := p.Cached(); got != nil || err == nil {
		t.Error("incomplete dataset presented as complete")
	}
	v.Datasets[0].Partial = false
	if err := p.Save(&v); err != nil {
		t.Fatal(err)
	}
	v.Partial = true
	v.Bytes = nil
	v.Datasets = []DatasetPlacement{{Name: "tank", Unavailable: "timeout", PlacementTotal: PlacementTotal{Partial: true}}}
	v.StartedAt = now
	v.FinishedAt = v.StartedAt.Add(time.Second)
	if err := p.Save(&v); err != nil {
		t.Fatal(err)
	}
	if got, err := p.Cached(); err != nil || got == nil || !got.Partial || got.Bytes != nil {
		t.Fatal("missing partial", got, err)
	}
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, raw) {
		t.Fatal("partial overwrote complete")
	}
}
