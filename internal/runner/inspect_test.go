package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
)

func TestInspectionShapes(t *testing.T) {
	q := Inspection{Pool: "lab pool", GUID: "42", Cache: "/data/lab cache"}
	for _, f := range []string{"-C", "-u", "-l", "-lu", "-dddd"} {
		q.Flag = f
		target := q.Pool
		if f == "-l" || f == "-lu" {
			target = "/dev/disk/by-id/data member"
			q.Leaf = Leaf{target, "100", "/dev/sdb1"}
		}
		want := []string{"zdb", "-U", q.Cache, "-P", f, target}
		if f == "-dddd" {
			want = append(want, "1")
		}
		a, err := q.Argv()
		if err != nil || !slices.Equal(want, a) {
			t.Fatal(a, err)
		}
	}
	q.Objects = Objects{pool: q.Pool, guid: q.GUID, cache: q.Cache, backend: Local{}, ids: [3]string{"51", "52", "64"}}
	a, err := q.Argv()
	if err != nil || !slices.Equal(a[6:], []string{"51", "52", "64"}) {
		t.Fatal(a, err)
	}
	q.GUID = "43"
	if _, err = q.Argv(); err == nil {
		t.Fatal("foreign MOS IDs")
	}
	for _, f := range []string{"-CC", "-luu", "-lll", "-uC", "-e", "-p", "-ku", "-ddddv", "-R"} {
		q.Flag = f
		if _, err := q.Argv(); err == nil {
			t.Error(f)
		}
	}
	q.Flag = "-lu"
	for _, path := range []string{"/etc/passwd", "/dev/*", "/dev/../etc/shadow", "/dev/disk/by-id/../sda", "/dev//sda", "/dev/fd/0", "/dev/disk/by-id/a\nb", "/dev/link -> /etc/file", strings.Repeat("/dev/x", 200)} {
		q.Leaf.Path = path
		if _, err := q.Argv(); err == nil {
			t.Error("admitted unsafe spelling", path)
		}
	}
}

func TestLeafMembership(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	t.Setenv("LAB", dir)
	for name, body := range map[string]string{
		"zpool": `case "$3" in
 "lab pool") leaf='/dev/disk/by-id/disk one';;
 other) leaf=/dev/sdc1;;
 *) exit 2;; esac
 case "$2" in
 -vHP|-vHLP)
  if [ "$2" = -vHLP ]; then leaf=${RESOLVED:-/dev/sdb1};fi
  printf '%s\t1G\t0\t1G\t-\t-\t0%%\t0%%\t1x\tONLINE\t-\n\t%s\t1G\t-\t-\t-\t-\t-\t-\t-\tONLINE\n' "$3" "$leaf";exit;;
 -g) leaf=99;;
 -LP) leaf=${RESOLVED:-/dev/sdb1};; esac
 printf '  pool: %s\nconfig:\n\n\tNAME STATE READ WRITE CKSUM\n\t%s ONLINE 0 0 0\n\t  %s ONLINE 0 0 0\n\tcache\n\t  /dev/sdz ONLINE 0 0 0\nerrors: No known data errors\n' "$3" "$3" "$leaf"`,
		"zdb": `printf '%s\n' "$@" >"$LAB/ran"`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	q := Inspection{Pool: "lab pool", GUID: "42", Cache: "/data/cache", Flag: "-l", Leaf: Leaf{"/dev/disk/by-id/disk one", "99", "/dev/sdb1"}}
	run := func(q Inspection) error {
		_, err := q.Inspect(t.Context(), Local{}, func([]byte) error { return nil })
		return err
	}
	for _, path := range []string{"/dev/sdb1", "/dev/sdc1", "/dev/disk/by-id/disk two", "/dev/sdz"} {
		bad := q
		bad.Leaf.Path = path
		if !errors.Is(run(bad), errMembers) {
			t.Error("not denied", path)
		}
	}
	for _, path := range []string{"/etc/passwd", "/dev/zero", "/dev/sdc1"} {
		t.Setenv("RESOLVED", path)
		if run(q) == nil {
			t.Fatal("followed redirected member", path)
		}
	}
	marker := filepath.Join(dir, "ran")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("zdb ran before membership proof")
	}
	t.Setenv("RESOLVED", "/dev/sdb1")
	if err := run(q); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(marker)
	if err != nil || string(got) != "-U\n/data/cache\n-P\n-l\n/dev/disk/by-id/disk one\n" {
		t.Fatal(string(got), err)
	}
}

