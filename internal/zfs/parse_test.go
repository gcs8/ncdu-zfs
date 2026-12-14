package zfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
)

func TestVdevClasses(t *testing.T) {
	trees, err := ParseVdevs([]byte(`NAME FREE SIZE ALLOC HEALTH ALTROOT
tank 40 80 40 ONLINE -
  raidz1-0 30 60 30 ONLINE
special - - - -
  mirror-1 10 20 10 ONLINE
    a - 20 - ONLINE
    b - 20 - ONLINE
dedup - - - -
  dedup0 2 4 2 ONLINE
cache - - - -
  cache0 - 4 - ONLINE
spare - - - -
  c - 20 - AVAIL
next pool 1 2 1 ONLINE -
  /mnt/file vdev 1 2 1 ONLINE
`), []*model.Pool{{Name: "tank"}, {Name: "next pool"}})
	if err != nil {
		t.Fatal(err)
	}
	mirror := trees["tank"][1]
	if *mirror.Size != 20 ||
		*mirror.Allocated != 10 ||
		mirror.Children[1].Class != "special" ||
		mirror.Children[0].Allocated != nil ||
		trees["tank"][2].Class != "dedup" || trees["tank"][3].Class != "cache" ||
		len(trees["next pool"]) != 1 || trees["next pool"][0].Class != "normal" ||
		trees["next pool"][0].Name != "/mnt/file vdev" || trees["next pool"][0].Health != "ONLINE" {
		t.Fatal("misattributed allocation")
	}
}

func TestVdevPoolNames(t *testing.T) {
	for _, tc := range []struct{ name, values string }{
		{"cache", "- - - UNAVAIL -"},
		{"special", "- - - UNAVAIL -"},
		{"NAME ALLOC", "80 40 40 ONLINE -"},
		{"lab pool", "80 40 40 ONLINE /alt root"},
		{"lab  pool", "80 40 40 DEGRADED -"},
	} {
		data := "NAME SIZE ALLOC FREE HEALTH ALTROOT\n" + tc.name + " " + tc.values + "\n  disk 80 40 40 ONLINE\n"
		trees, err := ParseVdevs([]byte(data), []*model.Pool{{Name: "lab"}, {Name: tc.name}})
		if err != nil || len(trees[tc.name]) != 1 || trees[tc.name][0].Class != "normal" {
			t.Errorf("pool %q: %v, %v", tc.name, trees, err)
		}
	}
	for _, values := range []string{"80 40 40", "80 40 40 BROKEN -", "80 40 40 ONLINE"} {
		data := "NAME SIZE ALLOC FREE HEALTH ALTROOT\ntank " + values + "\n"
		if _, err := ParseVdevs([]byte(data), []*model.Pool{{Name: "tank"}}); err == nil {
			t.Errorf("accepted pool row %q", values)
		}
	}
}

func TestVdevClassOrPool(t *testing.T) {
	for _, class := range []string{"cache", "special"} {
		data := "NAME SIZE ALLOC FREE HEALTH ALTROOT\n" + class + " 80 40 40 ONLINE -\n  first 80 40 40 ONLINE\n" +
			"tank 80 40 40 ONLINE -\n" + class + " - - - -\n  second 80 40 40 ONLINE\n"
		trees, err := ParseVdevs([]byte(data), []*model.Pool{{Name: class}, {Name: "tank"}})
		if err != nil || len(trees[class]) != 1 || trees[class][0].Name != "first" ||
			len(trees["tank"]) != 1 || trees["tank"][0].Class != class {
			t.Errorf("class %s confused with pool: %v", class, err)
		}
	}
	for _, unknown := range []string{"cache", "tank new"} {
		data := "NAME SIZE ALLOC FREE HEALTH ALTROOT\ntank 80 40 40 ONLINE -\n" + unknown + " 20 10 10 ONLINE -\n"
		if _, err := ParseVdevs([]byte(data), []*model.Pool{{Name: "tank"}}); err == nil {
			t.Errorf("accepted unknown pool %q", unknown)
		}
	}
}

func TestPropertySources(t *testing.T) {
	for _, tc := range []struct {
		name, parent string
		valid        bool
	}{
		{"tank/jail/fs", "tank", true},
		{"tank/jail/fs@s", "tank/jail/fs", true},
		{"tank/jail/fs@s", "tank/jail", true},
		{"tank/jail/fs", "tank/jail/fs", false},
		{"tank/jail/fs", "tank/j", false},
		{"tank/jail/fs", "tank/other", false},
		{"tank", "tank", false},
	} {
		data := tc.name + "\tatime\tinherited from " + tc.parent + "\toff\n"
		_, err := ParseProperties([]byte(data), map[string]bool{tc.name: true, "tank/other": true}, nil)
		if (err == nil) != tc.valid {
			t.Errorf("%q from %q: %v", tc.name, tc.parent, err)
		}
	}
}

