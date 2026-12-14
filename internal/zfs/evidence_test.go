package zfs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/runner"
)

func evidenceFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../testdata/evidence/" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func decodeFixture(flag, pool, text string) (Evidence, error) {
	d := decoder{q: runner.Inspection{Pool: pool, GUID: "1000", Flag: flag, Leaf: runner.Leaf{GUID: "1002"}}}
	if flag == "-dddd" {
		d.Objects = []string{"51", "52", "64"}
		if pool == "Dev-Pool" {
			d.Objects[2] = "65"
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if err := d.line([]byte(line)); err != nil {
			return Evidence{}, err
		}
	}
	return d.Evidence, d.finish()
}
func TestPoolEvidence(t *testing.T) {
	for lab, pool := range map[string]string{"linux": "tank", "core": "Dev-Pool"} {
		for mode, flag := range map[string]string{"config": "-C", "uber": "-u", "features": "-dddd", "label": "-l", "ring": "-lu"} {
			text := evidenceFixture(t, lab+"-"+mode)
			e, err := decodeFixture(flag, pool, text)
			if err != nil {
				t.Fatalf("%s %s: %v", lab, mode, err)
			}
			switch mode {
			case "config":
				if len(e.Nodes) < 4 || e.Nodes[1].Ashift != 12 || e.Nodes[2].Depth != 2 {
					t.Fatal(e.Nodes)
				}
			case "uber":
				if len(e.Uber) != 1 || e.Uber[0].TXG == 0 || e.Uber[0].Delay == nil {
					t.Fatal(e.Uber)
				}
			case "features":
				if e.Features[0]["org.illumos:lz4_compress"] != 1 || e.Features[2]["com.delphix:enabled_txg"] != 4 {
					t.Fatal(e.Features)
				}
			case "label", "ring":
				if len(e.Labels) != 1 || e.Labels[0].Copies != "0,1,2,3" || mode == "ring" && len(e.Uber) != 2 {
					t.Fatal(e.Labels, e.Uber)
				}
			}
		}
	}
}

func TestEvidenceShapes(t *testing.T) {
	label := evidenceFixture(t, "linux-label")
	bad := strings.Replace(label, "LABEL 0", "LABEL 0 (Bad label cksum)", 1)
	e, err := decodeFixture("-l", "tank", bad)
	if err != nil || !e.Labels[0].Bad {
		t.Fatal(e, err)
	}
	first := strings.Replace(label, "0 1 2 3", "0 2", 1)
	second := strings.NewReplacer("LABEL 0", "LABEL 1", "0 1 2 3", "1 3").Replace(label)
	if split, err := decodeFixture("-l", "tank", first+second); err != nil || len(split.Labels) != 2 {
		t.Fatal(err)
	}
	for _, text := range []string{
		strings.Replace(label, "0 1 2 3", "0 1 3", 1),
		strings.Replace(label, "0 1 2 3", "0 0 2 3", 1),
		strings.Replace(label, "pool_guid: 1000", "pool_guid: 1234", 1),
		strings.Replace(label, "guid: 1002", "guid: 9090", 1),
		label + label, "failed to unpack label 2\n",
	} {
		if _, err := decodeFixture("-l", "tank", text); err == nil {
			t.Fatal("accepted invalid label set")
		}
	}
	config := evidenceFixture(t, "linux-config")
	for _, invalid := range []string{
		strings.Replace(config, "children[1]", "children[0]", 1),
		strings.Replace(config, "version: 5000", "version: 9999", 1),
		strings.Split(config, "children[2]:")[0],
	} {
		if _, err := decodeFixture("-C", "tank", invalid); err == nil {
			t.Fatal("accepted bad config")
		}
	}
	// 2.3 adds the BP line and RAIDZ reflow fields, without changing MMP units.
	text := strings.Replace(evidenceFixture(t, "linux-uber"), "\tmmp_magic", "\tbp = DVA[0]=<0:abcd:1000> cksum=discard\n\tmmp_magic", 1) + "\traidz_reflow state=2 off=4096\n"
	e, err = decodeFixture("-u", "tank", text)
	if err != nil || *e.Uber[0].Reflow != 2 {
		t.Fatal(e, err)
	}
	for _, bad := range []string{"", text + "bad row\n", strings.Split(text, "checkpoint_txg")[0], strings.Replace(text, "version = 5000", "version = 888", 1)} {
		if _, err := decodeFixture("-u", "tank", bad); err == nil {
			t.Fatal("accepted invalid uberblock")
		}
	}
}

