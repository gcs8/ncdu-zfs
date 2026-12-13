package block

import (
	"errors"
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

// An opcode outside the version's table is unknown output, not an active
// ZIL that -dd would accept: don't send the user there.
func TestCensusUnknownOpcode(t *testing.T) {
	const header = "    ZIL header: claim_txg 0, claim_blk_seq 0, claim_lr_seq 0 replay_seq 0, flags 0x0\n"
	first, body, _ := strings.Cut(typed239, "\n")
	for build, op := range map[string]string{"zfs-2.2.2": "TX_UNKNOWN", "zfs-2.1.14": "TX_SETSAXATTR"} {
		log := "\t\t" + op + " len 64, txg 1, seq 1\n"
		_, err := decodeCensus(Target{Name: "lab pool/my fs", Objset: 123, Build: build}, first+"\n"+header+log+body, true)
		if !errors.Is(err, ErrFrame) || errors.Is(err, ErrActiveZIL) {
			t.Errorf("%s %s: got %v, want ErrFrame", build, op, err)
		}
	}
}

func TestCensusZIL(t *testing.T) {
	const header = "    ZIL header: claim_txg 0, claim_blk_seq 0, claim_lr_seq 0 replay_seq 0, flags 0x0\n"
	const write = "\t\tTX_WRITE            len    128, txg 591, seq 1\n"
	const create = "\t\tCI-TX_CREATE len 88, txg 591, seq 2\n"
	const stats = "\t\tTotal 2\n\t\tTX_CREATE 1\n\t\tTX_WRITE 1\n"
	first, body, _ := strings.Cut(typed239, "\n")
	_, table, _ := strings.Cut(body, "    Object")
	check := func(build, log string, valid bool) {
		t.Helper()
		tail := body
		if build == "" {
			tail = "    Object" + table
		}
		v, err := decodeCensus(Target{Name: "lab pool/my fs", Objset: 123, Build: build}, first+"\n"+header+log+tail, build != "")
		if (err == nil) != valid || (v != nil) != valid {
			t.Errorf("%s want valid=%t: %v", build, valid, err)
		}
	}
	check("", write+create+stats, true)
	for _, bad := range []string{write, create + create + stats, write + create + strings.Replace(stats, "TX_WRITE 1", "TX_WRITE 0", 1),
		write + create + strings.Replace(stats, "Total 2", "Total 3", 1), "\t\tTX_OTHER len 88, txg 1, seq 1\n\t\tTotal 1\n\t\tTX_OTHER 1\n"} {
		check("", bad, false)
	}
	// print_log_stats(3) includes zero counts in enum order, ending at
	// WRITE2 in 2.1.14 or CLONE_RANGE in 2.2.2 and 2.3.9.
	const zero = "\t\tTX_CREATE 0\n\t\tTX_MKDIR 0\n\t\tTX_MKXATTR 0\n" +
		"\t\tTX_SYMLINK 0\n\t\tTX_REMOVE 0\n\t\tTX_RMDIR 0\n\t\tTX_LINK 0\n\t\tTX_RENAME 0\n"
	const old = "\t\tTotal 1\n" + zero + "\t\tTX_WRITE 1\n" +
		"\t\tTX_TRUNCATE 0\n\t\tTX_SETATTR 0\n\t\tTX_ACL_V0 0\n\t\tTX_ACL_ACL 0\n" +
		"\t\tTX_CREATE_ACL 0\n\t\tTX_CREATE_ATTR 0\n\t\tTX_CREATE_ACL_ATTR 0\n" +
		"\t\tTX_MKDIR_ACL 0\n\t\tTX_MKDIR_ATTR 0\n\t\tTX_MKDIR_ACL_ATTR 0\n\t\tTX_WRITE2 0\n"
	const modern = old + "\t\tTX_SETSAXATTR 0\n\t\tTX_RENAME_EXCHANGE 0\n" +
		"\t\tTX_RENAME_WHITEOUT 0\n\t\tTX_CLONE_RANGE 0\n"
	const detail = "\t\t\tfoid 1, offset a, length 1000\n"
	check("zfs-2.1.14", write+detail+old, true)
	check("zfs-2.2.2", write+detail+modern, true)
	check("zfs-2.3.9", write+"\t\t\t(encrypted)\n"+modern, true)
	for _, bad := range []string{write + modern, write + detail + old, write + detail + detail + modern,
		write + detail + strings.Replace(modern, "TX_WRITE 1", "TX_WRITE 0", 1),
		write + detail + strings.Replace(modern, "TX_ACL_V0 0", "TX_ACL_V0 1", 1)} {
		check("zfs-2.2.2", bad, false)
	}
	const bp = "\t\t\t[1/1] DVA[0]=<0:1000:2000> [L0 ZFS plain file] fletcher4 lz4 unencrypted LE contiguous unique single size=10000L/2000P birth=65L/65P fill=1 cksum=0000000000000001:0000000000000002:0000000000000003:0000000000000004\n"
	for op, details := range map[string]string{
		"TX_WRITE2": detail, "TX_TRUNCATE": "\t\t\tfoid 2, offset 0xa, length 0x1\n",
		"TX_ACL_V0": "\t\t\tfoid 1, aclcnt 2\n", "TX_ACL_ACL": "\t\t\tfoid 1, aclcnt 2\n",
		"TX_SETATTR":     "\t\t\tfoid 1, mask 0x202\n\t\t\tAT_MODE  644\n\t\t\tAT_MTIME 1.000000000 Thu Jan  1 00:00:01 1970\n",
		"TX_MKXATTR":     "\t\t\tThu Jan  1 00:00:01 1970\n\t\t\tdoid 1, foid 2, slots 1, mode 755\n\t\t\tuid 0, gid 0, gen 1, rdev 0x0\n",
		"TX_CLONE_RANGE": "\t\t\tfoid 1, offset 0, length 10000, blksize 10000\n" + bp,
	} {
		log := strings.Replace(write, "TX_WRITE", op, 1) + details + strings.NewReplacer("TX_WRITE 1", "TX_WRITE 0", op+" 0", op+" 1").Replace(modern)
		check("zfs-2.2.2", log, true)
		check("zfs-2.2.2", strings.Replace(log, strings.TrimSuffix(details, "\n"), strings.TrimSuffix(details, "\n")+" bogus", 1), false)
		if op == "TX_CLONE_RANGE" {
			check("zfs-2.3.9", strings.Replace(log, bp, "", 1), true)
			check("zfs-2.2.2", strings.Replace(log, "1/1", "1/2", 1), false)
			check("zfs-2.2.2", strings.Replace(log, "fletcher4", "unknown", 1), false)
			check("zfs-2.2.2", strings.Replace(log, bp, strings.Replace(bp, "1/1", "1/2", 1)+"\t\t\t[2/2] HOLE [L0 unallocated] size=200L birth=0L\n", 1), true)
		}
	}
	for _, op := range strings.Fields("CREATE CREATE_ACL CREATE_ATTR CREATE_ACL_ATTR MKDIR MKDIR_ACL MKDIR_ATTR MKDIR_ACL_ATTR SYMLINK REMOVE RMDIR LINK RENAME RENAME_EXCHANGE RENAME_WHITEOUT SETSAXATTR") {
		d := CensusDecoder{Target: Target{Name: "lab pool/my fs", Objset: 123}, Expected: Header{Creation: 7, Objects: 1}, Lists: true}
		for _, line := range []string{first, strings.TrimSuffix(header, "\n")} {
			if err := d.Line([]byte(line)); err != nil {
				t.Fatal(err)
			}
		}
		// No detail (even an apparent encrypted marker) has arrived yet.
		err := d.Line([]byte(strings.TrimSuffix(strings.Replace(create, "CREATE", op, 1), "\n")))
		if err == nil || !strings.Contains(err.Error(), "active ZIL") {
			t.Fatalf("%s header: %v", op, err)
		}
	}
}
