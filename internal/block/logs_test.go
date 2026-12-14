package block

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

func decodeLog(flag, build, text string) (*Logs, error) {
	d := LogDecoder{Flag: flag, Build: build, Target: Target{Name: "tank/a b", Objset: 12, Build: build}}
	for line := range strings.Lines(text) {
		if err := d.Line([]byte(strings.TrimSuffix(line, "\n"))); err != nil {
			return nil, err
		}
	}
	return d.Finish()
}

func TestIntentFraming(t *testing.T) {
	const ds = "Dataset tank/a b [ZPL], ID 12, cr_txg 18, 1000, 5 objects\n"
	const header = "    ZIL header: claim_txg 3, claim_blk_seq 4, claim_lr_seq 5 replay_seq 6, flags 0x2\n"
	const record = "\t\tCI-TX_WRITE            len    128, txg 591, seq 1\n"
	const stats = "\t\tTotal 1\n\t\tTX_WRITE 1\n"
	const full = ds + header + record + stats
	for _, v := range []string{"zfs-2.1.14-1", "zfs-2.2.2-0ubuntu9.5", "zfs-2.3.9+qs"} {
		e, err := decodeLog("-ii", v, full)
		if err != nil || e.Intent.Header.Replay != 6 || e.Intent.Counts["TX_WRITE"] != 1 {
			t.Fatal(v, e, err)
		}
		e, err = decodeLog("-i", v, ds)
		if err != nil || e.Intent.Header != nil {
			t.Fatal(v, err)
		}
		_, err = decodeLog("-ii", v, strings.ReplaceAll(full, "TX_WRITE", "TX_CLONE_RANGE"))
		if (err != nil) != strings.HasPrefix(v, "zfs-2.1.") {
			t.Fatal(v, err)
		}
	}
	for _, bad := range []string{"", header, ds + header + header, ds + record + stats, ds + header + record, full + stats, ds + header + record + record + strings.ReplaceAll(stats, "1", "2"), full + "\t\t\tname=private", strings.Replace(full, "12,", "13,", 1), strings.Replace(full, "Total 1", "Total 2", 1), strings.Replace(full, "seq 1", "seq 18446744073709551616", 1)} {
		if e, err := decodeLog("-ii", "zfs-2.2.2", bad); err == nil || e != nil || strings.Contains(err.Error(), "private") {
			t.Fatal("accepted or exposed bad frame")
		}
	}
	if _, err := decodeLog("-i", "zfs-2.2.2", full); err == nil {
		t.Fatal("records at -i")
	}
	var flood strings.Builder
	flood.WriteString(ds + header)
	for i := range MaxLogRecords + 1 {
		flood.WriteString(strings.Replace(record, "seq 1", "seq "+strconv.Itoa(i+1), 1))
	}
	if _, err := decodeLog("-ii", "zfs-2.2.2", flood.String()); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
}

func TestHistoryRequiresTimestamp(t *testing.T) {
	const stamp = "2025-02-01.23:01:11 "
	const legacy = "[internal pool import txg:8] private"
	for _, v := range []string{"zfs-2.2.2", "zfs-2.3.9"} {
		e, err := decodeLog("-h", v, "History:\n "+stamp+legacy)
		if err != nil || len(e.Events) != 1 || e.Events[0].Category != "import" || *e.Events[0].TXG != 8 {
			t.Fatal("dated legacy event", v, err)
		}
		for i, row := range []string{
			stamp + "zfs set com.example:note=line1\n line2 tank",
			stamp + "ioctl set_prop\n    input:\n        note: line1\n zfs destroy tank/private",
			"  1234567890123456789[internal x",
			" " + stamp + "zfs create tank/private",
			"  " + legacy,
			" [txg:42] snapshot private",
			" ioctl create",
		} {
			if e, err := decodeLog("-h", v, "History:\n"+row+"\n"); e != nil || err != ErrFrame {
				t.Errorf("%s case %d: expected generic framing error and no events", v, i)
			}
		}
		if (&Logs{Events: []Event{{Category: "destroy"}}}).Valid("-h", v) {
			t.Error("accepted undated cached event", v)
		}
	}
}