func TestNewPropertyBlocks(t *testing.T) {
	const note = "keep\ntank/new\ttype\tlocal\tvolume"
	const known = "tank\tapp:note\tlocal\t" + note + "\n"
	dataset := datasetStart(map[string]bool{"tank": true, "lab  pool": true})
	for _, tc := range []struct {
		name, first string
		start       propertyStart
	}{
		{"tank/new fs", "type\t-\tfilesystem", dataset},
		{"tank/vol", "type\t-\tvolume", dataset},
		{"lab  pool", "size\t-\t1024", poolStart},
		{"lab  pool/new", "type\t-\tfilesystem", dataset},
		{"tank/-new", "type\t-\tfilesystem", dataset},
		{"tank/ lead", "type\t-\tfilesystem", dataset},
	} {
		block := tc.name + "\t" + tc.first + "\n" + tc.name + "\tguid\t-\t42\n"
		for _, data := range []string{block + known, known + block} {
			p, err := ParseProperties([]byte(data), map[string]bool{"tank": true}, tc.start)
			if err != nil || p[tc.name]["guid"].Value != "42" || p["tank"]["app:note"].Value != note {
				t.Errorf("%q: %v, %v", data, p, err)
			}
		}
	}
	for _, tc := range []struct {
		row   string
		start propertyStart
	}{
		{"other/fs\ttype\t-\tfilesystem", dataset},
		{"tank/bad@name\ttype\t-\tvolume", dataset},
		{"tank/new\ttype\t-\tsnapshot", dataset},
		{"-bad\tsize\t-\t1024", poolStart},
		{"new\tsize\t-\tinvalid", poolStart},
		{"tank/other\ttype\t-\tfilesystem", nil},
	} {
		if p, err := ParseProperties([]byte(known+tc.row+"\n"), map[string]bool{"tank": true}, tc.start); err == nil || p != nil {
			t.Errorf("accepted ambiguous block %q: %v", tc.row, p)
		}
	}
}

