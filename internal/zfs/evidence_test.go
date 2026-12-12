package zfs

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
