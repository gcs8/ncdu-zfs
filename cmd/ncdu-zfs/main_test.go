package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/creack/pty"
	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

func TestReportNoPools(t *testing.T) {
	bin := t.TempDir()
	for name, output := range map[string]string{"zpool": "no pools available", "zfs": "zfs-2.4.4"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\necho "+output+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	var out bytes.Buffer
	if err := run(t.Context(), []string{"report"}, &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "zfs-2.4.4\nNo ZFS pools found.\n" {
		t.Errorf("empty report: %q", got)
	}
	out.Reset()
	if err := run(t.Context(), []string{"report", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Pools   []json.RawMessage
		Version string
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Pools == nil || len(got.Pools) != 0 || got.Version != "zfs-2.4.4" {
		t.Errorf("empty JSON report: %s (%v)", out.Bytes(), err)
	}

	if err := os.WriteFile(filepath.Join(bin, "zfs"), []byte("#!/bin/sh\necho permission denied >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run(t.Context(), []string{"report"}, &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != `Warning: [\"zfs\" \"version\"]: exit 1: \"permission denied\"`+"\nNo ZFS pools found.\n" {
		t.Errorf("empty report with version failure: %q", got)
	}
}

// Exact unscoped JSON from main at 9e55c62, including ranking ties and nulls.
func TestLabReportJSON(t *testing.T) {
	var b bytes.Buffer
	if err := run(t.Context(), []string{"--replay", "../../testdata/lab-zfs-2.2.2/report", "report", "--json"}, &b); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(b.Bytes())); got != "f1812c10a15c767da6d6e62b6af614b06fa97af9b06d2fd37c3c24ad3d2f6265" {
		t.Fatalf("report JSON changed (%s): %s", got, b.Bytes())
	}
}

func TestReplay(t *testing.T) {
	const fixtures = "../../testdata/lab-zfs-2.2.2/"
	invoke := func(dir string, result any, args ...string) {
		t.Helper()
		var b bytes.Buffer
		args = append([]string{"--replay", fixtures + dir}, args...)
		if err := run(t.Context(), args, &b); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b.Bytes(), result); err != nil {
			t.Fatal(err)
		}
	}
	var r struct {
		Datasets []struct {
			Name, Display string
			Compression   analyze.Compression
		} `json:"top_by_used"`
	}
	invoke("report", &r, "report", "--json", "qs-5e1f0c2a-0000-4b1d-9a77-1a2b3c4d5e6f")
	if len(r.Datasets) != 3 ||
		r.Datasets[0].Display != "Lab-HA-Pool" ||
		r.Datasets[1].Display != "Lab-ESXi-Boot" ||
		r.Datasets[2].Display != "lab-share" {
		t.Fatal(r.Datasets)
	}
	invoke("report", &r, "report", "--json", "tank")
	if len(r.Datasets) == 0 || r.Datasets[0].Name != "tank" {
		t.Fatal(r.Datasets)
	}
	if c := r.Datasets[0].Compression; c.Saved == nil || *c.Saved != 37614464 || c.Overhead != nil {
		t.Errorf("tank includes unused descendant reservation: %+v", c)
	}
	invoke("report", &r, "report", "--json", "tank/resv")
	if len(r.Datasets) != 2 || r.Datasets[0].Name != "tank/resv" ||
		r.Datasets[0].Compression.Physical == nil || *r.Datasets[0].Compression.Physical != 21164032 ||
		r.Datasets[1].Compression.Physical == nil || *r.Datasets[1].Compression.Physical != 21065728 {
		t.Errorf("nested reservations: %+v", r.Datasets)
	}
	var lab struct {
		Pools []struct {
			Name    string
			Classes map[string]int64 `json:"allocated_by_class"`
		}
	}
	invoke("report", &lab, "report", "--json", "lab pool")
	if len(lab.Pools) != 1 || lab.Pools[0].Name != "lab pool" || lab.Pools[0].Classes["normal"] != 10716672 {
		t.Errorf("lab pool vdev allocation: %+v", lab.Pools)
	}
	// Reports summarize properties, so check the raw value in both inventories.
	collector := func(dir string) zfs.Collector {
		t.Helper()
		replay, err := runner.NewReplay(fixtures+dir, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(replay.Close)
		return zfs.Collector{Runner: replay}
	}
	inv, err := collector("report").Collect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const name = "tank/home/alice"
	alice, err := collector("alice").Dataset(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	const note = "first\tlocal\nsecond"
	if inv.Datasets[name] == nil || inv.Datasets[name].Props["app:notes"].Value != note ||
		alice.Props["app:notes"].Value != note {
		t.Fatal("multiline app:notes lost in full or targeted collection")
	}
	var spaces analyze.Curve
	invoke("spaces", &spaces, "snapshots", "--json", "lab pool/My Data")
	if len(spaces.Points) != 2 ||
		spaces.Points[1].Snapshot != "lab pool/My Data@snap two" ||
		spaces.Points[1].Reclaim != 10508288 {
		t.Errorf("space names: %+v", spaces)
	}
	var held analyze.Curve
	invoke("snaptest2", &held, "snapshots", "--json", "--target", "200MiB", "tank/snaptest2")
	if len(held.Points) != 4 ||
		held.Points[1].Reclaim != 209780736 ||
		held.Points[3].Reclaim != 629235712 ||
		held.Minimum == nil ||
		held.Minimum.N != 2 ||
		!strings.Contains(held.Blocker, "tank/snaptest2@s5: 1 user hold") {
		t.Fatalf("held: %+v", held)
	}
	var clone struct {
		analyze.Curve
		Command string `json:"command_not_executed"`
	}
	invoke("snaptest", &clone, "snapshots", "--json", "--target", "1", "tank/snaptest")
	if len(clone.Points) != 1 ||
		clone.Command != "zfs destroy tank/snaptest@s1" ||
		!strings.Contains(clone.Blocker, "tank/snaptest@s2: clones: tank/clone-s2") {
		t.Errorf("clone: %+v", clone)
	}
	var churn analyze.Curve
	invoke("churn-exact", &churn, "snapshots", "--json", "tank/churn")
	steps := 0
	for _, p := range churn.Points {
		if p.N%10 == 0 && p.Marginal != nil && *p.Marginal > 60<<20 {
			steps++
		}
	}
	if steps != 12 || len(churn.Points) > 64 {
		t.Errorf("resolved %d steps in %d calls", steps, len(churn.Points))
	}
	// Replaying a user-canceled snapshots recording must stay sequential so
	// unstarted later probes do not outrank Canceled with ErrNotRecorded.
	cancelDir := filepath.Join(t.TempDir(), "canceled-snaps")
	var snapRows strings.Builder
	for i := 1; i <= 5; i++ {
		fmt.Fprintf(&snapRows, "tank/f@s%d\x09%d\x09%d\x091700000000\x090\x094096\x090\x094096\x091.00\x090\x09-\x09off\n", i, i, i)
	}
	rec, err := runner.NewRecord(cancelDir, stubRunner(func(ctx context.Context, a []string) (runner.Result, error) {
		switch a[1] {
		case "get":
			if a[4] == "name,property" {
				return runner.Result{Stdout: []byte("tank/f\ttype\n")}, nil
			}
			return runner.Result{Stdout: []byte("tank/f\x09type\x09-\x09filesystem\n")}, nil
		case "list":
			return runner.Result{Stdout: []byte(snapRows.String())}, nil
		default:
			return runner.Result{Exit: -1}, ctx.Err()
		}
	}), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (zfs.Collector{Runner: rec}).Dataset(t.Context(), "tank/f"); err != nil {
		t.Fatal(err)
	}
	cctx, ccancel := context.WithCancel(t.Context())
	ccancel()
	for i := 1; i <= 3; i++ {
		_, _ = (zfs.Collector{Runner: rec}).DryRun(cctx, "tank/f", "s1", fmt.Sprintf("s%d", i))
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(t.Context(), []string{"--replay", cancelDir, "snapshots", "tank/f"}, &out); !errors.Is(err, context.Canceled) || errors.Is(err, runner.ErrNotRecorded) {
		t.Fatalf("CLI replay of canceled snapshots: %v", err)
	}
	// CLI must surface Record.Close finalization errors rather than exiting 0 with empty manifest.json.
	binDir := t.TempDir()
	recDir := filepath.Join(t.TempDir(), "rec")
	if err := os.WriteFile(filepath.Join(binDir, "zpool"), []byte("#!/bin/sh\n: > \""+filepath.Join(recDir, "manifest.tmp")+"\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "zfs"), []byte("#!/bin/sh\necho zfs-2.2.2\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	out.Reset()
	if err := run(t.Context(), []string{"--record", recDir, "report", "--json"}, &out); !errors.Is(err, runner.ErrRecord) {
		t.Fatalf("CLI did not surface Record.Close failure: %v", err)
	}
}

type stubRunner func(context.Context, []string) (runner.Result, error)

func (f stubRunner) Run(ctx context.Context, a []string) (runner.Result, error) { return f(ctx, a) }

func TestMetadataFrom(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // offline, even without zpool
	for _, tc := range []struct {
		version       string
		want          int64
		biggest, most string
	}{
		{"2.1.14", 63524864, "SPA space map", "ZFS plain file (indirect)"},
		{"2.2.2", 37130240, "DMU dnode", "DMU dnode"},
	} {
		var b bytes.Buffer
		if err := run(t.Context(), []string{"metadata", "--json", "--from", "../../testdata/zdb/" + tc.version + ".txt", "lab pool"}, &b); err != nil {
			t.Fatal(err)
		}
		var m analyze.Metadata
		if err := json.Unmarshal(b.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		if m.Bytes != tc.want || m.Computed != tc.want || !m.Assumed || len(m.Sizing) != 7 ||
			len(m.BySize) == 0 || m.BySize[0].Type != tc.biggest || len(m.ByCount) == 0 || m.ByCount[0].Type != tc.most ||
			len(m.LevelsBySize) == 0 || m.LevelsBySize[0].Level != "L0" || m.LevelsBySize[0].Type != tc.biggest {
			t.Errorf("%s: %+v", tc.version, m)
		}
	}
}

type previewRunner struct {
	t           *testing.T
	cache       string
	listErr     error
	defaultFile string // substitute for the system default in missing/empty tests
}

func (r previewRunner) Run(_ context.Context, a []string) (runner.Result, error) {
	if strings.Join(a, " ") == "zpool list -vp lab pool" {
		if r.listErr != nil {
			return runner.Result{}, r.listErr
		}
		return runner.Result{Stdout: []byte(`NAME SIZE ALLOC HEALTH
lab pool 5000000 2500000 ONLINE
  disk 3000000 1451424 ONLINE
special - - -
  mirror-1 2000000 1048576 ONLINE
    child - - ONLINE
`)}, nil
	}
	if len(a) == 5 && a[0] == "sudo" && a[1] == "-n" {
		a = a[2:]
	}
	if len(a) == 3 && a[0] == "test" && (a[1] == "-s" || a[1] == "-f") {
		if a[2] == "/etc/zfs/zpool.cache" && r.defaultFile != "" {
			return (runner.Local{}).Run(r.t.Context(), []string{"test", a[1], r.defaultFile})
		}
		if a[2] == "/etc/zfs/zpool.cache" || a[2] == "/data/zfs/zpool.cache" {
			return runner.Result{}, nil
		}
		return (runner.Local{}).Run(r.t.Context(), a)
	}
	if len(a) != 7 || a[0] != "zpool" || a[1] != "get" || a[6] != "lab pool" {
		r.t.Fatalf("unexpected preview command: %q", a)
	}
	value := r.cache
	switch a[5] {
	case "guid":
		value = "100"
	case "cachefile":
	default:
		r.t.Fatalf("unexpected query %q", a)
	}
	return runner.Result{Stdout: []byte(value + "\r\n")}, nil
}

func TestMetadataPreview(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	for _, tc := range []struct{ cache, want string }{
		{"-", "sudo -n zdb -U /etc/zfs/zpool.cache -P -Lbbbs 'lab pool'"},
		{"", "sudo -n zdb -U /etc/zfs/zpool.cache -P -Lbbbs 'lab pool'"},
		{"none", ""},
		{"/data/zfs/zpool.cache", "sudo -n zdb -U /data/zfs/zpool.cache -P -Lbbbs 'lab pool'"},
	} {
		var b bytes.Buffer
		c := zfs.Collector{Runner: previewRunner{t: t, cache: tc.cache}}
		if err := (options{sudo: true}).metadata(t.Context(), &b, c, "lab pool", false, true); err != nil {
			t.Fatal(err)
		}
		var r struct{ Command, Warning string }
		if err := json.Unmarshal(b.Bytes(), &r); err != nil || r.Command != tc.want || r.Warning == "" {
			t.Fatal(r, err)
		}
		if tc.want != "" && (!strings.Contains(r.Warning, "1.00 MiB") || !strings.Contains(r.Warning, "outside the special class")) {
			t.Fatal(r.Warning)
		}
	}
}

func TestMetadataPreviewUnavailable(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	for _, err := range []error{runner.ErrNotRecorded, runner.ErrRecord, runner.ErrTransport} {
		var b bytes.Buffer
		got := (options{}).metadata(t.Context(), &b, zfs.Collector{Runner: previewRunner{t: t, listErr: err}}, "lab pool", false, false)
		if err == runner.ErrNotRecorded {
			if got != nil || !strings.Contains(b.String(), "unknown") {
				t.Fatal("missing allocation reported as known", got)
			}
		} else if !errors.Is(got, err) {
			t.Fatal("lost fatal preview error", err, got)
		}
	}
}

func TestMetadataProgressTerminal(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	_, stop := metadataProgress(t.Context(), writer)
	stop()
	writer.Close()
	if out, err := io.ReadAll(reader); err != nil || len(out) != 0 {
		t.Fatal("progress in redirected stderr", err)
	}
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	synctest.Test(t, func(t *testing.T) {
		_, stop := metadataProgress(t.Context(), slave)
		stop()
	})
	slave.Close()
	out, _ := io.ReadAll(master) // Linux returns EIO at PTY EOF.
	if !bytes.Contains(out, []byte("elapsed 0.0s")) || !bytes.HasSuffix(out, []byte("\r\033[K")) {
		t.Fatal("terminal progress missing or not cleared")
	}
}

func TestMetadataTiming(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", home)
	raw, err := os.ReadFile("../../testdata/zdb/2.2.2.txt")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := zfs.Capture{Argv: []string{"zdb", "-U", "/data/cache", "-P", "-Lbbbs", "lab pool"}, Start: start, End: start.Add(1763188229), Duration: 1763188229, Stdout: raw}
	if err := c.Save("100"); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(home, "ncdu-zfs", "100", "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	header, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	check := func(data []byte) {
		t.Helper()
		var timing struct {
			Start    time.Time     `json:"started_at"`
			End      time.Time     `json:"finished_at"`
			Duration time.Duration `json:"duration_ns"`
		}
		if err := json.Unmarshal(data, &timing); err != nil || !timing.Start.Equal(c.Start) || !timing.End.Equal(c.End) || timing.Duration != c.Duration {
			t.Fatal(timing, err)
		}
	}
	check(header)
	// A pre-timing-alias cache must still populate the public timing fields.
	legacy, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(files[0], legacy, 0600); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err = (options{}).metadata(t.Context(), &b, zfs.Collector{Runner: previewRunner{t: t}}, "lab pool", false, true); err != nil {
		t.Fatal(err)
	}
	check(b.Bytes())
}

func TestMetadataCacheProbe(t *testing.T) {
	for _, useDefault := range []bool{false, true} {
		file := filepath.Join(t.TempDir(), "pool cache")
		property, want := file, file
		if useDefault {
			property, want = "-", "/etc/zfs/zpool.cache"
		}
		c := zfs.Collector{Runner: previewRunner{t: t, cache: property, defaultFile: file}}
		for _, state := range []string{"missing", "empty", "present"} {
			if state != "missing" {
				var data []byte
				if state == "present" {
					data = []byte{1}
				}
				if err := os.WriteFile(file, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			p, err := c.PlanMetadata(t.Context(), "lab pool", false)
			if err != nil {
				t.Fatal(err)
			}
			if state == "present" {
				if len(p.Argv) < 3 || p.Argv[1] != "-U" || p.Argv[2] != want {
					t.Errorf("lost cache path: %+v", p)
				}
			} else if len(p.Argv) != 0 || p.Unavailable == "" {
				t.Errorf("offered %s cache: %+v", state, p)
			}
		}
	}
}

func TestPlacementNoSpecial(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	script := `#!/bin/sh
case "$1" in
get) echo 123;;
status) printf 'config:\n\tNAME STATE\n\ttank ONLINE\n\t  43 ONLINE\n';;
*) exit 1;; esac`
	if err := os.WriteFile(filepath.Join(bin, "zpool"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, args := range [][]string{{"--zdb-output-limit", "16GiB", "placement", "tank"}, {"--zdb-output-limit", "1024", "placement", "tank"}, {"placement", "tank"}, {"placement", "--all", "tank"}, {"placement", "--detail", "tank"}} {
		out.Reset()
		if err := run(t.Context(), args, &out); err != nil || !strings.Contains(out.String(), "No active special") {
			t.Fatal(args, out.String(), err)
		}
	}
	for _, size := range []string{"0", "-1", "bad", "8EiB"} {
		if err := run(t.Context(), []string{"--zdb-output-limit", size, "placement", "tank"}, &out); err == nil {
			t.Errorf("accepted invalid limit %q", size)
		}
	}
	for _, args := range [][]string{{"placement", "--all", "--detail", "tank"}, {"--zdb-timeout", "0s", "placement", "tank"}} {
		if err := run(t.Context(), args, &out); err == nil {
			t.Fatal("accepted invalid flags", args)
		}
	}
	for _, args := range [][]string{{"placement", "tank/fs"}, {"placement", "--replay", bin, "tank"}, {"placement", "--record", filepath.Join(bin, "rec"), "tank"}} {
		err := run(t.Context(), args, &out)
		if err == nil || len(args) > 2 && !errors.Is(err, runner.ErrEvidenceMode) {
			t.Fatal(args, err)
		}
	}
}
