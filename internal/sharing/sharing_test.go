package sharing

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func decode(version int, flag, text string) (*Report, error) {
	d := Decoder{Version: version, Flag: flag}
	for row := range strings.Lines(text) {
		if err := d.Line([]byte(strings.TrimSuffix(row, "\n"))); err != nil {
			return nil, err
		}
	}
	return d.Finish()
}

func fixture(t *testing.T, name string) string {
	b, err := os.ReadFile("testdata/" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSharingWire(t *testing.T) {
	for i, name := range []string{"2.1.14-DD", "2.2.2-DD", "2.3.9-DD.synthetic"} {
		text := fixture(t, name)
		r, err := decode(i+1, "-DD", text)
		if err != nil || r.Budget() != nil {
			t.Fatal(name, err)
		}
		c := r.Tables[0].Classes[0]
		total := r.Histogram[len(r.Histogram)-1]
		if total.Referenced[3] != []string{"7M", "136M", "7M"}[i] || c.Name != "duplicate" {
			t.Fatal(name, r)
		}
		if i < 2 {
			if c.PerEntry == nil || c.Total != nil || c.PerEntry.Disk != []uint64{640, 243}[i] {
				t.Fatal(c)
			}
		} else {
			b, _ := json.Marshal(r)
			if c.PerEntry != nil || *c.Total != (Sizes{131072, 65536}) || !r.Tables[0].Flat || r.Tables[0].Logs[1].Entries != 1 || strings.Contains(string(b), "0000000000000001") {
				t.Fatal(name)
			}
		}
		for _, bad := range []string{strings.Replace(text, "Total", "3", 1), strings.Replace(text, "duplicate", "unique", 1), text + "DDT entries:\n", text[:strings.Index(text, "dedup =")]} {
			if _, err := decode(i+1, "-DD", bad); err == nil {
				t.Fatal(name, "accepted damaged table")
			}
		}
		if _, err := decode(i+1, "-D", text); err == nil {
			t.Fatal("verbosity mismatch")
		}
	}
	fast := fixture(t, "2.3.9-DD.synthetic")
	for _, bad := range []string{fixture(t, "2.2.2-DD"), strings.Replace(fast, "checkpoint:", "checksum:", 1), strings.Replace(fast, "[FLAT LOG]", "[FLAT]", 1), strings.Replace(fast, "log-sha256-1", "log-sha256-0", 1)} {
		if _, err := decode(3, "-DD", bad); err == nil {
			t.Fatal("mixed or malformed FDT")
		}
	}
}

func TestPendingFDT(t *testing.T) {
	text := fixture(t, "2.3.9-pending.synthetic")
	for _, flag := range []string{"-D", "-DD"} {
		r, err := decode(3, flag, text)
		if err != nil || !r.Empty || r.Budget() == nil || r.Ratio != nil || len(r.Histogram) != 0 {
			t.Errorf("%s: %v %v", flag, r, err)
		}
	}
	for _, bad := range []string{
		strings.Replace(text, "txg=9; entries=1", "txg=9; entries=0", 1),
		strings.Replace(text, "entries=1", "entries=2", 1),
		text[:strings.Index(text, "All DDTs")] + "DDT-sha512: version=0 [LEGACY]; flags=0x00; rootobj=1\nDDT-sha512-zap-unique: dspace=1; mspace=1; entries=1\nAll DDTs are empty\n",
	} {
		if _, err := decode(3, "-D", bad); err == nil {
			t.Error("accepted empty aggregate with an unshadowed ZAP")
		}
	}
}

func TestFDTLogPair(t *testing.T) {
	// zfs-2.3.9 ddt_log.c:135-139,674-677: created together, exactly one flushing.
	summary := `DDT-sha256: version=1 [FDT]; flags=0x03 [FLAT LOG]; rootobj=42
DDT-log-sha256-0: flags=0x00; obj=51; len=0; txg=0; entries=0
DDT-log-sha256-1: flags=0x01 [FLUSHING]; obj=52; len=4096; txg=7; entries=1

dedup = 1.00, compress = 1.00, copies = 1.00, dedup * compress / copies = 1.00
`
	if _, err := decode(3, "-D", summary); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(summary, "obj=51", "obj=0", 1),
		strings.Replace(summary, "0x01 [FLUSHING]", "0x00", 1),
		strings.Replace(summary, "0x00", "0x01 [FLUSHING]", 1),
	} {
		if _, err := decode(3, "-D", bad); err == nil {
			t.Error("accepted invalid log pair")
		}
	}
	prefix, pair, _ := strings.Cut(fixture(t, "2.3.9-mixed.synthetic"), "DDT-sha512:")
	key := "    checkpoint: " + strings.Repeat("0000000000000000:", 4) + "0000000000000000\n"
	for i, bad := range []string{
		strings.Replace(pair, "obj=0", "obj=53", 1),
		strings.Replace(pair, "len=0", "len=1", 1),
		strings.Replace(pair, "txg=0", "txg=1", 1),
		strings.Replace(pair, "entries=0", "entries=1", 1),
		strings.NewReplacer("0x00", "0x01 [FLUSHING]", "0x01 [FLUSHING]", "0x00").Replace(pair),
		strings.NewReplacer("0x01 [FLUSHING]", "0x03 [FLUSHING CHECKPOINT]", "\n\n", "\n"+key+"\n").Replace(pair),
		strings.Replace(pair, "DDT-log-sha512-0", "DDT-sha512-zap-unique: dspace=1; mspace=1; entries=1\nDDT-log-sha512-0", 1),
	} {
		if _, err := decode(3, "-D", prefix+"DDT-sha512:"+bad); err == nil {
			t.Error("accepted malformed uncreated logs", i)
		}
	}
}

func TestCloneWire(t *testing.T) {
	text := fixture(t, "2.2.2-TT")
	for _, version := range []int{2, 3} {
		r, err := decode(version, "-TT", text+"BRT: vdev 1: empty\n")
		if err != nil || r.Clone.Saved != 8388608 || r.Vdevs[0].Counts.Refs != 64 || r.Vdevs[1].Counts != nil {
			t.Fatal(err, r)
		}
		for _, bad := range []string{strings.Split(text, "\n")[0], text + "DVA   REFCNT\n", strings.Replace(text, "vdev 0", "vdev 1", 1), strings.Replace(text, "8388608", "0", 1)} {
			if _, err := decode(version, "-TT", bad); err == nil {
				t.Fatal("accepted incomplete BRT")
			}
		}
	}
	empty, _ := decode(2, "-T", "BRT: empty")
	no, _ := decode(3, "-T", "BRT: unsupported on this pool")
	zero, _ := decode(2, "-T", "BRT: used 0; saved 0; ratio 1.00x")
	if !empty.Empty || !no.Unsupported || zero.Clone == nil || zero.Empty {
		t.Fatal("empty, unsupported or zero conflated")
	}
}

func TestHistogramAdmission(t *testing.T) {
	for _, v := range []int{2, 3} {
		name := "2.2.2-DD"
		if v == 3 {
			name = "2.3.9-DD.synthetic"
		}
		r, err := decode(v, "-DD", fixture(t, name))
		if err != nil {
			t.Fatal(err)
		}
		c := &r.Tables[0].Classes[0]
		c.Entries = MaxEntries
		if r.Budget() != errEntries {
			t.Fatal("aggregate entry limit")
		}
		c.Entries = 2
		if v == 2 {
			c.PerEntry.Fill = ^uint64(0)
		} else {
			c.Total.Disk = MaxBytes
		}
		if r.Budget() != errSize {
			t.Fatal("overflow or aggregate bytes")
		}
	}
}