type memberViews map[string]string

func (v memberViews) Run(_ context.Context, a []string) (Result, error) {
	if err := Check(a); err != nil {
		return Result{}, err
	}
	return Result{Stdout: []byte(v[strings.Join(a, " ")])}, nil
}

func TestSCALEMembers(t *testing.T) {
	v := memberViews{}
	v.row(0, Leaf{"tank", "tank", "tank"}, "ONLINE 0 0 0")
	want := v.raidzGroups()
	if got, err := Members(t.Context(), v, "tank"); err != nil || !slices.Equal(got.Leaves, want) {
		t.Fatalf("SCALE members: %v, %v", got, err)
	}
	for _, tc := range []struct{ cmd, old, change, reason string }{
		{"status -P", "raidz2-0", "replacing-0", "resilver"},
		{"status -g", "0  0  0\n", "0  0  0  (resilvering)\n", "resilver"},
		{"status -LP", "resilvered 1G", "resilver in progress since", "resilver"},
		{"list -vHP", want[0].Path, want[0].Path + " ", "membership"},
		{"list -vHLP", want[0].Resolved, want[0].Resolved + " ", "membership"},
		{"status -g", want[1].GUID, want[0].GUID, "membership"},
	} {
		key := "zpool " + tc.cmd + " tank"
		orig := v[key]
		v[key] = strings.Replace(orig, tc.old, tc.change, 1)
		got, err := Members(t.Context(), v, "tank")
		if err == nil || len(got.Leaves) != 0 || !strings.Contains(err.Error(), tc.reason) {
			t.Errorf("%s %q: %v, %v", tc.cmd, tc.change, got, err)
		}
		v[key] = orig
	}
}

// Project the same ordered topology into the three status and two list views.
func (v memberViews) row(depth int, l Leaf, status string) {
	for i, flag := range []string{"-P", "-g", "-LP"} {
		name := []string{l.Path, l.GUID, l.Resolved}[i]
		if depth == 0 {
			v["zpool status "+flag+" tank"] = "  pool: tank\n  scan: resilvered 1G in 00:01:00 with 0 errors\nconfig:\n\n\tNAME STATE READ WRITE CKSUM\n"
		}
		v["zpool status "+flag+" tank"] += fmt.Sprintf("\t%s%-64s  %s\n", strings.Repeat("  ", depth), name, status)
		if flag != "-g" {
			prefix := "\t"
			if depth == 0 {
				prefix = ""
			}
			v["zpool list -vH"+flag[1:]+" tank"] += prefix + name + "\t1T\t-\t-\t-\t-\t-\t-\t-\t" + strings.Fields(status)[0] + "\n"
		}
	}
}

func scaleLeaf(i int) Leaf {
	return Leaf{fmt.Sprintf("/dev/disk/by-partuuid/1234abcd-4567-89ab-cdef-%012x", i), fmt.Sprint(1000 + i), fmt.Sprintf("/dev/dm-%d", i)}
}

func (v memberViews) raidzGroups() []Leaf {
	var want []Leaf
	for i := range 24 {
		if i%6 == 0 {
			name := fmt.Sprintf("raidz2-%d", i/6)
			v.row(1, Leaf{name, fmt.Sprint(100 + i/6), name}, "ONLINE  0  0  0")
		}
		l := scaleLeaf(i)
		l.Resolved = fmt.Sprintf("/dev/sd%c2", 'a'+i)
		v.row(2, l, "ONLINE  0  0  0")
		want = append(want, l)
	}
	return want
}

func (v memberViews) section(name string) {
	for key := range v {
		if strings.Contains(key, "list") {
			v[key] += strings.TrimSuffix(name, "s") + " - - - - - - - - -\n"
		} else {
			v[key] += "\t" + name + "\n"
		}
	}
}