func TestHistoryProjection(t *testing.T) {
	const stamp = "2025-02-01.23:01:11 "
	const start = "History:\n" + stamp
	if empty, err := decodeLog("-h", "zfs-2.2.2", "History:\n"); err != nil || len(empty.Events) != 0 {
		t.Fatal(err)
	}
	const modern = start + "zfs set private=value tank/name\n" + stamp + "[txg:999] snapshot tank/name@private (123)\n" + stamp + "ioctl create\n    input:\n        private: 'value'\n    output:\n        nested: private\n    errno: 5\n" + stamp + "unknown private\n"
	for _, v := range []string{"zfs-2.2.2", "zfs-2.3.9+qs"} {
		e, err := decodeLog("-h", v, modern)
		if err != nil || len(e.Events) != 4 || *e.Events[1].TXG != 999 || e.Events[0].Category != "set property" || e.Events[1].Category != "snapshot" || e.Events[3].Category != "other" {
			t.Fatal(e, err)
		}
		b, _ := json.Marshal(e)
		for _, s := range []string{"private", "tank", "value", "ioctl", "zfs"} {
			if strings.Contains(string(b), s) {
				t.Fatal("sensitive history escaped")
			}
		}
	}
	e, err := decodeLog("-h", "zfs-2.1.14", start+"[internal pool import txg:8] private\n"+stamp+"  zfs create private")
	if err != nil || len(e.Events) != 2 || e.Events[1].Category != "create" || e.Events[0].Category != "import" || *e.Events[0].TXG != 8 {
		t.Fatal(err)
	}
	for _, bad := range []string{"", start + "[txg:-1] snapshot", start + "ioctl create\n    input:\n    input:", start + "other\n        data", start + "unknown\nHistory:", "History:\ninvalid", strings.Replace(start, "02-01", "02-31", 1) + "zfs set"} {
		if e, err := decodeLog("-h", "zfs-2.2.2", bad); err == nil || e != nil {
			t.Fatal("accepted bad history")
		}
	}
	for _, v := range []string{"zfs-2.1.14", "zfs-2.3.90", ""} {
		if _, err := decodeLog("-h", v, modern); err == nil {
			t.Fatal(v)
		}
	}
}

func TestLongHistory(t *testing.T) {
	const n = 200003
	d := LogDecoder{Flag: "-h", Build: "zfs-2.3.9"}
	if err := d.Line([]byte("History:")); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	stamp := func(i int) string { return start.Add(time.Duration(i) * time.Second).Format(historyTime) }
	for i := 1; i <= n; i++ {
		op := "zfs unknown" + strconv.Itoa(i)
		if i%2 == 0 {
			op = "[txg:" + strconv.Itoa(i) + "] snapshot private"
		}
		if err := d.Line([]byte(stamp(i) + " " + op)); err != nil {
			t.Fatalf("event %d: %v", i, err)
		}
	}
	l, err := d.Finish()
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Events) != MaxLogRecords || cap(l.Events) != MaxLogRecords {
		t.Fatalf("retained len=%d cap=%d", len(l.Events), cap(l.Events))
	}
	h := l.History
	snap, other := h.ByCategory["snapshot"], h.ByCategory["other"]
	if len(h.ByCategory) != 2 || h.All.Count != n || h.All.First != stamp(1) || h.All.Last != stamp(n) ||
		snap.Count != n/2 || snap.First != stamp(2) || snap.Last != stamp(n-1) ||
		other != (EventStats{Count: n/2 + 1, First: stamp(1), Last: stamp(n)}) {
		t.Fatal("incorrect whole-stream summary")
	}
	for _, s := range []EventStats{h.All, snap} {
		if s.FirstTXG == nil || *s.FirstTXG != 2 || s.LastTXG == nil || *s.LastTXG != n-1 {
			t.Fatal("wrong TXG bounds")
		}
	}
	for j, e := range l.Events {
		i := n - MaxLogRecords + 1 + j
		if e.Time != stamp(i) ||
			i%2 == 0 && (e.Category != "snapshot" || e.TXG == nil || *e.TXG != uint64(i)) ||
			i%2 != 0 && (e.Category != "other" || e.TXG != nil) {
			t.Fatalf("wrong event at %d", j)
		}
	}
	// A cache entry can have valid events but untrusted summaries.
	snap.First = "private"
	h.ByCategory["snapshot"] = snap
	if l.Valid(d.Flag, d.Build) {
		t.Fatal("accepted free text in cached summary")
	}
}