func TestSnapshotGraph(t *testing.T) {
	const note = "first\tlocal\nsecond\tline\n" +
		"other\tused\tlocal\t1\ntank/a\tbad prop\tlocal\t2\ntank/a\tused\tinherited from other\t3"
	props, err := ParseProperties([]byte("tank/a\torigin\t-\ttank@base\n"+
		"tank/a\tquantastor:name\tinherited from tank\tpool\n"+
		"tank/a\torg.truenas:description\tinherited from tank\t"+note+"\r\n"+
		"tank/a\tused\t-\t-\r\n"), map[string]bool{"tank": true, "tank/a": true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := props["tank/a"]
	if _, ok := p["absent"]; ok ||
		p["used"].Value != "-" || p["org.truenas:description"].Value != note ||
		p.Number("used") != nil ||
		p["quantastor:name"].Source != "inherited from tank" {
		t.Fatal("property information lost")
	}
	snaps, err := ParseSnapshots([]byte("tank@later\t1\t45\t0\t1\t2\t3\t4\t1.25\t1\t-\ton\n" +
		"tank@base\t2\t9\t1\t-\t2\t3\t4\t1.00\t0\ttank/a,tank/b\toff\n"))
	if err != nil {
		t.Fatal(err)
	}
	a := &model.Dataset{Name: "tank/a", Props: p}
	root := &model.Dataset{Name: "tank"}
	i := model.Inventory{Datasets: map[string]*model.Dataset{"tank": root, "tank/a": a}}
	i.Link(snaps, nil)
	if a.DisplayName() != "a" ||
		i.OriginChain(a)[0] != root.Snapshots[0] ||
		len(a.Origin.Clones) != 2 ||
		a.Origin.Used != nil ||
		*snaps[0].CompressRatio != 1.25 ||
		!*snaps[0].DeferDestroy {
		t.Fatal("snapshot graph or order")
	}
}

func TestReclaimOutput(t *testing.T) {
	for input, want := range map[string]int64{
		"destroy\ttank@s\nreclaim\t0\n":   0,
		"would reclaim 1.5G":              1536 << 20,
		"would reclaim 1K\nreclaim\t1025": 1025,
	} {
		if n, err := ParseReclaim([]byte(input)); err != nil || n != want {
			t.Errorf("%q: %d %v", input, n, err)
		}
	}
	for _, input := range []string{"destroy\ttank@s", "reclaim\t-", "would reclaim 8EiB"} {
		if _, err := ParseReclaim([]byte(input)); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}

func TestFreeBSDARC(t *testing.T) {
	arc := ParseARC([]byte("kstat.zfs.misc.arcstats.size: 1024\nkstat.zfs.misc.arcstats.c_max: -\n"))
	if len(arc) != 1 || arc["size"] != 1024 {
		t.Fatal(arc)
	}
}

func TestZDB(t *testing.T) {
	for _, tc := range []struct {
		version                       string
		allocated, physical, metadata int64
	}{
		{"2.1.14", 232755200, 8096768, 0}, {"2.2.2", 4798337024, 120027136, 37130240},
	} {
		data, err := os.ReadFile("../../testdata/zdb/" + tc.version + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		z, err := ParseZDB(data)
		if err != nil {
			t.Fatal(err)
		}
		special, has := z.Classes["Special"]
		if z.BP.ASize != tc.allocated || z.Total.ASize != tc.allocated || len(z.Levels) != 6 || z.Levels[5].Level != "L0" ||
			len(z.Histogram) != 16 || z.Histogram[3].Physical.Size != tc.physical {
			t.Errorf("%s: incorrect totals, levels or histogram", tc.version)
		}
		if tc.metadata == 0 {
			if has || z.Metadata != nil {
				t.Error("invented missing special class or metadata total")
			}
		} else if z.Metadata == nil || z.Metadata.ASize != tc.metadata || !has || special.Allocated != 310288384 {
			t.Error("lost special class or metadata total")
		}
	}
	n, err := ParseObjectCount([]byte("Dataset lab pool/My Data [ZPL], ID 951, cr_txg 546, 274M, 50056 objects, rootbp DVA[0]=<0:1234:1000>\n"))
	if err != nil || n != 50056 {
		t.Fatal(n, err)
	}
}

func TestMaxCopies(t *testing.T) {
	if n, err := maxCopies([]byte("1\r\n3\r\n2\r\n")); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	for _, bad := range []string{"", "1\n-\n", "3\n4\n"} {
		if _, err := maxCopies([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestCaptureIsolation(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", "relative-cache")
	if _, err := LatestCapture("42", ""); err == nil {
		t.Fatal("accepted relative cache root")
	}
	base := t.TempDir()
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(base, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", link)
	c := Capture{Argv: []string{"zdb", "-P", "-Lbbbs", "tank"}, Host: "lab", MaxCopies: 3, End: time.Unix(1, 0), Stdout: []byte("Traversing all blocks ...")}
	if err := c.Save("42"); err != nil {
		t.Fatal(err)
	}
	if got, err := LatestCapture("42", ""); err != nil || got != nil {
		t.Fatal("remote capture leaked into local results", err)
	}
	bad := filepath.Join(base, "ncdu-zfs", "42", "zdb-blocks-z.json")
	if err := os.WriteFile(bad, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := LatestCapture("42", "lab")
	if err != nil || got == nil || got.MaxCopies != 3 || string(got.Stdout) != "Traversing all blocks ..." {
		t.Fatal(got, err)
	}
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "ncdu-zfs")
	if err := os.Symlink("42", filepath.Join(dir, "43")); err != nil {
		t.Fatal(err)
	}
	c.End = time.Unix(2, 0)
	if err := c.Save("43"); err == nil {
		t.Fatal("followed cache directory symlink")
	}
	headers, err := filepath.Glob(filepath.Join(dir, "42", "*.json"))
	if err != nil || len(headers) != 1 {
		t.Fatal(headers, err)
	}
	if err := os.Rename(headers[0], headers[0]+".orig"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(headers[0]+".orig", headers[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := LatestCapture("42", "lab"); err == nil {
		t.Fatal("followed header symlink")
	}
}

func TestZDBTerminalCapture(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	raw, err := os.ReadFile("../../testdata/zdb/2.2.2.txt")
	if err != nil {
		t.Fatal(err)
	}
	data := bytes.ReplaceAll(raw, []byte("\n"), []byte("\r\n"))
	data = bytes.Replace(data, []byte("\tbp count:"), []byte("10%\r20%\r\tbp count:"), 1)
	data = append([]byte("sudo: host lookup failed\r\n"), data...)
	if z, err := ParseZDB(data); err != nil || z.Metadata == nil || z.Metadata.ASize != 37130240 {
		t.Error("progress damaged table", err)
	}
	c := Capture{Argv: []string{"zdb", "-P", "-Lbbbs", "tank"}, End: time.Now(), Stdout: data}
	if err := c.Save("42"); err != nil {
		t.Fatal(err)
	}
	got, err := LatestCapture("42", "")
	if err != nil || got == nil || !bytes.Equal(got.Stdout, raw) {
		t.Fatal("cache contains terminal noise or lost data", err)
	}
}

func TestMeterFixtures(t *testing.T) {
	for _, tc := range []struct {
		file, pool                          string
		arc, dirty, sync, bps, wait, writes int64
	}{
		{"linux", "tank", 714229936, 1868288, 26555107, 3139253, 1543736, 30},
		{"core", "Dev-Pool", 416507256, 2605568, 21057330, 6756136, 1540096, 70},
	} {
		data, err := os.ReadFile("../../testdata/meters/" + tc.file + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		parts := map[string][]byte{}
		for _, part := range strings.Split(string(data), "## ")[1:] {
			name, text, _ := strings.Cut(part, "\n")
			parts[name] = []byte(text)
		}
		if ParseARC(parts["arc"])["size"] != tc.arc {
			t.Fatal(tc.file)
		}
		trim := parseKstats(parts["trim"], "kstat.zfs."+tc.pool+".misc.iostats.")
		if v, ok := trim["trim_bytes_written"]; !ok || v != 0 {
			t.Fatal(trim)
		}
		tx, err := parseTXGs(parts["txgs"], tc.pool)
		if err != nil || len(tx) != 2 || tx[1].Sync != tc.sync || tx[1].Dirty != tc.dirty {
			t.Fatal(tx, err)
		}
		status, err := parseMaintenance(parts["status"], tc.pool)
		if err != nil || !strings.Contains(strings.Join(status, " "), "(untrimmed)") || strings.Contains(status[0], "scrub repaired") != (tc.file == "core") {
			t.Fatal(status, err)
		}
		for name, f := range map[string]Feed{"io": IO, "latency": Latency, "queues": Queues, "requests": Requests, "waits": Waits} {
			devices, err := parseIO(parts[name], tc.pool, f)
			if err != nil {
				t.Fatalf("%s %s: %v", tc.file, name, err)
			}
			rows := devices[0].Rows
			switch f {
			case IO:
				if rows[0][5] != tc.bps {
					t.Fatal(rows)
				}
			case Latency:
				if rows[0][6] != -1 || rows[0][7] != tc.wait {
					t.Fatal(rows)
				}
			case Queues:
				if len(rows[0]) != map[string]int{"linux": 20, "core": 18}[tc.file] {
					t.Fatal(rows)
				}
			case Requests:
				if rows[8][0] != 131072 || rows[8][3] != tc.writes {
					t.Fatal(rows[8])
				}
			case Waits:
				if rows[20][0] != 2097151 || rows[20][2] == 0 {
					t.Fatal(rows[20])
				}
			}
		}
	}
	if _, err := parseIO([]byte("other\t0\t0\t0\t0\t0\t0\n"), "tank", IO); err == nil {
		t.Fatal("accepted wrong pool")
	}
	if _, err := parseIO([]byte("tank\t0\t0\t0\t0\t0\t-\n"), "tank", IO); err == nil {
		t.Fatal("missing rate rendered as zero")
	}
}

func TestMaintenanceProgress(t *testing.T) {
	// Active scans are deliberately not started on either VM.
	status, err := parseMaintenance([]byte(`  pool: lab pool
  scan: resilver in progress since Sat Dec 12 10:00:00 2026
	5G / 10G scanned at 32M/s, 2G / 10G issued at 14M/s
	1G resilvered, 20.00% done, 00:10:00 to go
config:
	disk ONLINE 0 0 0 (32% trimmed)
errors: No known data errors
`), "lab pool")
	if err != nil || len(status) != 5 || !strings.Contains(status[1], "2G / 10G issued") || !strings.Contains(status[2], "00:10:00") || !strings.Contains(status[3], "32% trimmed") {
		t.Fatal(status, err)
	}
	if _, err := (TXGs).Command("ambiguous.name", true); err == nil {
		t.Fatal("dotted FreeBSD key")
	}
}

func TestTXGCommittedOnly(t *testing.T) {
	const header = "txg birth state ndirty nread nwritten reads writes otime qtime wtime stime\n"
	for _, state := range []string{"S 0 0 0 0 0 5000000000 7000 85000 0", "C 104857600 0 104857600 0 500 5000000000 7000 85000 850000000"} {
		rows, err := parseTXGs([]byte(header+"11385 55833142458142 "+state+"\n"), "tank")
		if err != nil {
			t.Fatal(err)
		}
		if state[0] == 'S' {
			if len(rows) != 0 {
				t.Errorf("plotted syncing TXG: %+v", rows)
			}
		} else if len(rows) != 1 || rows[0].Dirty != 104857600 || rows[0].Sync != 850000000 {
			t.Fatal(rows)
		}
	}
}

func TestMaintenanceSections(t *testing.T) {
	// OpenZFS 2.3.9 zpool_main.c:10138–10197, 10919–10966.
	for _, pool := range []string{"tank", "pool:1", "errors:1"} {
		raw := "  pool: " + pool + "\n" + ` state: ONLINE
expand: expansion of raidz1-0 in progress since Sat Dec 12 10:00:00 2026
	1G / 4G copied at 64M/s, 25.00% done, 00:00:48 to go
config:

	NAME        STATE     READ WRITE CKSUM
	` + pool + `      ONLINE       0     0     0
	  raidz1-0  ONLINE       0     0     0

errors: 3 data errors, use '-v' for a list
`
		rows, err := parseMaintenance([]byte(raw), pool)
		text := strings.Join(rows, "\n")
		if err != nil || !strings.Contains(text, "\nexpand: expansion") || !strings.Contains(text, "00:00:48 to go") ||
			!strings.Contains(text, pool+" ONLINE 0 0 0\nraidz1-0 ONLINE") ||
			!strings.HasSuffix(text, "errors: 3 data errors, use '-v' for a list") {
			t.Errorf("%s: %v %q", pool, err, rows)
		}
	}
}

func TestRunBoundedCapAndCancel(t *testing.T) {
	var cur, peak atomic.Int32
	gate, started := make(chan struct{}), make(chan struct{}, 10)
	tasks := make([]func(context.Context) error, 8)
	for i := range tasks {
		tasks[i] = func(ctx context.Context) error {
			n := cur.Add(1)
			defer cur.Add(-1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			started <- struct{}{}
			<-gate
			return nil
		}
	}
	done := make(chan error, 1)
	go func() { done <- runBounded(t.Context(), tasks) }()
	for range maxConcurrency {
		<-started
	}
	close(gate)
	if err := <-done; err != nil || peak.Load() > maxConcurrency {
		t.Fatalf("cap violated: peak=%d limit=%d err=%v", peak.Load(), maxConcurrency, err)
	}
	boom := errors.New("boom")
	sib := make(chan struct{})
	err := runBounded(t.Context(), []func(context.Context) error{
		func(ctx context.Context) error { <-ctx.Done(); close(sib); return ctx.Err() },
		func(ctx context.Context) error { return boom },
	})
	<-sib
	if !errors.Is(err, boom) {
		t.Fatalf("lost root error: %v", err)
	}
}

type fakeSnapRunner struct {
	snaps  map[string]string
	probed atomic.Int32
}

func (f *fakeSnapRunner) Run(_ context.Context, a []string) (runner.Result, error) {
	var out strings.Builder
	for _, ds := range a[8:] {
		f.probed.Add(1)
		out.WriteString(f.snaps[ds])
	}
	return runner.Result{Stdout: []byte(out.String())}, nil
}

func TestCollectTopSnapshotsPrunesAndKeepsUnknowns(t *testing.T) {
	ds, f := map[string]*model.Dataset{}, &fakeSnapRunner{snaps: map[string]string{}}
	for i := range 35 {
		name, ubs := fmt.Sprintf("tank/d%02d", i), fmt.Sprintf("%d", (35-i)*100)
		if i == 34 {
			ubs = "-" // unknown usedbysnapshots must always be probed
		}
		ds[name] = &model.Dataset{Name: name, Props: model.Properties{"usedbysnapshots": {Value: ubs}}}
		if i < 12 {
			f.snaps[name] = fmt.Sprintf("%s@s1\x09%d\n", name, (35-i)*100)
		} else if i == 34 {
			f.snaps[name] = name + "@s1\x0999999\n"
		}
	}
	snaps, err := (Collector{Runner: f}).collectTopSnapshots(t.Context(), ds, "")
	if err != nil || int(f.probed.Load()) >= len(ds) {
		t.Fatalf("probed %d/%d, err=%v", f.probed.Load(), len(ds), err)
	}
	for _, s := range snaps {
		if s.Name == "tank/d34@s1" && s.Used != nil && *s.Used == 99999 {
			return
		}
	}
	t.Fatal("skipped dataset with unknown usedbysnapshots")
}