func TestSCALEDegradedSpare(t *testing.T) {
	v := memberViews{}
	v.row(0, Leaf{"tank", "tank", "tank"}, "DEGRADED 0 0 0")
	want := v.raidzGroups()
	v.row(1, Leaf{"raidz2-5", "105", "raidz2-5"}, "DEGRADED 0 0 0")
	for i := 24; i < 34; i++ {
		if i == 28 {
			v.row(2, Leaf{"spare-4", "200", "spare-4"}, "DEGRADED 0 0 0")
			v.row(3, scaleLeaf(34), "FAULTED 11 0 0 too many errors")
			v.row(3, scaleLeaf(35), "ONLINE 0 0 0")
		}
		v.row(2, scaleLeaf(i), "ONLINE 0 0 0")
		want = append(want, scaleLeaf(i))
	}
	v.section("special")
	v.row(1, Leaf{"mirror-4", "104", "mirror-4"}, "ONLINE 0 0 0")
	for i := range 3 {
		v.row(2, Leaf{fmt.Sprintf("/dev/disk/by-id/wwn-0x%016x", i), fmt.Sprint(2000 + i), fmt.Sprintf("/dev/nvme%dn1", i)}, "ONLINE 0 0 0")
	}
	v.section("spares")
	v.row(1, scaleLeaf(35), "INUSE currently in use")
	v.row(1, scaleLeaf(36), "AVAIL")
	got, err := Members(t.Context(), v, "tank")
	if err != nil || !slices.Equal(got.Leaves, want) || got.Notice != "34 leaves available · 2 excluded: spare-4 in use (raidz2-5)" {
		t.Fatalf("degraded pool: %v, %v", got, err)
	}
}

func TestSpareSubtrees(t *testing.T) {
	for _, name := range []string{"spare-0", "draid1-0-0", "replacing-0"} {
		t.Run(name, func(t *testing.T) {
			v := memberViews{}
			v.row(0, Leaf{"tank", "tank", "tank"}, "ONLINE 0 0 0")
			v.row(1, Leaf{"raidz2-0", "100", "raidz2-0"}, "ONLINE 0 0 0")
			v.row(2, scaleLeaf(0), "ONLINE 0 0 0")
			group, spare := name, scaleLeaf(2)
			if name == "draid1-0-0" {
				group = "spare-0"
				spare = Leaf{name, "1002", name}
			}
			v.row(2, Leaf{group, "101", group}, "ONLINE 0 0 0")
			v.row(3, scaleLeaf(1), "ONLINE 0 0 0")
			v.row(3, spare, "ONLINE 0 0 0")
			if group == "spare-0" {
				v.section("spares")
				v.row(1, spare, "INUSE currently in use")
			}
			if got, err := Members(t.Context(), v, "tank"); err != nil || !slices.Equal(got.Leaves, []Leaf{scaleLeaf(0)}) {
				t.Fatal(got, err)
			}
		})
	}
}

func TestChangingLayout(t *testing.T) {
	for _, section := range []string{"special", "logs", "dedup", ""} {
		for _, marker := range []string{
			"replacing-0 ONLINE 0 0 0", "/dev/sda ONLINE 0 0 0 (resilvering)",
			"/dev/sda ONLINE 0 0 0 (awaiting resilver)  block size: 512B configured, 4096B native",
			"/dev/sda ONLINE 0 0 0 (rebuilding)",
		} {
			if section == "" && strings.HasPrefix(marker, "replacing-") {
				continue
			}
			raw := "  pool: tank\nconfig:\n\ttank ONLINE 0 0 0\n\t  /dev/sdb ONLINE 0 0 0\n"
			if section != "" {
				raw += "\t" + section + "\n"
			}
			raw += "\t  mirror-1 ONLINE 0 0 0\n\t    " + marker + "\nerrors: No known data errors\n"
			if _, err := statusTree("tank", []byte(raw)); err == nil || !strings.Contains(err.Error(), "pool layout changing") {
				t.Errorf("%s %s: %v", section, marker, err)
			}
		}
	}
	raw := "  pool: tank\n  scan: resilver (mirror-0) in progress since Sun\nconfig:\n\ttank ONLINE 0 0 0\n\t  /dev/sdb ONLINE 0 0 0\n"
	if _, err := statusTree("tank", []byte(raw)); err == nil || !strings.Contains(err.Error(), "pool layout changing") {
		t.Error("sequential rebuild", err)
	}
}

