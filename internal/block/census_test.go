package block

import (
	"os"
	"strings"
	"testing"
)

func decodeCensus(t Target, raw string, lists bool) (*Census, error) {
	line, _, _ := strings.Cut(raw, "\n")
	h, err := t.Count([]byte(line))
	if err != nil {
		return nil, err
	}
	d := CensusDecoder{Target: t, Expected: h, Lists: lists}
	for l := range strings.Lines(raw) {
		if err := d.Line([]byte(strings.TrimSuffix(l, "\n"))); err != nil {
			return nil, err
		}
	}
	return d.Finish()
}
func TestDatasetCensus(t *testing.T) {
	for _, tc := range []struct {
		file, name                          string
		id, objects, payload, dead, entries uint64
	}{
		{"linux-head-dd", "tank/snaptest2", 281, 7, 52418560, 0, 0},
		{"linux-head-ddd", "tank/snaptest2", 281, 7, 52418560, 0, 6},
		{"linux-snap-ddd", "tank/snaptest2@s4", 401, 8, 419315712, 65536, 4},
		{"linux-clone-ddd", "tank/clone-s2", 269, 8, 314486784, 8192, 3},
		{"core-head-ddd", "Dev-Pool/ncdu-zfs-lab", 122932, 9, 10502144, 204800, 6},
		{"core-snap-ddd", "Dev-Pool/ncdu-zfs-lab@s4", 123039, 9, 83984384, 114688, 4},
		{"linux-volume-ddd", "tank/vol-thin", 729, 2, 315961344, 0, 3},
	} {
		raw, err := os.ReadFile("../../testdata/census/" + tc.file + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		vol := tc.id == 729
		target := Target{Name: tc.name, Objset: tc.id, Zvol: vol}
		lists := strings.HasSuffix(tc.file, "ddd")
		v, err := decodeCensus(target, string(raw), lists)
		if err != nil {
			t.Fatal(tc.file, err)
		}
		kind := File
		if vol {
			kind = Volume
		}
		if v.Objects != tc.objects || v.Slots != tc.objects || v.Types[kind].Disk != tc.payload || v.Dnode.Count != 1 {
			t.Fatal(tc.file, v)
		}
		if lists && (v.Dead.Used != tc.dead || v.Dead.Entries != tc.entries) || !lists && v.Dead != nil {
			t.Fatal(tc.file, "deadlist")
		}
		if (v.Live != nil) != (tc.id == 269) || v.Live != nil && (v.Live.Used != 8192 || v.Live.Entries != 1) {
			t.Fatal(tc.file, "livelist")
		}
		if tc.id == 122932 && (v.Accounting.Disk != 24576 || v.MaxSlot != 257 || v.EmptyPercent != 96.498054) {
			t.Fatal(v)
		}
		if v.Remap != nil {
			t.Fatal("unexpected shape")
		}
	}
}

// 2.3.9 zdb.c:3198-3218, 3981-3985, 4304-4366. Different compressed
// and uncompressed fields and a two-slot object catch accounting swaps.
const typed239 = `Dataset lab pool/my fs [ZPL], ID 123, cr_txg 7, 4096, 1 objects
    Deadlist: 8192 (4096/32768 comp), 3 entries
ds_remap_deadlist:
    Deadlist: 0 (0/0 comp), 0 entries
    Object  lvl   iblk   dblk  dsize  dnsize  lsize   %full  type
         0    1  131072  16384  4096  512  16384  100.00  DMU dnode
         3    1  131072  16384  0  1024  16384  100.00  ZFS directory (K=fletcher4) (Z=lz4)
    Dnode slots:
	Total used: 2
	Max used: 4
	Percent empty: 50.000000
`

func TestCensusStructuralGuard(t *testing.T) {
	target := Target{Name: "lab pool/my fs", Objset: 123}
	v, err := decodeCensus(target, typed239, true)
	if err != nil || *v.Dead.Compressed != 4096 || *v.Dead.Uncompressed != 32768 || v.Remap == nil || v.Types[Directory].Count != 1 {
		t.Fatal(v, err)
	}
	for _, legacy := range []string{"    old-format deadlist: object 37, 6 blkptrs, 2048", "    old-format deadlist: object 37, 6 blkptrs, 1 freed, 2048"} {
		text := strings.Replace(typed239, "    Deadlist: 8192 (4096/32768 comp), 3 entries", legacy, 1)
		got, err := decodeCensus(target, text, true)
		if err != nil || !got.Dead.Legacy || got.Dead.Entries != 6 || got.Dead.Compressed != nil {
			t.Fatal(err)
		}
	}
	noLists := typed239
	noLists = strings.Replace(noLists, "    Deadlist: 8192 (4096/32768 comp), 3 entries\n", "", 1)
	noLists = strings.Replace(noLists, "    Deadlist: 0 (0/0 comp), 0 entries\n", "", 1)
	if got, err := decodeCensus(target, noLists, false); err != nil || got.Remap != nil {
		t.Fatal("-dd remap marker", err)
	}
	for _, bad := range []string{
		strings.Replace(typed239, "1 objects", "2 objects", 1), strings.Replace(typed239, "ID 123", "ID 12", 1),
		strings.Replace(typed239, "ZFS directory", "unknown name", 1), strings.Replace(typed239, "Total used: 2", "Total used: 1", 1),
		strings.Replace(typed239, "Max used: 4", "Max used: 3", 1), strings.Replace(typed239, "50.000000", "NaN", 1),
		strings.Replace(typed239, "ds_remap_deadlist:\n", "", 1), typed239 + typed239, typed239[:len(typed239)-6],
	} {
		if got, err := decodeCensus(target, bad, true); err == nil || got != nil {
			t.Fatal("accepted malformed census")
		}
	}
	const zil = "    ZIL header: claim_txg 0, claim_blk_seq 0, claim_lr_seq 0 replay_seq 0, flags 0x0\n"
	for _, field := range []string{"\t\tTX_CREATE len  88, txg 7, seq 1\n\t\t\tname=", "\tpath\t", "\ttarget\t", "\t\tuser.attr = ", "\t\tdirent "} {
		for _, line := range strings.Split(strings.TrimSpace(typed239), "\n") {
			injected := strings.Replace(typed239, "    Deadlist:", zil+field+"private\n"+line+"\n    Deadlist:", 1)
			if got, err := decodeCensus(target, injected, true); err == nil || got != nil || strings.Contains(err.Error(), "private") {
				t.Fatal("injection admitted")
			}
		}
	}
}