func TestMOSSecretsNeverRecorded(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	t.Setenv("LAB", dir)
	const canary = "SECRET_CANARY_7e1517"
	for _, kind := range []string{"features", "directory"} {
		text := evidenceFixture(t, "linux-"+kind)
		if kind == "directory" {
			text += "\t\torg.illumos:checksum_salt = " + canary + "\n\t\tother = " + canary + "\n"
		}
		if err := os.WriteFile(filepath.Join(dir, kind), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range map[string]string{
		"zpool": `case "$5" in guid) echo 1000;; cachefile) echo "$LAB/cache";; *) exit 1;; esac`,
		"zdb": `echo called >>"$LAB/ran"; echo SECRET_CANARY_7e1517 >&2
 case "$6" in 1) cat "$LAB/directory";; 51) cat "$LAB/features";; *) exit 1;; esac`,
		"cache": "fixture",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	c := Collector{Runner: runner.Local{}}
	ctx := t.Context()
	p, err := c.PlanEvidence(ctx, EvidencePlan{Query: runner.Inspection{Pool: "tank", GUID: "1000", Flag: "-dddd"}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	record, err := runner.NewRecord(filepath.Join(dir, "record"), c.Runner, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (Collector{Runner: record}).PlanEvidence(ctx, p, 0); !errors.Is(err, runner.ErrEvidenceMode) {
		t.Fatal(err)
	}
	if _, err := p.Query.Inspect(ctx, record, nil); !errors.Is(err, runner.ErrEvidenceMode) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); !os.IsNotExist(err) {
		t.Fatal("recording started zdb")
	}
	root, token, err := c.RunEvidence(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	p.Query.Objects = token
	data, _, err := c.RunEvidence(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Save(data); err != nil {
		t.Fatal(err)
	}
	cached, err := p.Cached()
	if err != nil || cached == nil || cached.Features[0]["org.illumos:lz4_compress"] != 1 {
		t.Fatal(err)
	}
	other := p
	other.Host = "other"
	if got, err := other.Cached(); got != nil || err != nil {
		t.Fatal("cross-host cache hit", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "features"), []byte("unexpected "+canary+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, _, err := c.RunEvidence(ctx, p); got != nil || err == nil || strings.Contains(err.Error(), canary) {
		t.Fatal("retained bad output or exposed a diagnostic")
	}
	buf, err := json.Marshal([]any{root, data, cached})
	if err != nil || bytes.Contains(buf, []byte(canary)) {
		t.Fatal("canary retained in evidence")
	}
	for _, sub := range []string{"record", "ncdu-zfs"} {
		err := filepath.WalkDir(filepath.Join(dir, sub), func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(path)
			if bytes.Contains(b, []byte(canary)) {
				t.Fatal("canary on disk")
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestAuxiliaryTrees(t *testing.T) {
	// Real MOS and label output omit the auxiliary arrays. Verify the
	// review's synthetic nested-array case separately, without promoting
	// any of those fields (even children) into the displayed topology.
	config := evidenceFixture(t, "linux-aux-config")
	label := strings.NewReplacer("'file'", "'disk'", "1001", "1002").Replace(evidenceFixture(t, "linux-aux-label"))
	if e, err := decodeFixture("-l", "tank", label); err != nil || len(e.Labels) != 1 {
		t.Fatal(err)
	}
	const aux = `            spares[0]:
                type: 'disk'
                guid: 1009
                is_spare: 1
            l2cache[0]:
                type: 'disk'
                guid: 1010
                ashift: 12
                children[0]:
                    guid: 999
`
	mixed := strings.Replace(config, "            children[0]:", aux+"            children[0]:", 1)
	for _, text := range []string{config, mixed} {
		e, err := decodeFixture("-C", "tank", text)
		if err != nil || len(e.Nodes) != 2 || e.Nodes[1].GUID != "1001" {
			t.Fatal(e.Nodes, err)
		}
	}
	if _, err := decodeFixture("-C", "tank", strings.Replace(mixed, "guid: 1001", "guid: invalid", 1)); err == nil {
		t.Fatal("skipped real sibling validation")
	}
}

func TestRemovedLogAshift(t *testing.T) {
	text := evidenceFixture(t, "linux-hole-config")
	for _, kind := range []string{"hole", "indirect", "disk", "file"} {
		e, err := decodeFixture("-C", "tank", strings.Replace(text, "'hole'", "'"+kind+"'", 1))
		if kind == "hole" || kind == "indirect" {
			if err != nil || len(e.Nodes) != 4 || e.Nodes[2].Kind != kind || e.Nodes[2].Ashift != 0 {
				t.Errorf("%s: %v %v", kind, e.Nodes, err)
			}
		} else if err == nil {
			t.Errorf("accepted zero ashift on %s", kind)
		}
	}
	for _, n := range []string{"8", "21"} {
		if _, err := decodeFixture("-C", "tank", strings.Replace(text, "ashift: 0", "ashift: "+n, 1)); err == nil {
			t.Fatal("invalid hole ashift", n)
		}
	}
}

func TestDistributedSpare(t *testing.T) {
	text := strings.Replace(evidenceFixture(t, "linux-config"), "'raidz'", "'draid'", 1)
	before, tail, _ := strings.Cut(text, "type: 'disk'")
	_, after, _ := strings.Cut(tail, "com.delphix:vdev_zap_leaf: 68")
	text = before + `type: 'spare'
                    id: 0
                    guid: 1098
                    children[0]:
                        type: 'disk'
                        id: 0
                        guid: 1002
                    children[1]:
                        type: 'dspare'
                        id: 1
                        guid: 1099` + after
	e, err := decodeFixture("-C", "tank", text)
	if err != nil || len(e.Nodes) < 5 || e.Nodes[4].Kind != "dspare" || e.Nodes[4].GUID != "1099" {
		t.Fatal(e.Nodes, err)
	}
	if _, err := decodeFixture("-C", "tank", strings.Replace(text, "'spare'", "'dspare'", 1)); err == nil {
		t.Fatal("accepted dspare as a parent")
	}
}

func TestEvidenceRecacheAfterCrash(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	p := EvidencePlan{Query: runner.Inspection{Pool: "tank", GUID: "1000", Cache: "/data/cache", Flag: "-u"}}
	e := &Evidence{At: time.Now(), Uber: []Uber{{TXG: 7}}}
	if err := p.Save(e); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(os.Getenv("XDG_CACHE_HOME"), "ncdu-zfs", "1000", p.file()+".tmp")
	if err := os.WriteFile(stale, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	e.Uber[0].TXG++
	if err := p.Save(e); err != nil {
		t.Fatal(err)
	}
	if got, err := p.Cached(); err != nil || got == nil || got.Uber[0].TXG != 8 {
		t.Fatal(got, err)
	}
	if b, err := os.ReadFile(stale); err != nil || string(b) != "partial" {
		t.Fatal("touched foreign temporary file")
	}
}

func TestSudoCachePreflight(t *testing.T) {
	dir := ddtLab(t)
	t.Setenv("DENY", "")
	// The login user cannot stat the cache. Only the fake sudo can see it.
	for name, body := range map[string]string{
		"test": `exit 1`,
		"sudo": `if [ "$DENY" = "$3" ]; then echo 'sudo: private diagnostic' >&2; exit 1; fi
[ "$1" = -n ] && [ "$2" = test ] && [ "$4" = "$LAB/cache" ] && test "$3" "$4"`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	c := Collector{Runner: runner.Local{Sudo: true}}
	if p, err := c.PlanMetadata(ctx, "tank", false); err != nil || !strings.Contains(p.Unavailable, "missing, empty") || len(p.Argv) != 0 {
		t.Fatalf("plain test: %+v, %v", p, err)
	}
	if p, err := c.PlanMetadata(ctx, "tank", true); err != nil || len(p.Argv) == 0 {
		t.Errorf("sudo metadata: %+v, %v", p, err)
	}
	plan := EvidencePlan{Query: runner.Inspection{Pool: "tank", GUID: "1000", Flag: "-C", Sudo: true}}
	if _, err := c.PlanEvidence(ctx, plan, 0); err != nil {
		t.Errorf("sudo evidence: %v", err)
	}
	for _, flag := range []string{"-f", "-s"} {
		t.Setenv("DENY", flag)
		p, err := c.PlanMetadata(ctx, "tank", true)
		if err != nil || len(p.Argv) != 0 || !strings.Contains(p.Unavailable, "sudo -n") ||
			!strings.Contains(p.Unavailable, "/usr/bin/test") || strings.Contains(p.Unavailable, "private") {
			t.Errorf("denied %s: %+v, %v", flag, p, err)
		}
		plan.Query.Flag = "-h"
		if _, err := c.PlanEvidence(ctx, plan, 0); err == nil || err.Error() != p.Unavailable {
			t.Errorf("history refusal: %v", err)
		}
	}
	t.Setenv("DENY", "")
	if err := os.Truncate(filepath.Join(dir, "cache"), 0); err != nil {
		t.Fatal(err)
	}
	if p, err := c.PlanMetadata(ctx, "tank", true); err != nil || !strings.Contains(p.Unavailable, "missing, empty") || len(p.Argv) != 0 {
		t.Fatalf("empty cache: %+v, %v", p, err)
	}
}

func ddtLab(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	t.Setenv("LAB", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	for name, body := range map[string]string{
		"zpool": `case "$5" in guid) echo 1000;; cachefile) echo "$LAB/cache";; *) exit 1;; esac`,
		"zfs":   `echo zfs-2.2.2`, "cache": "fixture",
		"zdb": `case "$4" in
 -D) printf 'DDT-sha256-zap-unique: 2 entries, size 512 on disk, 256 in core\ndedup = 1.00, compress = 1.00, copies = 1.00, dedup * compress / copies = 1.00\n';;
 -DD) cat ../sharing/testdata/2.2.2-DD.txt && : > "$LAB/done";; *) exit 1;; esac`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The fixture marks the end of -DD or -ii. Advance virtual time when the next
// command (post-read identity check) requests its deadline, not at admission.
type ticketClock struct {
	context.Context
	done string
}

func (c ticketClock) Deadline() (time.Time, bool) {
	if os.Remove(c.done) == nil {
		time.Sleep(6 * time.Second)
	}
	return c.Context.Deadline()
}

func liveDDT(t *testing.T) (Collector, EvidencePlan, *Evidence) {
	t.Helper()
	c := Collector{Runner: runner.Local{}}
	ctx := t.Context()
	p, err := c.PlanEvidence(ctx, EvidencePlan{Build: "zfs-2.2.2", DedupRatio: "1.00", Query: runner.Inspection{Pool: "lab pool", GUID: "1000", Flag: "-D"}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	e, _, err := c.RunEvidence(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	return c, p, e
}

func TestHistogramTicketExpiry(t *testing.T) {
	dir := ddtLab(t)
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		c, p, e := liveDDT(t)
		time.Sleep(4*time.Minute + 55*time.Second)
		plan, err := c.PlanHistogram(ctx, p, e)
		if err != nil {
			t.Fatal(err)
		}
		report, _, err := c.RunEvidence(ticketClock{ctx, filepath.Join(dir, "done")}, plan)
		if err != nil || len(report.Sharing.Histogram) != 4 || report.At.Sub(e.At) != 5*time.Minute+time.Second {
			t.Fatal("lost admitted histogram", time.Since(e.At), err)
		}
		if _, err := c.PlanHistogram(ctx, p, e); err == nil || !strings.Contains(err.Error(), "expired") {
			t.Fatal("expired plan", err)
		}
		if _, _, err := c.RunEvidence(ctx, plan); err == nil || !strings.Contains(err.Error(), "expired") {
			t.Fatal("expired dispatch", err)
		}
	})
}

func logLab(t *testing.T) string {
	t.Helper()
	dir := ddtLab(t)
	t.Setenv("LOG_TEST_BUILD", "")
	t.Setenv("LOG_TEST_REPLACE", "")
	for name, body := range map[string]string{
		"zfs": `case "$1" in
 version) echo "${LOG_TEST_BUILD:-zfs-2.2.2}";;
 list) id=7; if test -e "$LAB/replaced";then id=8;fi;printf 'tank/log ds\t%s\t12\tfilesystem\n' "$id";; esac`,
		"zdb": `echo "$4" >>"$LAB/ran"
 case "$4" in
 -h) printf 'History:\n2025-01-01.01:01:01 zfs set private=x tank/log\n';;
 -i|-ii) printf 'Dataset tank/log ds [ZPL], ID 12, cr_txg 18, 1000, 5 objects\n';;
 *) exit 2;; esac
 if test "$4" = -ii; then : > "$LAB/done"; fi
 if test -n "$LOG_TEST_REPLACE";then touch "$LAB/replaced";fi`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestIntentTicketExpiry(t *testing.T) {
	dir := logLab(t)
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		c := Collector{Runner: runner.Local{}}
		p, err := c.PlanEvidence(ctx, EvidencePlan{Build: "zfs-2.2.2", Dataset: "tank/log ds", DatasetGUID: "7",
			Query: runner.Inspection{Pool: "tank", GUID: "1000", Flag: "-i"}}, 0)
		if err != nil {
			t.Fatal(err)
		}
		e, _, err := c.RunEvidence(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(4*time.Minute + 55*time.Second)
		plan, err := c.PlanIntentCounts(ctx, p, e)
		if err != nil {
			t.Fatal(err)
		}
		report, _, err := c.RunEvidence(ticketClock{ctx, filepath.Join(dir, "done")}, plan)
		if err != nil || report.Logs.Intent.Creation != 18 || report.At.Sub(e.At) != 5*time.Minute+time.Second {
			t.Fatal("lost admitted intent read", time.Since(e.At), err)
		}
		if _, err := c.PlanIntentCounts(ctx, p, e); err == nil || !strings.Contains(err.Error(), "expired") {
			t.Fatal("expired plan", err)
		}
		if _, _, err := c.RunEvidence(ctx, plan); err == nil || !strings.Contains(err.Error(), "expired") {
			t.Fatal("expired dispatch", err)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "ran")); err != nil || string(b) != "-i\n-ii\n" {
			t.Fatal("unexpected launches", err)
		}
	})
}

func TestHistoryCacheVersions(t *testing.T) {
	dir := logLab(t)
	script := `#!/bin/sh
 case "$1" in
  get) case "$5" in guid) echo 1000;; cachefile) echo "$LAB/cache";; esac;;
  history) if test -e "$LAB/deny"; then echo 'private: permission denied' >&2; exit 1; fi
  echo "History for 'tank':"
  echo '2025-01-01.01:01:01 zfs clone private/dataset@snap tank/log'
  echo;; esac`
	if err := os.WriteFile(filepath.Join(dir, "zpool"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	c := Collector{Runner: runner.Local{}}
	ctx := t.Context()
	for _, flag := range []string{"-h", "history"} {
		if flag == "history" {
			if err := os.Remove(filepath.Join(dir, "cache")); err != nil {
				t.Fatal(err)
			}
		}
		p, err := c.PlanEvidence(ctx, EvidencePlan{Build: "zfs-2.2.2", Query: runner.Inspection{Pool: "tank", GUID: "1000", Flag: flag}}, 0)
		if err != nil {
			t.Fatal(err)
		}
		if flag == "-h" {
			root := filepath.Join(dir, "ncdu-zfs", "1000")
			if err := os.MkdirAll(root, 0700); err != nil {
				t.Fatal(err)
			}
			for _, version := range []string{"logs-v1-", "logs-v2-"} {
				old := version + p.file()[strings.LastIndexByte(p.file(), '-')+1:]
				if err := os.WriteFile(filepath.Join(root, old), []byte("obsolete"), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		if got, err := p.Cached(); err != nil || got != nil {
			t.Fatal("reused obsolete or other source", err)
		}
		e, _, err := c.RunEvidence(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if err = p.Save(e); err != nil {
			t.Fatal(err)
		}
		if got, err := p.Cached(); err != nil || got == nil {
			t.Fatal("missing fresh cache", err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, "ncdu-zfs", "1000", p.file()))
		if err != nil || bytes.Contains(raw, []byte("private")) || bytes.Contains(raw, []byte("tank")) || bytes.Contains(raw, []byte("zfs ")) {
			t.Fatal("raw arguments in cache", err)
		}
		if flag == "history" {
			if err = os.WriteFile(filepath.Join(dir, "deny"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			if got, _, err := c.RunEvidence(ctx, p); got != nil || err == nil || !strings.Contains(err.Error(), "--sudo") || strings.Contains(err.Error(), "private") {
				t.Fatal("missing or unsafe permission hint")
			}
		}
	}
}

func TestLogConsentAndIdentity(t *testing.T) {
	dir := logLab(t)
	ctx := t.Context()
	c := Collector{Runner: runner.Local{}}
	for _, flag := range []string{"-h", "-i"} {
		p := EvidencePlan{Build: "zfs-2.2.2", Query: runner.Inspection{Pool: "tank", GUID: "1000", Flag: flag}}
		if flag == "-i" {
			p.Dataset, p.DatasetGUID = "tank/log ds", "7"
		}
		for _, backend := range []runner.Runner{&runner.Record{}, &runner.Replay{}} {
			if _, err := (Collector{Runner: backend}).PlanEvidence(ctx, p, 0); !errors.Is(err, runner.ErrEvidenceMode) {
				t.Fatal(err)
			}
		}
		p, err := c.PlanEvidence(ctx, p, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("LOG_TEST_BUILD", "zfs-2.3.9")
		if _, _, err = c.RunEvidence(ctx, p); err == nil {
			t.Fatal("changed build")
		}
		t.Setenv("LOG_TEST_BUILD", "")
		e, _, err := c.RunEvidence(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if err = p.Save(e); err != nil {
			t.Fatal(err)
		}
		cached, err := p.Cached()
		if err != nil || cached == nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "ncdu-zfs", "1000", p.file())
		raw, err := os.ReadFile(path)
		if err != nil || bytes.Contains(raw, []byte("private")) || bytes.Contains(raw, []byte("tank")) {
			t.Fatal("unsafe cache", err)
		}
		if flag == "-h" {
			if err = os.WriteFile(path, bytes.Replace(raw, []byte("set property"), []byte("private"), 1), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = p.Cached(); err == nil {
				t.Fatal("free text from cache")
			}
			continue
		}
		if _, err = c.PlanIntentCounts(ctx, p, cached); err == nil {
			t.Fatal("cached header ticket")
		}
		next, err := c.PlanIntentCounts(ctx, p, e)
		if err != nil {
			t.Fatal(err)
		}
		a, err := next.Query.Argv()
		if err != nil || strings.Join(a, "|") != "zdb|-U|"+dir+"/cache|-P|-ii|tank/log ds" {
			t.Fatal(a, err)
		}
		t.Setenv("LOG_TEST_REPLACE", "yes")
		if got, _, err := c.RunEvidence(ctx, next); err == nil || got != nil {
			t.Fatal("dataset replaced during read")
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "ran")); err != nil || string(b) != "-h\n-i\n-ii\n" {
		t.Fatal("unexpected launches", err)
	}
}

func TestDDTConsentAndCache(t *testing.T) {
	dir := ddtLab(t)
	ctx := t.Context()
	c, p, e := liveDDT(t)
	var err error
	if err = p.Save(e); err != nil {
		t.Fatal(err)
	}
	cached, err := p.Cached()
	if err != nil || cached == nil {
		t.Fatal(err)
	}
	if _, err = c.PlanHistogram(ctx, p, cached); err == nil {
		t.Fatal("cached summary authorized histogram")
	}
	plan, err := c.PlanHistogram(ctx, p, e)
	if err != nil {
		t.Fatal(err)
	}
	a, err := plan.Query.Argv()
	if err != nil || strings.Join(a, "|") != "zdb|-U|"+dir+"/cache|-P|-DD|lab pool" {
		t.Fatal(a, err)
	}
	report, _, err := c.RunEvidence(ctx, plan)
	if err != nil || len(report.Sharing.Histogram) != 4 {
		t.Fatal(err)
	}
	at := e.At
	e.At = at.Add(time.Minute)
	if _, err = c.PlanHistogram(ctx, p, e); err == nil {
		t.Error("future preflight")
	}
	e.At = at.Add(-6 * time.Minute)
	if _, err = c.PlanHistogram(ctx, p, e); err == nil {
		t.Fatal("stale preflight")
	}
}