// Neon re-review of 1c823fe: an evacuating vdev and a suspended pool both
// print ONLINE rows, so the header and annotations must block selection.
func TestRemovalAndSuspended(t *testing.T) {
	table := "config:\n\ttank ONLINE 0 0 0\n\t  mirror-0 ONLINE 0 0 0\n\t    /dev/sda ONLINE 0 0 0\n\t    /dev/sdb ONLINE 0 0 0\n"
	for _, c := range []struct {
		raw  string
		want error
	}{
		{"  pool: tank\n state: ONLINE\nremove: Evacuation of mirror-1 in progress since Sun Dec 13 18:00:00 2026\n" + table, errRemoving},
		{"  pool: tank\n state: ONLINE\n" + table + "\t  mirror-1 ONLINE 0 0 0  (removing)\n\t    /dev/sdc ONLINE 0 0 0\n", errRemoving},
		{"  pool: tank\n state: ONLINE\n" + table + "\tspecial\n\t  /dev/sdd ONLINE 0 0 0  (removing)\n", errRemoving},
		{"  pool: tank\n state: SUSPENDED\n" + table, errSuspended},
		{"  pool: tank\n state: UNAVAIL\n" + table, errMembers},
		{"  pool: tank\n state: ONLINE\n" + table + "\t  /dev/sde SPLIT 0 0 0  split into new pool\n", nil},
		{"  pool: tank\n state: ONLINE\nremove: Removal of vdev 1 copied 1G in 0h1m, completed on Sun\n" + table, nil},
		{"  pool: tank\n state: ONLINE\nremove: Removal of mirror-1 canceled on Sun\n" + table, nil},
	} {
		if _, err := statusTree("tank", []byte(c.raw)); !errors.Is(err, c.want) && (c.want != nil || err != nil) {
			t.Errorf("%q: got %v, want %v", c.raw, err, c.want)
		}
	}
}

func TestExcludedLeafCollisions(t *testing.T) {
	for _, field := range []string{"path", "guid", "resolved"} {
		v := memberViews{}
		v.row(0, Leaf{"tank", "tank", "tank"}, "ONLINE 0 0 0")
		a, b := scaleLeaf(0), scaleLeaf(1)
		a.Path = "/dev/disk/by-path/pci-0000:00:1f.2-ata-1-part1"
		switch field {
		case "path":
			a.Path = b.Path
			a.Resolved = "/dev/zero"
		case "guid":
			a.GUID = b.GUID
		case "resolved":
			a.Resolved = b.Resolved
		}
		v.row(1, a, "ONLINE 0 0 0")
		v.row(1, b, "ONLINE 0 0 0")
		if got, err := Members(t.Context(), v, "tank"); !errors.Is(err, errMembers) || len(got.Leaves) != 0 {
			t.Error(field, got, err)
		}
	}
}

func TestUnavailableAncestors(t *testing.T) {
	for _, state := range []string{"FAULTED", "OFFLINE", "UNAVAIL", "REMOVED"} {
		v := memberViews{}
		v.row(0, Leaf{"tank", "tank", "tank"}, "DEGRADED 0 0 0")
		v.row(1, Leaf{"mirror-0", "100", "mirror-0"}, state+" 0 0 0")
		v.row(2, scaleLeaf(0), "ONLINE 0 0 0")
		v.row(1, scaleLeaf(1), "DEGRADED 0 0 0")
		if _, err := Members(t.Context(), v, "tank"); err == nil || !strings.Contains(err.Error(), "all leaves excluded: "+state) {
			t.Error(state, err)
		}
		v.row(1, scaleLeaf(2), "ONLINE 1 2 3  block size: 512B configured, 4096B native")
		if got, err := Members(t.Context(), v, "tank"); err != nil || !slices.Equal(got.Leaves, []Leaf{scaleLeaf(2)}) || got.Counters[scaleLeaf(2).GUID] != "1 2 3" {
			t.Error(state, got, err)
		}
	}
}

