package zfs

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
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