func TestLabelPartitionPaths(t *testing.T) {
	const dir = "/dev/disk/by-partuuid/"
	const id = "1234abcd-4567-89ab-cdef-0123456789ab"
	const label = "/dev/disk/by-partlabel/zfs-0123456789abcdef"
	q := Inspection{Pool: "tank", GUID: "42", Cache: "/data/cache", Sudo: true, Leaf: Leaf{GUID: "99", Resolved: "/dev/sdb2"}}
	for _, flag := range []string{"-l", "-lu"} {
		q.Flag = flag
		path := dir + id
		q.Leaf.Path = path
		a, err := q.Argv()
		if err != nil || !slices.Equal(a, []string{"sudo", "-n", "zdb", "-U", q.Cache, "-P", flag, path}) {
			t.Fatal(a, err)
		}
		if Check(a[2:]) == nil || check(a, true) == nil {
			t.Fatal("label read escaped the streaming gate")
		}
		q.Leaf = Leaf{label, "1002", "/dev/sdz1"}
		if _, err := q.Argv(); err == nil {
			t.Error("accepted PARTLABEL", flag)
		}
	}
	v := memberViews{}
	v.row(0, Leaf{"tank", "tank", "tank"}, "ONLINE 0 0 0")
	v.row(1, q.Leaf, "ONLINE 0 0 0")
	direct := Leaf{"/dev/sda1", "1001", "/dev/sda1"}
	v.row(1, direct, "ONLINE 0 0 0")
	if got, err := Members(t.Context(), v, "tank"); err != nil || !slices.Equal(got.Leaves, []Leaf{direct}) {
		t.Error("PARTLABEL discovery", got, err)
	}
	q.Leaf = Leaf{dir + id, "99", dir + id}
	if _, err := q.Argv(); err == nil {
		t.Fatal("accepted unresolved partition link")
	}
	q.Leaf.Resolved = "/dev/sdb2"
	for _, path := range []string{
		dir + "../sda", dir + strings.ToUpper(id), dir + id[:35] + "x", dir + id + " ", dir + id + "/extra",
		dir + id + " -> /dev/sda", dir + id + "-part1", dir + strings.Replace(id, "-", "", 1), dir + id + ";id",
		dir + id + "\n", dir + id + "\r", dir + id + "\x00", "/dev/disk/by-partlabel/data",
	} {
		q.Leaf.Path = path
		if _, err := q.Argv(); err == nil {
			t.Error("accepted", path)
		}
	}
}

func TestInspectionIngress(t *testing.T) {
	const marker = "NEVER_RETAIN_123"
	data := "         1    1  131072  16384  24576     512  32768  100.00  object directory\n\t\torg.illumos:checksum_salt = " + marker + "\r\n\t\tunrecognized_payload = " + marker + "\n\t\tfeatures_for_read = 51 \n"
	for i := range len(data) {
		var o Objects
		sink := inspectionSink{remaining: new(4 << 20), lineLimit: inspectionLine, directory: &o, visit: func(row []byte) error {
			if strings.Contains(string(row), marker) {
				t.Fatal("secret reached consumer")
			}
			return nil
		}}
		for _, p := range []string{data[:i], data[i:]} {
			if _, err := sink.Write([]byte(p)); err != nil {
				t.Fatal(err)
			}
		}
		if sink.used != 0 || o.ids[0] != "51" || strings.Contains(string(sink.buf[:]), marker) {
			t.Fatal("bad carry", i)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sink := inspectionSink{remaining: new(4 << 20), lineLimit: inspectionLine, cancel: cancel}
	if _, err := sink.Write(make([]byte, 65537)); err == nil || ctx.Err() == nil {
		t.Fatal("accepted oversized row")
	}
}

func TestInspectionNoPTY(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	s, err := NewSSH("test", 0, 0, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(s.dir)
	q := Inspection{Pool: "tank", GUID: "42", Cache: "/data/cache", Flag: "-u", Sudo: true}
	for _, tc := range []struct {
		script string
		want   error
	}{
		{`printf 'sensitive PTY refused by remote sshd; refusing un-cancellable read' >&2;exit 97`, ErrNoPTY},
		{`printf 'sensitive PTY allocation request failed on channel 0' >&2;exit 255`, ErrNoPTY},
		{`printf 'incomplete';echo sensitive >&2;exit 255`, ErrTransport},
		{`echo sensitive >&2;exit 97`, nil},
	} {
		if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\n"+tc.script), 0700); err != nil {
			t.Fatal(err)
		}
		_, err = q.Inspect(t.Context(), s, func([]byte) error { return nil })
		if err == nil || strings.Contains(err.Error(), "sensitive") ||
			errors.Is(err, ErrNoPTY) != (tc.want == ErrNoPTY) ||
			tc.want != nil && !errors.Is(err, tc.want) || tc.want == nil && !strings.Contains(err.Error(), "exited 97") {
			t.Errorf("want %v: %v", tc.want, err)
		}
	}
}

func TestTrailingSpaceNotAMember(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	t.Setenv("LAB", dir)
	for name, body := range map[string]string{
		"zpool": `leaf='/dev/disk/by-id/scsi-FOO '
 case "$2" in -LP|-vHLP) leaf=/dev/sdb1;; -g) leaf=99;; esac
 case "$1" in
 list) printf 'tank\t1G\t0\t1G\t-\t-\t0%%\t0%%\t1x\tONLINE\t-\n\t%s\t1G\t-\t-\t-\t-\t-\t-\t-\tONLINE\n' "$leaf";;
 status) printf '  pool: tank\nconfig:\n\n\tNAME STATE READ WRITE CKSUM\n\ttank ONLINE 0 0 0\n\t  %s  ONLINE 0 0 0\nerrors: No known data errors\n' "$leaf";; esac`,
		"zdb": `touch "$LAB/ran"`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	q := Inspection{Pool: "tank", GUID: "42", Cache: "/data/cache", Flag: "-l", Leaf: Leaf{"/dev/disk/by-id/scsi-FOO", "99", "/dev/sdb1"}}
	_, err := q.Inspect(t.Context(), Local{}, func([]byte) error { return nil })
	_, statErr := os.Stat(filepath.Join(dir, "ran"))
	if !errors.Is(err, errMembers) || !os.IsNotExist(statErr) {
		t.Fatal("ran on trimmed non-member", err, statErr)
	}
}

func TestInspectionPartialLine(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	q := Inspection{Pool: "tank", GUID: "42", Cache: "/data/cache", Flag: "-C"}
	for _, tc := range []struct {
		end  string
		want error
	}{{"exec sleep 10", context.DeadlineExceeded}, {"exit 0", errShape}, {"exit 7", nil}} {
		if err := os.WriteFile(filepath.Join(dir, "zdb"), []byte("#!/bin/sh\nprintf 'ready\\npartial';"+tc.end), 0700); err != nil {
			t.Fatal(err)
		}
		ready := false
		_, err := q.Inspect(t.Context(), Local{ZDBTimeout: 500 * time.Millisecond}, func(line []byte) error { ready = string(line) == "ready"; return nil })
		if !ready || err == nil || tc.want == nil && !strings.Contains(err.Error(), "exited 7") || tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", tc.end, err)
		}
	}
}

func TestAllocatorTemplates(t *testing.T) {
	q := Inspection{Pool: "lab pool", GUID: "42", Cache: "/data/cache file", Sudo: true}
	for _, mode := range []string{"-m", "-mm"} {
		q.Flag = mode
		a, err := q.Argv()
		if err != nil || !slices.Equal(a, []string{"sudo", "-n", "zdb", "-U", q.Cache, "-P", mode, q.Pool}) {
			t.Errorf("missing fixed template %s: %q %v", mode, a, err)
		}
		if err == nil && (Check(a[2:]) == nil || check(a, true) == nil) {
			t.Error("allocator reached buffered execution")
		}
	}
	for _, mode := range []string{"-M", "-MM", "-mmm", "-mmm 0", "-mmmm", "-mL", "-m 0", "-mmv", "-mmp", "--allocated-map"} {
		q.Flag = mode
		if _, err := q.Argv(); err == nil {
			t.Error(mode)
		}
	}
	q.Flag = "-m"
	q.Pool = "tank/sub"
	if _, err := q.Argv(); err == nil {
		t.Fatal("dataset accepted")
	}
}

func TestAllocatorBudgetsAndCancellation(t *testing.T) {
	for _, tc := range []struct{ used, total int }{{4096, 0}, {0, 64 << 20}} {
		ctx, cancel := context.WithCancel(t.Context())
		sink := inspectionSink{lineLimit: 4096, used: tc.used, remaining: new((64 << 20) - tc.total), cancel: cancel}
		if _, err := sink.Write([]byte("x")); !errors.Is(err, errShape) || ctx.Err() == nil {
			t.Fatal("accepted overrun")
		}
		cancel()
	}
	// Cancel after the first delivered line, while a child owns the pipe.
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	if err := os.WriteFile(filepath.Join(dir, "zdb"), []byte("#!/bin/sh\nprintf 'Metaslabs:\\n';exec sleep 20\n"), 0700); err != nil {
		t.Fatal(err)
	}
	q := Inspection{Pool: "tank", GUID: "42", Cache: "/data/cache", Flag: "-mm"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := q.Inspect(ctx, Local{ZDBTimeout: 3 * time.Second}, func(row []byte) error { cancel(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := q.Inspect(t.Context(), &Replay{}, nil); !errors.Is(err, ErrEvidenceMode) {
		t.Fatal(err)
	}
	if _, err := q.Inspect(t.Context(), &Record{}, nil); !errors.Is(err, ErrEvidenceMode) {
		t.Fatal(err)
	}
}

func TestCommandHistoryBoundary(t *testing.T) {
	plain := []string{"zpool", "history", "lab pool"}
	sudo := append([]string{"sudo", "-n"}, plain...)
	if Check(plain) != nil || check(sudo, true) != nil || Check(sudo) == nil {
		t.Fatal("history privilege boundary")
	}
	for _, cmd := range []string{
		"zpool history", "zpool history -i", "zpool history -i tank", "zpool history -l tank", "zpool history -p tank",
		"zpool history tank/log", "zpool history tank other", "sudo zpool history tank", "sudo -n zpool get all tank",
		"sudo -n zpool history -i tank", "sudo -n zpool history tank/log",
	} {
		if check(strings.Fields(cmd), true) == nil {
			t.Fatal(cmd)
		}
	}
	for _, privileged := range []bool{false, true} {
		q := Inspection{Pool: "lab pool", GUID: "42", Flag: "history", Sudo: privileged}
		if _, err := q.Argv(); err == nil {
			t.Fatal("unplanned history")
		}
		if privileged {
			if _, err := q.PlanLog(t.Context(), Local{}, "", "zfs-2.2.2", "", block.Target{}); err == nil {
				t.Fatal("sudo on plain runner")
			}
		}
		backend := Local{Sudo: privileged}
		p, err := q.PlanLog(t.Context(), backend, "", "zfs-2.2.2", "", block.Target{})
		if err != nil {
			t.Fatal(err)
		}
		want := plain
		if privileged {
			want = sudo
		}
		if a, err := p.Argv(); err != nil || !slices.Equal(a, want) {
			t.Fatal(a, err)
		}
		if _, err := backend.Run(t.Context(), want); err != errDenied {
			t.Fatal("raw buffered history")
		}
		if _, err := p.Inspect(t.Context(), backend, func([]byte) error { return nil }); err != errDenied {
			t.Fatal("raw callback")
		}
		q.Pool = "lab pool/ds"
		if _, err := q.PlanLog(t.Context(), backend, "", "zfs-2.2.2", "", block.Target{}); err == nil {
			t.Fatal("dataset history")
		}
	}
}

func TestHistoryDeadline(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	for _, flag := range []string{"-h", block.CommandHistory} {
		q := Inspection{Pool: "lab", GUID: "42", Flag: flag}
		tool, header := "zpool", "History for 'lab':"
		if flag == "-h" {
			tool, header, q.Cache = "zdb", "History:", "/cache"
		}
		body := "#!/bin/sh\necho \"" + header + "\"\necho '2025-01-01.00:00:00 zfs set private'\nexec sleep 30\n"
		if err := os.WriteFile(filepath.Join(dir, tool), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		r := Local{Timeout: 100 * time.Millisecond, ZDBTimeout: 100 * time.Millisecond}
		plan, err := q.PlanLog(t.Context(), r, "", "zfs-2.2.2", "", block.Target{})
		if err != nil {
			t.Fatal(err)
		}
		if got, _, err := plan.ReadLog(t.Context(), r); got != nil || !errors.Is(err, context.DeadlineExceeded) || err.Error() != "history incomplete, not cached: context deadline exceeded" {
			t.Fatal(flag, err)
		}
	}
}

func TestLogBoundary(t *testing.T) {
	ctx := t.Context()
	const build = "zfs-2.2.2"
	q := Inspection{Pool: "lab pool", GUID: "42", Cache: "/lab cache"}
	r := Local{ZDBTimeout: 30 * time.Second}
	ds := block.Target{Name: "lab pool/log ds", Objset: 12, Build: build}
	for _, flag := range []string{"-i", "-ii", "-iii", "-iv", "-h", "-hh", "-hi", "-v", "--history"} {
		q.Flag = flag
		if Check([]string{"zdb", "-U", q.Cache, "-P", flag, q.Pool}) == nil {
			t.Fatal("buffered", flag)
		}
		if _, err := q.Argv(); err == nil {
			t.Fatal("unplanned", flag)
		}
		if _, err := q.PlanLog(ctx, r, "", build, "7", ds); (err == nil) != (flag == "-i") {
			t.Fatal(flag, err)
		}
	}
	q.Flag = "-i"
	for _, name := range []string{"lab pool/123", "lab pool/0x10", "lab pool/../a", "lab pool/a@s", "other/log ds"} {
		bad := ds
		bad.Name = name
		if _, err := q.PlanLog(ctx, r, "", build, "7", bad); err == nil {
			t.Fatal(name)
		}
	}
	q.Flag = "-h"
	p, err := q.PlanLog(ctx, r, "", build, "", block.Target{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Inspect(ctx, r, func([]byte) error { return nil }); err == nil {
		t.Fatal("raw callback")
	}
	forged := p
	forged.Flag = "-C"
	if _, err = forged.Argv(); err == nil {
		t.Fatal("rebound plan")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	run := func(body string) (*block.Logs, error) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "zdb"), []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		result, _, err := p.ReadLog(ctx, r)
		return result, err
	}
	if result, err := run(`printf 'History:\n%4097s\n' ''`); result != nil || !errors.Is(err, errOutputLimit) {
		t.Fatal("missed line limit", err)
	}
	// Cross the former 4 MiB cap without hitting the old event limit.
	result, err := run(`printf 'History:\n'; awk 'BEGIN {for(i=0;i<2048;i++) printf "2025-01-01.00:00:00 zfs set %02048d\n",i}'`)
	if err != nil || len(result.Events) != 2048 {
		t.Fatal("long history", err)
	}
	// Charge all bytes before trimming, including 64 MiB of blank lines.
	const overflow = `printf 'History:\n'; awk 'BEGIN {line=sprintf("%4095s", "");for(i=0;i<16384;i++) print line}'`
	if result, err := run(overflow); result != nil || err == nil || err.Error() != "internal history exceeds 64 MiB; use H for command history" {
		t.Fatal("missed raw byte limit", err)
	}
}

func TestSharingBoundary(t *testing.T) {
	q := Inspection{Pool: "lab pool", GUID: "42", Cache: "/lab cache"}
	for _, flag := range []string{"-D", "-DD", "-DDD", "-DDDD", "-T", "-TT", "-TTT", "-TTTT", "-S", "-DT"} {
		q.Flag = flag
		want := []string{"zdb", "-U", q.Cache, "-P", flag, q.Pool}
		if Check(want) == nil {
			t.Fatal("buffered", flag)
		}
		if _, err := q.Argv(); err == nil {
			t.Fatal("unplanned", flag)
		}
		p, err := q.PlanSharing("zfs-2.2.2", "1.00", "")
		if flag != "-D" && flag != "-T" && flag != "-TT" {
			if err == nil {
				t.Fatal(flag)
			}
			continue
		}
		a, e := p.Argv()
		if err != nil || e != nil || !slices.Equal(a, want) {
			t.Fatal(a, err, e)
		}
		for _, backend := range []Runner{&Replay{}, &Record{}} {
			if _, _, err = p.ReadSharing(t.Context(), backend); !errors.Is(err, ErrEvidenceMode) {
				t.Fatal(err)
			}
		}
		p.Flag = "-DD"
		if _, err = p.Argv(); err == nil {
			t.Fatal("forged ticket")
		}
	}
	for _, bad := range [][4]string{{"-T", "zfs-2.1.14", "1.00", ""}, {"-TT", "", "1.00", ""}, {"-D", "zfs-2.2.2", "?", ""}, {"-D", "zfs-2.3.9+qs", "1.00", "33554433"}, {"-D", "zfs-2.3.9", "1.00", ""}} {
		q.Flag = bad[0]
		if _, err := q.PlanSharing(bad[1], bad[2], bad[3]); err == nil {
			t.Fatal(bad)
		}
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	q.Flag = "-D"
	p, err := q.PlanSharing("zfs-2.2.2", "2.12", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, output := range []string{"printf '%257s' x", `dd if=/dev/zero bs=65537 count=1 2>/dev/null | tr '\000' '\n'`} {
		if err := os.WriteFile(filepath.Join(dir, "zdb"), []byte("#!/bin/sh\n"+output+"\nexec sleep 20\n"), 0700); err != nil {
			t.Fatal(err)
		}
		if _, _, err = p.ReadSharing(t.Context(), Local{ZDBTimeout: 3 * time.Second}); !errors.Is(err, errOutputLimit) {
			t.Fatal("stream did not cancel on overrun", err)
		}
	}
}
