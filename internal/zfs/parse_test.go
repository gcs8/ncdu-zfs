package zfs

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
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
		_, err := ParseProperties([]byte(data), map[string]bool{tc.name: true}, []string{"atime"})
		if (err == nil) != tc.valid {
			t.Errorf("%q from %q: %v", tc.name, tc.parent, err)
		}
	}
}

func TestPropertyRows(t *testing.T) {
	const a = "tank/a\ttype\t-\tfilesystem\n"
	const b = "tank/b\ttype\t-\tfilesystem\n"
	const used = "tank/a\tused\t-\t10\n"
	for _, row := range []string{used + "continued\n", strings.TrimSuffix(used, "\n") + "\textra\n", used + "tank/b\tused\t-\t7\n" + used} {
		names := map[string]bool{"tank/a": true}
		if strings.Contains(row, "tank/b") {
			names["tank/b"] = true
		}
		if _, err := ParseProperties([]byte(row), names, []string{"used"}); err == nil {
			t.Errorf("accepted invalid numeric rows %q", row)
		}
	}
	for _, key := range []string{"bad,key", "all"} {
		c := Collector{Runner: runFunc(func(context.Context, []string) (runner.Result, error) {
			return runner.Result{Stdout: []byte("tank\ttype\ntank\t" + key + "\n")}, nil
		})}
		if _, err := c.propertyKeys(t.Context(), fullCmd); !errors.Is(err, errAmbiguousProperties) {
			t.Errorf("accepted key %q: %v", key, err)
		}
	}
	const note = "tank/a\tapp:note\tlocal\thello\n"
	const mount = "tank/a\tmountpoint\tlocal\t/mnt\n"
	for label, rows := range map[string]string{
		"native transition":   a + mount + used + b,
		"missing next native": a + mount + b,
		"truncated native":    a + b + "tank/b\tmountpoint\tlocal\t/mnt\n",
		"mixed headers":       a + "tank/b\tsize\t-\t123\n",
		"header source":       strings.Replace(a, "\t-\t", "\tlocal\t", 1) + b,
		"volume transition":   "tank/a\ttype\t-\tvolume\ntank/a\trootcontext\tdefault\tnone\ntank/a\trelatime\tdefault\ton\n" + b,
		"pool native suffix":  "tank/a\tsize\t-\t1\n" + note + used + "tank/b\tsize\t-\t2\n",
		"user suffix":         a + note + used + b,
		"dataset feature":     a + note + "tank/a\tfeature@foo\tlocal\ton\n" + b,
		"duplicate":           a + note + note + b,
		"reopened":            a + b + a,
		"after text":          b + "tank/b\tmountpoint\tlocal\t/mnt\ntank/b\tsharenfs\t-\toff\ntank/b\tchecksum\t-\ton\n" + a,
		"bad header":          used + b,
		"non-header start":    used + strings.Replace(used, "tank/a", "tank/b", 1),
		"unlisted":            a + strings.ReplaceAll(b, "tank/b", "tank/c"),
	} {
		if _, err := ParseProperties([]byte(rows), map[string]bool{"tank/a": true, "tank/b": true}, nil); err == nil {
			t.Errorf("accepted ambiguous recording: %s", label)
		}
	}
}

func TestRecordedProperties(t *testing.T) {
	const keys = "type,quantastor:name"
	const a = "tank/a\ttype\t-\tfilesystem\ntank/a\tquantastor:name\tlocal\tfirst\n"
	const b = "tank/b\ttype\t-\tfilesystem\ntank/b\tquantastor:name\tlocal\tsecond\n"
	for _, mode := range []string{"targeted", "fallback", "full"} {
		for _, ambiguous := range []bool{false, true} {
			dir := t.TempDir()
			cmd, data := targetCmd+keys+" tank/a tank/b", a+b
			if mode == "full" {
				cmd = datasetGet
			} else if mode == "fallback" {
				cmd, data = fullCmd+keys, a+strings.ReplaceAll(a, "tank/a", "tank/elsewhere")+b
			}
			if ambiguous {
				data += "tank/b\tused\t-\t1\n"
			}
			rec, err := runner.NewRecord(dir, runFunc(func(context.Context, []string) (runner.Result, error) {
				return runner.Result{Stdout: []byte(data)}, nil
			}), false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = rec.Run(t.Context(), strings.Fields(cmd)); err != nil {
				t.Fatal(err)
			}
			if err = rec.Close(); err != nil {
				t.Fatal(err)
			}
			rp, err := runner.NewReplay(dir, false)
			if err != nil {
				t.Fatal(err)
			}
			c := Collector{Runner: rp}
			names := map[string]bool{"tank/a": true, "tank/b": true}
			var r propertyResult
			if mode == "full" {
				r, err = c.allProperties(t.Context(), fullCmd, names)
			} else {
				r, err = c.collectDatasetProps(t.Context(), names, keys)
			}
			rp.Close()
			if ambiguous {
				if err == nil || !strings.Contains(err.Error(), "recording contains ambiguous property rows; re-record with this version") {
					t.Errorf("%s: %v", cmd, err)
				}
			} else if err != nil || len(r.props) != 2 || r.props["tank/b"]["quantastor:name"].Value != "second" {
				t.Errorf("%s: %v %v", cmd, r, err)
			}
		}
	}
}

func TestPoolPropertyDiscovery(t *testing.T) {
	calls := 0
	c := Collector{Runner: runFunc(func(_ context.Context, a []string) (runner.Result, error) {
		calls++
		var out strings.Builder
		for _, name := range []string{"media", "tank"} {
			if len(a) > 6 && !slices.Contains(a[6:], name) {
				continue
			}
			if a[4] == "name,property" {
				// Without operands, only the first pool's key is listed.
				key := name
				if len(a) == 6 {
					key = "media"
				}
				fmt.Fprintf(&out, "%s\tsize\n%s\tapp:%s\n", name, name, key)
				continue
			}
			for key := range strings.SplitSeq(a[5], ",") {
				source, value := "default", "-"
				switch key {
				case "size":
					source, value = "-", "100"
				case "app:" + name:
					source, value = "local", name
				}
				fmt.Fprintf(&out, "%s\t%s\t%s\t%s\n", name, key, source, value)
			}
		}
		return runner.Result{Stdout: []byte(out.String())}, nil
	})}
	names := map[string]bool{"media": true, "tank": true}
	r, err := c.allProperties(t.Context(), poolCmd, names)
	if err != nil || calls > 5 {
		t.Fatalf("%d commands: %v", calls, err)
	}
	for name := range names {
		p := r.props[name]
		if p["app:"+name].Value != name || p["size"].Value != "100" || len(p) != 2 {
			t.Errorf("%s: %v", name, p)
		}
	}
}

func TestLegacyUIPoolProperties(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rec")
	// v0.4.0 recorded the values directly, without a property key query.
	rec, err := runner.NewRecord(dir, runFunc(func(_ context.Context, a []string) (runner.Result, error) {
		cmd := strings.Join(a, " ")
		switch cmd {
		case poolCmd + "all":
			return runner.Result{Stdout: []byte("tank\tsize\t-\t100\ntank\tashift\tlocal\t12\n")}, nil
		case datasetList2:
			return runner.Result{Stdout: []byte("tank\n")}, nil
		case targetCmd + uiProps + " tank":
			var rows strings.Builder
			for k := range strings.SplitSeq(uiProps, ",") {
				fmt.Fprintf(&rows, "tank\t%s\t-\t-\n", k)
			}
			return runner.Result{Stdout: []byte(rows.String())}, nil
		}
		result, ok := baseStub(cmd)
		if !ok {
			t.Fatalf("unexpected command %q", cmd)
		}
		return result, nil
	}), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{
		poolList, poolCmd + "all", "zpool list -vp", "zfs version",
		"cat /proc/spl/kstat/zfs/arcstats", datasetList2, targetCmd + uiProps + " tank",
	} {
		if _, err := rec.Run(t.Context(), strings.Fields(cmd)); err != nil {
			t.Fatal(err)
		}
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	rp, err := runner.NewReplay(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rp.Close()
	inv, err := (Collector{Runner: rp}).CollectUI(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Pools) != 1 {
		t.Fatalf("got %d pools, want 1", len(inv.Pools))
	}
	if got := inv.Pools[0].Props["ashift"].Value; got != "12" {
		t.Errorf("ashift = %q, want 12", got)
	}
}

func TestPoolGetUsage(t *testing.T) {
	const vdev = "Expected a list of vdevs in \"tank\", but got:\n\tmedia "
	for _, tc := range []struct {
		exit                int
		diagnostic, present string
		drop                bool
	}{
		{2, "missing pool name.", "tank", true},
		{2, vdev + "(unknown)", "tank", true},
		{2, vdev + "(unknown)\npermission denied", "tank", false},
		{2, vdev + "(pool)", "tank\nmedia", false},
		{1, "missing pool name.", "tank", false},
		{2, "missing pool name.", "tank\nmedia", false},
		{2, "missing pool name.\npermission denied", "tank", false},
		{2, "invalid property", "tank", false},
	} {
		gets := 0
		c := Collector{Runner: runFunc(func(_ context.Context, a []string) (runner.Result, error) {
			if a[1] == "list" {
				return runner.Result{Stdout: []byte(tc.present + "\n")}, nil
			}
			gets++
			if slices.Contains(a, "media") {
				return runner.Result{Exit: tc.exit, Stderr: []byte(tc.diagnostic + "\n\nusage:\n\tget [-Hp] ...\n")}, nil
			}
			return runner.Result{Stdout: []byte("tank\tsize\t-\t100\n")}, nil
		})}
		names := []string{"tank", "media"}
		if strings.HasPrefix(tc.diagnostic, "missing") {
			slices.Reverse(names)
		}
		got, err := c.properties(t.Context(), poolCmd, "size", names, false)
		if tc.drop && (err != nil || len(got) != 1 || got["tank"]["size"].Value != "100") || !tc.drop && (err == nil || gets != 1) {
			t.Errorf("exit %d %q present %q: %v, %v (%d gets)", tc.exit, tc.diagnostic, tc.present, got, err, gets)
		}
	}
}

func TestPropertyChurn(t *testing.T) {
	for _, stage := range []string{"keys", "values", "explicit", "permission"} {
		c := Collector{Runner: runFunc(func(_ context.Context, a []string) (runner.Result, error) {
			cmd := strings.Join(a, " ")
			if r, ok := baseStub(cmd); ok {
				if cmd == poolList {
					r.Stdout = append(r.Stdout, bytes.ReplaceAll(r.Stdout, []byte("tank"), []byte("gone"))...)
				}
				return r, nil
			}
			switch {
			case a[0] == "zpool" && a[4] == "name,property":
				name := a[6]
				if name == "gone" && (stage == "keys" || stage == "permission") {
					return runner.Result{Exit: 1, Stderr: []byte("cannot open 'gone': no such pool\n")}, nil
				}
				data := name + "	size\n"
				if name == "gone" && stage == "explicit" {
					data += "gone	comment\n"
				}
				return runner.Result{Stdout: []byte(data)}, nil
			case a[0] == "zpool" && stage == "explicit":
				if a[len(a)-1] == "gone" {
					return runner.Result{Exit: 1, Stderr: []byte("cannot open 'gone': no such pool\n")}, nil
				}
				return runner.Result{Stdout: []byte("tank	size	-	100\n")}, nil
			case a[0] == "zpool":
				return runner.Result{Stdout: []byte("tank\tsize\t-\t100\nnew\tsize\t-\t80\n")}, nil
			case strings.HasPrefix(cmd, datasetList):
				return runner.Result{Stdout: []byte("tank\ntank/x\n")}, nil
			case a[1] == "get":
				if stage == "permission" {
					return runner.Result{Exit: 1, Stderr: []byte("cannot open 'tank/x': permission denied\n")}, nil
				}
				var b strings.Builder
				for k := range strings.SplitSeq(a[7], ",") {
					fmt.Fprintf(&b, "tank\t%s\t-\t10\n", k)
				}
				return runner.Result{Stdout: []byte(b.String()), Exit: 1, Stderr: []byte("cannot open 'tank/x': dataset does not exist\n")}, nil
			}
			return runner.Result{}, fmt.Errorf("unexpected %q", a)
		})}
		i, err := c.CollectUI(t.Context())
		if stage == "permission" {
			if err == nil || !strings.Contains(err.Error(), "permission denied") {
				t.Errorf("expected permission failure: %v", err)
			}
			continue
		}
		if err != nil || len(i.Pools) != 1 || i.Pools[0].Name != "tank" || len(i.Datasets) != 1 || i.Datasets["tank"].Props["used"].Value != "10" {
			t.Errorf("%s: %v %v", stage, i, err)
		}
	}
}

func TestTextRetryBudget(t *testing.T) {
	keys := map[string]string{}
	names := map[string]bool{}
	for j := range 256 {
		n := fmt.Sprintf("tank/d%d", j)
		names[n] = true
		keys[n] = fmt.Sprintf("type,used,app:label%d", j%2)
	}
	var calls atomic.Int32
	c := Collector{Runner: runFunc(func(_ context.Context, a []string) (runner.Result, error) {
		if strings.HasPrefix(a[7], "app:") {
			calls.Add(1)
			return runner.Result{Stdout: bytes.Repeat([]byte("?\n"), len(a[8:]))}, nil
		}
		var b strings.Builder
		for _, n := range a[8:] {
			fmt.Fprintf(&b, "%s\ttype\t-\tfilesystem\n%s\tused\t-\t42\n", n, n)
		}
		return runner.Result{Stdout: []byte(b.String())}, nil
	})}
	r, err := c.splitProperties(t.Context(), targetCmd, names, keys, "")
	i := &model.Inventory{}
	r.warn(i)
	if err != nil || calls.Load() > 2+8 || len(i.Warnings) != 1 || !strings.Contains(i.Warnings[0], "256") || !strings.Contains(i.Warnings[0], "tank/d0") || len(i.Warnings[0]) > 130 {
		t.Fatalf("calls=%d warnings=%d: %v", calls.Load(), len(i.Warnings), err)
	}
	for n := range names {
		if !r.withheld[n] || r.props[n]["used"].Value != "42" {
			t.Fatalf("lost counters or trusted text: %s", n)
		}
	}
}

func TestTextCollection(t *testing.T) {
	for _, mode := range []string{"vanished", "budget", "surplus"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			var names []string
			for j := range 32 {
				names = append(names, fmt.Sprintf("tank/d%02d", j))
			}
			c := Collector{Runner: runFunc(func(_ context.Context, a []string) (runner.Result, error) {
				cmd := strings.Join(a, " ")
				if r, ok := baseStub(cmd); ok {
					if cmd == poolList {
						r.Stdout = append(r.Stdout, bytes.ReplaceAll(r.Stdout, []byte("tank"), []byte("gone"))...)
					}
					return r, nil
				}
				var b strings.Builder
				switch {
				case a[0] == "zpool" && a[4] == "name,property":
					fmt.Fprintf(&b, "%s\tsize\n%s\tcomment\n", a[6], a[6])
				case a[0] == "zpool" && a[5] == "size":
					b.WriteString("tank\tsize\t-\t100\ngone\tsize\t-\t80\n")
				case a[0] == "zpool":
					calls.Add(1)
					if mode == "budget" {
						b.WriteString("?\n")
					} else {
						b.WriteString("tank\tcomment\tlocal\tkeep\n")
						if mode != "vanished" {
							b.WriteString("gone\tcomment\tlocal\tok\n")
						}
					}
				case strings.HasPrefix(cmd, datasetList):
					b.WriteString(strings.Join(names, "\n") + "\n")
				case a[1] == "get":
					text := textProperty(strings.Split(a[7], ",")[0])
					if text {
						calls.Add(1)
					}
					for _, n := range a[8:] {
						if text && mode == "vanished" && n == "tank/d31" {
							return runner.Result{Stdout: []byte(b.String()), Exit: 1, Stderr: []byte("cannot open 'tank/d31': dataset does not exist\n")}, nil
						}
						if text && (mode == "budget" || mode == "surplus" && n == "tank/d00") {
							b.WriteString(strings.Repeat("?\n", 9))
						}
						for k := range strings.SplitSeq(a[7], ",") {
							fmt.Fprintf(&b, "%s\t%s\t-\t10\n", n, k)
						}
					}
				default:
					return runner.Result{}, fmt.Errorf("unexpected %q", a)
				}
				return runner.Result{Stdout: []byte(b.String())}, nil
			})}
			i, err := c.CollectUI(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if mode == "vanished" {
				if calls.Load() != 2 || len(i.Pools) != 1 || i.Pools[0].Props["comment"].Value != "keep" || len(i.Datasets) != 31 || i.Datasets["tank/d31"] != nil || i.Datasets["tank/d00"].Props["quantastor:name"].Value != "10" || strings.Contains(strings.Join(i.Warnings, " "), TextWarning) {
					t.Fatalf("calls=%d pools=%d datasets=%d warnings=%v", calls.Load(), len(i.Pools), len(i.Datasets), i.Warnings)
				}
				return
			}
			if calls.Load() != 10 || len(i.Datasets) != 32 {
				t.Fatalf("calls=%d datasets=%d", calls.Load(), len(i.Datasets))
			}
			if mode == "budget" {
				if !strings.Contains(strings.Join(i.Warnings, " "), TextWarning+" (2): gone, tank") {
					t.Fatal(i.Warnings)
				}
				return
			}
			// Four splits leave one unresolved pair. Every clean half must survive.
			for _, n := range names[2:] {
				if i.Datasets[n].Props["quantastor:name"].Value != "10" {
					t.Fatalf("missing text for %s", n)
				}
			}
		})
	}
}

func TestMissingDiagnosticOperand(t *testing.T) {
	for _, tc := range []struct{ name, cmd, stderr string }{
		{"unrelated", fullCmd, "cannot open 'tank/other': dataset does not exist\n"},
		{"empty", fullCmd, ""},
		{"target numbers require relist", targetCmd, "cannot open 'tank/home': dataset does not exist\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Collector{Runner: runFunc(func(context.Context, []string) (runner.Result, error) {
				return runner.Result{Exit: 1, Stderr: []byte(tc.stderr), Stdout: []byte("tank	type	-	filesystem\n")}, nil
			})}
			names := []string{"tank"}
			if tc.cmd == targetCmd {
				names = append(names, "tank/home")
			}
			if _, err := c.properties(t.Context(), tc.cmd, "type", names, false); !canFallback(t.Context(), err) {
				t.Fatalf("expected exit error, got %v", err)
			}
		})
	}
}

func TestTextRetryCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	c := Collector{textRetries: new(int), Runner: runFunc(func(_ context.Context, a []string) (runner.Result, error) {
		calls++
		cancel()
		return runner.Result{Stdout: []byte("tank/a\tapp:k\tlocal\tok\n")}, nil
	})}
	err := c.retryText(ctx, targetCmd, "app:k", []string{"tank/a", "tank/b"}, propertyMap{})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestDatasetPropsVanishedDuringTextRead(t *testing.T) {
	c := Collector{Runner: runFunc(func(_ context.Context, a []string) (runner.Result, error) {
		switch a[len(a)-2] {
		case "all":
			return runner.Result{Stdout: []byte("tank/home\ttype\ntank/home\tused\ntank/home\tmountpoint\n")}, nil
		case "type,used":
			return runner.Result{Stdout: []byte("tank/home	type	-	filesystem\ntank/home	used\t-\t12\n")}, nil
		case "mountpoint":
			return runner.Result{Exit: 1, Stderr: []byte("cannot open 'tank/home': dataset does not exist\n")}, nil
		default:
			return runner.Result{}, fmt.Errorf("unexpected command %q", a)
		}
	})}
	if _, _, err := c.DatasetProps(t.Context(), "tank/home"); !errors.Is(err, ErrDatasetChanged) {
		t.Fatalf("DatasetProps returned %v, want ErrDatasetChanged", err)
	}
}

func TestAmbiguousPropertyRows(t *testing.T) {
	const name = "tank/aa a"
	const sibling = "tank/z"
	const tsv = "Server notes:\nweb01\tcpu\thigh\t95%"
	const bad = "999999999999999"
	deleted := "Share"
	for key := range strings.SplitSeq(reportProps, ",") {
		v := "-"
		if key == "type" {
			v = "filesystem"
		} else if key == "used" {
			v = bad
		}
		deleted += "\n" + sibling + "\t" + key + "\t-\t" + v
	}
	for _, tc := range []struct {
		label, key, value, mode string
		clean                   bool
	}{
		{"pool user before features", "", "", "2.2.2", true},
		{"CORE features", "", "", "2.1.14", true},
		{"delegated userprop", "org.truenas:description", "Shares\nhost\tpath\tsize\tnote", "ui", true},
		{"report TSV", "quantastor:sharename", tsv, "report", true},
		{"UI TSV", "org.truenas:description", tsv, "ui", true},
		{"multiline tabs", "quantastor:name", "one\ttwo\n\nthree\ntank\tused\tnone\t4", "report", true},
		{"cross dataset used", "quantastor:sharename", "Share\n" + sibling + "\tused\t-\t" + bad, "report", false},
		{"mountpoint origin", "mountpoint", "/mnt/a\n" + name + "\torigin\t-\ttank@fake", "details", false},
		{"mountpoint volsize", "mountpoint", "/mnt/a\n" + name + "\tvolsize\t-\t" + bad, "details", false},
		{"unset user", "app:note", "note\n" + name + "\tquantastor:volname\tlocal\twrong", "details", false},
		{"deleted dataset block", "quantastor:name", deleted, "deleted", false},
		{"targeted report order", "", "", "report", false},
		{"targeted UI count", "", "", "ui", false},
		{"malformed pool", "", "", "pool", false},
		{"missing dataset", "", "", "missing", false},
		{"same dataset native", "org.truenas:description", "a\n" + name + "\tused\t-\t" + bad, "ui", false},
		{"earlier dataset", "quantastor:name", "share\n" + sibling + "\tused\t-\t" + bad, "reverse", false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if strings.HasPrefix(tc.mode, "2.") {
				raw, err := os.ReadFile("../../testdata/zpool/" + tc.mode + ".txt")
				if err != nil {
					t.Fatal(err)
				}
				raw = bytes.Replace(raw, []byte("tank\torg.rv:note"), []byte("tank\tapp:one\tlocal\tone\ntank\tapp:two\tlocal\ttwo\ntank\torg.rv:note"), 1)
				raw = append(raw, "tank\tunsupported@org.example:future\tlocal\tinactive\n"...)
				p, err := ParseProperties(raw, map[string]bool{"tank": true}, nil)
				if err != nil || p["tank"]["feature@async_destroy"].Value == "" || p["tank"]["unsupported@org.example:future"].Value != "inactive" || tc.mode == "2.2.2" && (len(p["tank"]) != 74 || p["tank"]["org.rv:note"].Value != "hello") {
					t.Fatalf("pool properties: %v %v", p, err)
				}
				return
			}
			c := Collector{Runner: runFunc(func(_ context.Context, a []string) (runner.Result, error) {
				cmd := strings.Join(a, " ")
				if r, ok := baseStub(cmd); ok {
					return r, nil
				}
				var b strings.Builder
				switch {
				case cmd == datasetList && tc.mode == "deleted":
					fmt.Fprintln(&b, name)
					fmt.Fprintln(&b, "elsewhere")
				case strings.HasPrefix(cmd, datasetList):
					fmt.Fprintln(&b, name)
					fmt.Fprintln(&b, sibling)
				case a[1] == "get":
					pos := 7
					if a[0] == "zpool" {
						pos = 5
					}
					keys := strings.Split(a[pos], ",")
					names := a[pos+1:]
					if a[0] == "zpool" {
						if tc.mode == "pool" && a[4] != "name,property" {
							return runner.Result{Stdout: []byte("tank\tguid\t-\t1\n")}, nil
						}
						names = []string{"tank"}
						keys = []string{"size"}
					} else if a[pos] == "all" {
						keys = []string{"type", "used", "mountpoint", "sharenfs", "checksum", "guid", "app:note"}
					}
					if tc.mode == "deleted" && a[5] == "-d" && slices.Contains(names, sibling) {
						return runner.Result{Exit: 1}, nil
					}
					if a[5] == "-t" && !slices.Equal(names, []string{name}) {
						return runner.Result{}, fmt.Errorf("unscoped fallback %q", a)
					}
					if tc.mode == "reverse" {
						names = slices.Clone(names)
						slices.Reverse(names)
					}
					if tc.key == "" && a[0] == "zfs" && tc.mode != "pool" && slices.Contains(keys, "used") {
						if tc.mode == "missing" {
							names = names[:1]
						} else if tc.mode == "ui" {
							keys = keys[:len(keys)-1]
						} else {
							keys[1], keys[2] = keys[2], keys[1]
						}
					}
					for _, ds := range names {
						for _, k := range keys {
							if a[4] == "name,property" {
								fmt.Fprintf(&b, "%s\t%s\n", ds, k)
								continue
							}
							v := map[string]string{"type": "filesystem", "used": "12", "size": "100", "guid": "44", "mountpoint": "/mnt", "quantastor:name": "safe"}[k]
							src := "-"
							if v == "" {
								v = "-"
							}
							if ds == name && k == tc.key {
								src, v = "local", tc.value
							}
							fmt.Fprintf(&b, "%s\t%s\t%s\t%s\n", ds, k, src, v)
						}
					}
				case strings.HasPrefix(cmd, "zfs list -Hp -t snapshot"):
				default:
					return runner.Result{}, fmt.Errorf("unexpected command %q", cmd)
				}
				return runner.Result{Stdout: []byte(b.String())}, nil
			})}
			if tc.mode == "details" {
				p, withheld, err := c.DatasetProps(t.Context(), name)
				if err != nil || !withheld || p["used"].Value != "12" || p["guid"].Value != "44" || p["origin"].Value != "" || p["volsize"].Value != "" || p["quantastor:volname"].Value != "" || p[tc.key].Value != "" {
					t.Fatalf("details: %v %v", p, err)
				}
				return
			}
			var i *model.Inventory
			var err error
			if tc.mode == "ui" || tc.mode == "pool" {
				i, err = c.CollectUI(t.Context())
			} else {
				i, err = c.CollectReport(t.Context(), "", false)
			}
			if tc.key == "" {
				cmd := "zfs get"
				if tc.mode == "pool" {
					cmd = "zpool get"
				}
				if err == nil || !strings.Contains(err.Error(), cmd) {
					t.Fatalf("bad native query: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if d := i.Datasets[sibling]; tc.mode == "deleted" {
				if d != nil {
					t.Fatalf("deleted dataset published: %v", d)
				}
			} else if d == nil || d.Props["used"].Value != "12" || d.Props["quantastor:name"].Value != "safe" {
				t.Fatalf("sibling changed: %v", d)
			}
			d := i.Datasets[name]
			if d == nil || d.Props["used"].Value != "12" || tc.clean && d.Props[tc.key].Value != tc.value || !tc.clean && d.Props[tc.key].Value != "" || (len(i.Warnings) == 0) != tc.clean {
				t.Fatalf("dataset: %v warnings: %v", d, i.Warnings)
			}
		})
	}
}

func TestSnapshotGraph(t *testing.T) {
	const note = "first\tlocal\nsecond\tline\n" +
		"tank/a\tbad prop\tlocal\t2\ntank/a\tused\tinherited from other\t3"
	props, err := ParseProperties([]byte("tank/a\torigin\t-\ttank@base\n"+
		"tank/a\tused\t-\t-\r\n"+
		"tank/a\tquantastor:name\tinherited from tank\tpool\n"+
		"tank/a\torg.truenas:description\tinherited from tank\t"+note+"\r\n"), map[string]bool{"tank/a": true}, []string{"origin", "used", "quantastor:name", "org.truenas:description"})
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

func TestZDBOverflow(t *testing.T) {
	// One large record and one embedded BP. Only ASIZE is out of range.
	capture := func(allocated, embedded, physical int) []byte {
		var b strings.Builder
		fmt.Fprintf(&b, "bp count: 2\nbp logical: 16777728\nbp physical: %d\nbp allocated: %d\n", physical, allocated)
		fmt.Fprintf(&b, "additional, non-pointer bps of type 0: %d\n%s\n", embedded, runner.BlockHeading)
		for _, name := range []string{"L0 Total", "Total"} {
			fmt.Fprintf(&b, "2 16777728 %d %d 0 1.00 100.00 %s\n", physical, allocated, name)
		}
		b.WriteString("Block Size Histogram\n")
		for size := 512; size < 16<<20; size *= 2 {
			fmt.Fprintf(&b, "%d 0 0 0 0 0 0 0 0 0\n", size)
		}
		b.WriteString("16777216 1 16777216 16777216 1 16777216 16777216 0 0 0\n")
		return []byte(b.String())
	}
	if z, err := ParseZDB(capture(32<<20, 1, 16<<20)); err != nil || z.AllocationWarning() == "" {
		t.Fatal("expected a warning for the missing ASIZE bin", err)
	}
	for name, data := range map[string][]byte{
		"undersized deficit":  capture(32<<20-512, 1, 16<<20),
		"physical mismatch":   capture(32<<20, 1, 16<<20+512),
		"embedded undercount": capture(32<<20, 0, 16<<20),
	} {
		if _, err := ParseZDB(data); err == nil {
			t.Error("accepted", name)
		}
	}
}

func TestBlockCapture(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	raw, err := os.ReadFile("../../testdata/zdb/2.2.2.txt")
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{"zdb", "-U", "/data/cache", "-P", "-Lbbbs", "lab pool"}
	cut, _, _ := bytes.Cut(raw, []byte("\n262144\t"))
	for _, bad := range [][]byte{cut, bytes.Replace(raw, []byte("160\t167772160"), []byte("159\t167772160"), 1)} {
		if _, err := ParseZDB(bad); err == nil || !strings.Contains(err.Error(), "incomplete") {
			t.Errorf("accepted incomplete histogram: %v", err)
		}
		c := Capture{End: time.Now(), Argv: argv, Stdout: bad}
		if err := c.Save("42"); err == nil {
			t.Error("cached incomplete histogram")
		}
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin")
	script := "#!/bin/sh\ncat ../../testdata/zdb/2.2.2.txt\necho PRIVATE_tail\necho PRIVATE_diagnostic >&2\nprintf '\\r1.23T completed (1234MB/s) estimated time remaining: 0hr 00min 01sec        \\r' >&2\n"
	if err := os.WriteFile(filepath.Join(dir, "zdb"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	store := t.TempDir()
	r, err := runner.NewRecord(store, runner.Local{}, false)
	if err != nil {
		t.Fatal(err)
	}
	var progress runner.BlockProgress
	res, err := r.Run(runner.WithBlockProgress(t.Context(), &progress), argv)
	if !strings.Contains(progress.Status(), "1.23T done") {
		t.Error("missing live zdb progress")
	}
	if err = errors.Join(err, r.Close()); err != nil || res.Exit != 0 {
		t.Fatal(err, res.Exit)
	}
	if bytes.Contains(res.Stdout, []byte("PRIVATE_")) || len(res.Stderr) != 0 {
		t.Fatal("retained raw zdb diagnostics")
	}
	if _, err := ParseZDB(res.Stdout); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"zfs":   "echo 1",
		"zpool": `case $1 in get) echo 12;; list) printf 'NAME SIZE ALLOC HEALTH\nlab pool 80 40 ONLINE\n  disk 80 40 ONLINE\n';; esac`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	live, err := (Collector{Runner: runner.Local{}}).RunMetadata(t.Context(), MetadataPlan{Argv: argv}, "")
	if err != nil || !bytes.Equal(live.Stdout, res.Stdout) {
		t.Fatal("unrecorded metadata did not return the filtered table", err)
	}
	if live.Start.IsZero() || live.Duration <= 0 || live.End.Sub(live.Start) != live.Duration {
		t.Fatal("missing or inconsistent traversal times")
	}
	entries, err := os.ReadDir(store)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(store, e.Name()))
		if err != nil || bytes.Contains(data, []byte("PRIVATE_")) || bytes.Contains(data, []byte("1.23T")) {
			t.Errorf("unsafe zdb recording %s: %v", e.Name(), err)
		}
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
	raw, err := os.ReadFile("../../testdata/zdb/2.1.14.txt")
	if err != nil {
		t.Fatal(err)
	}
	c := Capture{Argv: []string{"zdb", "-U", "/data/cache", "-P", "-Lbbbs", "tank"}, Host: "lab", MaxCopies: 3, End: time.Unix(1, 0), Stdout: raw}
	if err := c.Save("42"); err != nil {
		t.Fatal(err)
	}
	if got, err := LatestCapture("42", ""); err != nil || got != nil {
		t.Fatal("remote capture leaked into local results", err)
	}
	bad := filepath.Join(base, "ncdu-zfs", "42", "zdb-v2-blocks-z.json")
	if err := os.WriteFile(bad, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := LatestCapture("42", "lab")
	if err != nil || got == nil || got.MaxCopies != 3 || len(got.Stdout) == 0 {
		t.Fatal(got, err)
	}
	if err := os.Truncate(bad, 4<<20+1); err != nil {
		t.Fatal(err)
	}
	if _, err := LatestCapture("42", "lab"); err == nil {
		t.Error("read oversized cache header")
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
	data = bytes.Replace(data, []byte("Blocks\tLSIZE"), []byte("Log class: 512 used: inf%\r\nBlocks\tLSIZE"), 1)
	if z, err := ParseZDB(data); err != nil || z.Metadata == nil || z.Metadata.ASize != 37130240 || z.Classes["Log"].Allocated != 512 {
		t.Error("progress damaged table", err)
	}
	data = append(data, "PRIVATE_tail\r\n"...)
	c := Capture{Argv: []string{"zdb", "-U", "/data/cache", "-P", "-Lbbbs", "tank"}, End: time.Now(), Stdout: data}
	if err := c.Save("42"); err != nil {
		t.Fatal(err)
	}
	got, err := LatestCapture("42", "")
	if err != nil || got == nil || bytes.Contains(got.Stdout, []byte("PRIVATE_")) || bytes.Contains(got.Stdout, []byte("sudo:")) {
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

type runFunc func(context.Context, []string) (runner.Result, error)

func (f runFunc) Run(ctx context.Context, a []string) (runner.Result, error) { return f(ctx, a) }

func baseStub(cmd string) (runner.Result, bool) {
	ok := func(s string) (runner.Result, bool) { return runner.Result{Stdout: []byte(s)}, true }
	switch {
	case strings.HasPrefix(cmd, "zpool list -Hp"):
		return ok("tank\x09100\x0950\x0950\x09-\x09-\x090\x0950\x091.00\x09ONLINE\x091\n")
	case cmd == "zpool list -vp":
		return ok("NAME SIZE ALLOC FREE CKPOINT EXPANDSZ FRAG CAP DEDUP HEALTH ALTROOT\ntank 100 50 50 - - 0 50 1.00 ONLINE -\n")
	case cmd == "zfs version":
		return ok("zfs-2.2.2\n")
	case strings.HasPrefix(cmd, "cat "):
		return ok("size 4 100\n")
	}
	return runner.Result{}, false
}

func TestSnapshotRecheck(t *testing.T) {
	listed := map[*model.Dataset][]*model.Snapshot{
		{Name: "tank/d"}: {
			{Bookmark: model.Bookmark{Name: "tank/d@old", GUID: "1", CreateTXG: new(int64(9))}},
			{Bookmark: model.Bookmark{Name: "tank/d@keep", GUID: "2", CreateTXG: new(int64(10))}},
		},
		{Name: "tank/empty"}: nil,
	}
	ids := map[string]DatasetID{"tank/d": {"filesystem", "5", "-"}, "tank/empty": {"filesystem", "6", "-"}}
	const keep = "tank/d@keep\t2\t10\n"
	for _, tc := range []struct {
		rows string
		want error
	}{
		{keep + "tank/d@auto\t3\t11\n", nil}, // create and prune
		{keep, nil},
		{keep + "tank/d@old\t1\t11\n", ErrDatasetChanged},
		{keep + "tank/d@new\t3\t10\n", ErrDatasetChanged},
		{keep + "tank/empty@new\t4\t12\n", ErrDatasetChanged},
		{"tank/d@auto\t3\t11\n", ErrDatasetChanged},
		{"", ErrDatasetChanged},
	} {
		c := Collector{Runner: runFunc(func(_ context.Context, a []string) (runner.Result, error) {
			if a[3] == "-d" {
				return runner.Result{Stdout: []byte("tank/d\tfilesystem\t5\t-\ntank/empty\tfilesystem\t6\t-\n")}, nil
			}
			return runner.Result{Stdout: []byte(tc.rows)}, nil
		})}
		if err := c.CheckSnapshotIdentities(t.Context(), ids, listed); !errors.Is(err, tc.want) {
			t.Errorf("recheck %q: got %v, want %v", tc.rows, err, tc.want)
		}
	}
}

func TestSnapshotRecheckAfterPromotion(t *testing.T) {
	// S and its clone T were swapped only during the listing. Both
	// surrounding identity reads saw T with origin S@x. Promoting T
	// then transfers s1 and x unchanged, but not s3.
	listed := map[*model.Dataset][]*model.Snapshot{
		{Name: "tank/T"}: {
			{Bookmark: model.Bookmark{Name: "tank/T@s1", GUID: "1", CreateTXG: new(int64(10))}},
			{Bookmark: model.Bookmark{Name: "tank/T@x", GUID: "2", CreateTXG: new(int64(11))}},
			{Bookmark: model.Bookmark{Name: "tank/T@s3", GUID: "3", CreateTXG: new(int64(12))}},
		},
	}
	initial := DatasetID{Type: "filesystem", GUID: "5", Origin: "tank/S@x"}
	before := map[string]DatasetID{"tank/T": initial}
	for _, tc := range []struct {
		name   string
		after  DatasetID
		during bool
		want   error
	}{
		{"churn", initial, false, nil},
		{"promote after identity", DatasetID{"filesystem", "5", "-"}, false, ErrDatasetChanged},
		{"promote during recheck", DatasetID{"filesystem", "5", "-"}, true, ErrDatasetChanged},
		{"GUID", DatasetID{"filesystem", "6", "tank/S@x"}, false, ErrDatasetChanged},
		{"origin rename", DatasetID{"filesystem", "5", "tank/S@y"}, false, ErrDatasetChanged},
		{"type", DatasetID{"volume", "5", "tank/S@x"}, false, ErrDatasetChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := tc.after
			if tc.during {
				current = initial
			}
			c := Collector{Runner: runFunc(func(_ context.Context, a []string) (runner.Result, error) {
				if a[3] == "-d" {
					return runner.Result{Stdout: fmt.Appendf(nil, "tank/T\t%s\t%s\t%s\n", current.Type, current.GUID, current.Origin)}, nil
				}
				// A promotion here must be visible to a later identity read.
				if a[4] != "snapshot" {
					t.Fatalf("unexpected recheck: %v", a)
				}
				current = tc.after
				return runner.Result{Stdout: []byte("tank/T@s1\t1\t10\ntank/T@x\t2\t11\ntank/T@t1\t4\t14\n")}, nil
			})}
			if err := c.CheckSnapshotIdentities(t.Context(), before, listed); !errors.Is(err, tc.want) {
				t.Fatalf("recheck: got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestSnapshotRecheckBatches(t *testing.T) {
	listed := make(map[*model.Dataset][]*model.Snapshot)
	for n := range 100 {
		listed[&model.Dataset{Name: fmt.Sprintf("tank/%s%d", strings.Repeat("x", 200), n)}] = nil
	}
	remaining := len(listed)
	c := Collector{Runner: runFunc(func(_ context.Context, a []string) (runner.Result, error) {
		if len(strings.Join(a[9:], " ")) > maxBatchArgBytes {
			t.Error("oversized snapshot check")
		}
		if remaining -= len(a[9:]); remaining > 0 {
			return runner.Result{}, nil
		}
		return runner.Result{Exit: 1, Stderr: []byte("cannot open '" + a[9] + "': dataset does not exist\n")}, nil
	})}
	if err := c.CheckSnapshotIdentities(t.Context(), nil, listed); remaining != 0 || !errors.Is(err, ErrDatasetChanged) {
		t.Errorf("missing dataset: %v", err)
	}
}

func TestRunBoundedCapAndCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cur, peak atomic.Int32
		gate := make(chan struct{})
		tasks := make([]func(context.Context) error, 8)
		for i := range tasks {
			tasks[i] = func(ctx context.Context) error {
				n := cur.Add(1)
				defer cur.Add(-1)
				for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
				}
				<-gate
				return nil
			}
		}
		done := make(chan error, 1)
		go func() { done <- RunBounded(t.Context(), tasks) }()
		synctest.Wait()
		if cur.Load() != 3 {
			close(gate)
			t.Fatalf("cap violated: active=%d want 3", cur.Load())
		}
		close(gate)
		if err := <-done; err != nil || peak.Load() > 3 {
			t.Fatalf("cap violated: peak=%d err=%v", peak.Load(), err)
		}
	})
	// Equal-rank tie-break: task 1 fails before task 0, so lower-index task 0 wins.
	early, late := &exitError{argv: []string{"b"}, exit: 1}, &exitError{argv: []string{"a"}, exit: 1}
	started := make(chan struct{})
	if err := RunBounded(t.Context(), []func(context.Context) error{
		func(ctx context.Context) error { close(started); <-ctx.Done(); return late },
		func(ctx context.Context) error { <-started; return early },
	}); !errors.Is(err, late) {
		t.Fatalf("expected lowest-index error, got: %v", err)
	}
	// Live recording and replay give the exact same message for simultaneous exit-1 and user-cancel ties.
	for _, userCancel := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), fmt.Sprintf("tie-%v", userCancel))
		ctx, cancel := context.WithCancel(t.Context())
		var in atomic.Int32
		lateDone := make(chan struct{})
		rec, err := runner.NewRecord(dir, runFunc(func(c context.Context, a []string) (runner.Result, error) {
			ds := a[len(a)-1]
			if userCancel {
				if in.Add(1) == 3 {
					cancel()
				}
				<-c.Done()
				switch ds {
				case "tank/c":
					close(lateDone)
				case "tank/a":
					<-lateDone
				}
				return runner.Result{Exit: -1}, c.Err()
			}
			switch ds {
			case "tank/b":
				defer close(lateDone)
				return runner.Result{Exit: 1, Stderr: []byte("two")}, nil
			case "tank/a":
				<-lateDone
				return runner.Result{Exit: 1, Stderr: []byte("one")}, nil
			}
			<-c.Done()
			return runner.Result{Exit: -1}, c.Err()
		}), false)
		if err != nil {
			t.Fatal(err)
		}
		makeTasks := func(c Collector) []func(context.Context) error {
			names := []string{"tank/a", "tank/b", "tank/c", "tank/d"}
			tasks := make([]func(context.Context) error, len(names))
			for i, name := range names {
				tasks[i] = func(pctx context.Context) error {
					_, err := c.DatasetIdentities(pctx, name)
					return err
				}
			}
			return tasks
		}
		liveErr := (Collector{Runner: rec}).runTasks(ctx, makeTasks(Collector{Runner: rec}))
		cancel()
		if liveErr == nil || !strings.Contains(liveErr.Error(), "tank/a") {
			t.Fatalf("userCancel=%v live tie-break: %v", userCancel, liveErr)
		}
		rp, err := runner.NewReplay(dir, false)
		if err != nil {
			t.Fatal(err)
		}
		repErr := (Collector{Runner: rp}).runTasks(t.Context(), makeTasks(Collector{Runner: rp}))
		rp.Close()
		if repErr == nil || repErr.Error() != liveErr.Error() || errors.Is(repErr, runner.ErrNotRecorded) {
			t.Fatalf("userCancel=%v replay=%v want=%v", userCancel, repErr, liveErr)
		}
	}
	// Fatal ErrRecord/ErrTransport must never be masked by a concurrent exitError.
	for _, fatalErr := range []error{runner.ErrRecord, fmt.Errorf("%w: reset", runner.ErrTransport)} {
		ready := make(chan struct{})
		if got := RunBounded(t.Context(), []func(context.Context) error{
			func(ctx context.Context) error { <-ready; return &exitError{argv: []string{"x"}, exit: 1} },
			func(ctx context.Context) error { close(ready); <-ctx.Done(); return fatalErr },
		}); !errors.Is(got, fatalErr) {
			t.Fatalf("fatal %v masked: %v", fatalErr, got)
		}
	}
	// Verify shared error rank order: fatal > material > ErrNotRecorded > Canceled.
	ranks := []int{
		ErrorRank(runner.ErrRecord),
		ErrorRank(fmt.Errorf("%w: reset", runner.ErrTransport)),
		ErrorRank(context.DeadlineExceeded),
		ErrorRank(&exitError{argv: []string{"x"}, exit: 1}),
		ErrorRank(runner.ErrNotRecorded),
		ErrorRank(fmt.Errorf("%w: %w", runner.ErrTransport, context.Canceled)),
		ErrorRank(context.Canceled),
	}
	if !(ranks[0] == ranks[1] && ranks[1] > ranks[2] && ranks[2] > ranks[3] && ranks[3] > ranks[4] && ranks[4] > ranks[5] && ranks[5] == ranks[6] && ranks[6] > 0) {
		t.Fatalf("unexpected ErrorRank order: %v", ranks)
	}
	// Recorded SSH sibling cancel + unstarted 4th chunk replays deterministically.
	recDir := filepath.Join(t.TempDir(), "rec")
	rec, err := runner.NewRecord(recDir, runFunc(func(ctx context.Context, a []string) (runner.Result, error) {
		cmd := strings.Join(a, " ")
		if r, ok := baseStub(cmd); ok {
			return r, nil
		}
		switch {
		case strings.HasPrefix(cmd, datasetList2):
			var b strings.Builder
			b.WriteString("tank\n")
			for i := range 260 {
				fmt.Fprintf(&b, "tank/%s_%03d\n", strings.Repeat("a", 180), i)
			}
			return runner.Result{Stdout: []byte(b.String())}, nil
		case cmd == datasetList:
			return runner.Result{Stdout: []byte("tank\n")}, nil
		case strings.HasPrefix(cmd, targetCmd), strings.HasPrefix(cmd, fullCmd):
			if len(a) == 9 && a[8] == "tank" {
				var b strings.Builder
				for k := range strings.SplitSeq(a[7], ",") {
					fmt.Fprintf(&b, "tank\t%s\t-\t-\n", k)
				}
				return runner.Result{Stdout: []byte(b.String())}, nil
			}
			if strings.Contains(cmd, "_000") {
				return runner.Result{Exit: 1, Stderr: []byte("dataset does not exist")}, nil
			}
			<-ctx.Done()
			return runner.Result{Exit: -1}, fmt.Errorf("%w: %w", runner.ErrTransport, ctx.Err())
		case strings.HasPrefix(cmd, "zfs list -Hp -t snapshot"):
			return runner.Result{}, nil
		}
		return runner.Result{}, fmt.Errorf("unexpected %q", cmd)
	}), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (Collector{Runner: rec}).CollectReport(t.Context(), "", false); err != nil {
		t.Fatalf("live recorded fallback: %v", err)
	}
	for range 20 {
		rp, err := runner.NewReplay(recDir, false)
		if err != nil {
			t.Fatal(err)
		}
		_, err = (Collector{Runner: rp}).CollectReport(t.Context(), "", false)
		rp.Close()
		if err != nil {
			t.Fatalf("replay diverged: %v", err)
		}
	}
	// Scoped discovery propagates I/O error, timeout and malformed output; keeps pool-only.
	for _, tc := range []struct {
		mode    string
		wantErr bool
	}{{"ioerr", true}, {"timeout", true}, {"bad", true}, {"poolonly", false}} {
		_, err := (Collector{Runner: runFunc(func(_ context.Context, a []string) (runner.Result, error) {
			cmd := strings.Join(a, " ")
			if r, ok := baseStub(cmd); ok {
				return r, nil
			}
			if cmd == datasetList2+" tank" {
				switch tc.mode {
				case "timeout":
					return runner.Result{Exit: -1}, context.DeadlineExceeded
				case "bad":
					return runner.Result{Stdout: []byte("tank\x09bad\n")}, nil
				}
				return runner.Result{Exit: 1, Stderr: []byte("I/O error")}, nil
			}
			if cmd == datasetList && tc.mode == "poolonly" {
				return runner.Result{}, nil
			}
			return runner.Result{Exit: 1, Stderr: []byte("I/O error")}, nil
		})}).CollectReport(t.Context(), "tank", false)
		if (err != nil) != tc.wantErr {
			t.Fatalf("scope %s: err=%v wantErr=%v", tc.mode, err, tc.wantErr)
		}
	}
}

func TestCollectTopSnapshotsPrunesAndKeepsUnknowns(t *testing.T) {
	snaps, ds := map[string]string{}, map[string]*model.Dataset{}
	var probed atomic.Int32
	ds["tank/u_unk"] = &model.Dataset{Name: "tank/u_unk", Props: model.Properties{"usedbysnapshots": {Value: "-"}}}
	snaps["tank/u_unk"] = "tank/u_unk@s1\x099999\n"
	for i := range 23 {
		name := fmt.Sprintf("tank/m%02d", i)
		props := model.Properties{"usedbysnapshots": {Value: "5000"}}
		if i == 0 {
			props["origin"] = model.Property{Value: "tank/u_unk@s1"}
		} else if i == 1 {
			props["userrefs"] = model.Property{Value: "2"}
		}
		ds[name] = &model.Dataset{Name: name, Props: props}
		snaps[name] = name + "@s1\x091000\n"
	}
	// Wave 2 tie at cutoff=1000 beats tank/m08@s1 lexicographically; z00..z07 prune.
	ds["tank/a_tie"] = &model.Dataset{Name: "tank/a_tie", Props: model.Properties{"usedbysnapshots": {Value: "1000"}}}
	snaps["tank/a_tie"] = "tank/a_tie@s1\x091000\n"
	for i := range 8 {
		name := fmt.Sprintf("tank/z%02d", i)
		ds[name] = &model.Dataset{Name: name, Props: model.Properties{"usedbysnapshots": {Value: "500"}}}
		snaps[name] = name + "@s1\x09500\n"
	}
	got, err := (Collector{Runner: runFunc(func(_ context.Context, a []string) (runner.Result, error) {
		var out strings.Builder
		for _, name := range a[8:] {
			probed.Add(1)
			out.WriteString(snaps[name])
		}
		return runner.Result{Stdout: []byte(out.String())}, nil
	})}).collectTopSnapshots(t.Context(), ds, "")
	if err != nil || int(probed.Load()) >= len(ds) {
		t.Fatalf("probed %d/%d, err=%v", probed.Load(), len(ds), err)
	}
	top10 := func(in []*model.Snapshot) []string {
		s := slices.Clone(in)
		slices.SortFunc(s, func(a, b *model.Snapshot) int {
			av, bv := int64(-1), int64(-1)
			if a.Used != nil {
				av = *a.Used
			}
			if b.Used != nil {
				bv = *b.Used
			}
			return cmp.Or(cmp.Compare(bv, av), strings.Compare(a.Name, b.Name))
		})
		out := make([]string, min(10, len(s)))
		for i := range out {
			out[i] = s[i].Name
		}
		return out
	}
	var full []*model.Snapshot
	for _, raw := range snaps {
		s, err := parseSnapUnique([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		full = append(full, s...)
	}
	if !slices.Equal(top10(got), top10(full)) {
		t.Fatalf("top10 mismatch: got=%v full=%v", top10(got), top10(full))
	}
}

func TestFastParsersEdgeCases(t *testing.T) {
	for _, s := range []string{"", "-", "-1", "9223372036854775808", "12a", " 5"} {
		if _, ok := model.ParseNumber(s); ok {
			t.Errorf("ParseNumber accepted %q", s)
		}
		if _, ok := model.ParseNumberBytes([]byte(s)); ok {
			t.Errorf("ParseNumberBytes accepted %q", s)
		}
	}
	for s, want := range map[string]int64{
		"0": 0, "-0": 0, "-00": 0, "-000000000000000000": 0, "+7": 7,
		"9223372036854775807": 9223372036854775807, "00000000000000000042": 42,
	} {
		if n, ok := model.ParseNumber(s); !ok || n != want {
			t.Errorf("ParseNumber(%q)=%d,%v want %d", s, n, ok, want)
		}
		if n, ok := model.ParseNumberBytes([]byte(s)); !ok || n != want {
			t.Errorf("ParseNumberBytes(%q)=%d,%v want %d", s, n, ok, want)
		}
	}
	for _, s := range []string{"1.00", "1.25x", "0.00x", "2.123456x", "1.123456789", "1e2"} {
		a, ok := model.ParseRatioBytes([]byte(s))
		b := model.Ratio(s)
		if !ok || b == nil || a != *b {
			t.Errorf("ParseRatioBytes(%q)=%v,%v want %v", s, a, ok, b)
		}
	}
	for _, bad := range []string{"", "-", "NaN", "Inf", "-1.0"} {
		if _, ok := model.ParseRatioBytes([]byte(bad)); ok {
			t.Errorf("ParseRatioBytes accepted %q", bad)
		}
	}
	for k, want := range map[string]bool{
		"used": true, "feature@a:B_1-2.3": true, "unsupported@foo": true, "app:tag": true, ":": true,
		"": false, "Feature@a": false, "feature@": false, "bad prop": false, "Bad": false, "A:b": false,
	} {
		if got := validPropertyNameBytes([]byte(k)); got != want {
			t.Errorf("validPropertyNameBytes(%q)=%v want %v", k, got, want)
		}
	}
	// Duplicate keys are ambiguous, including user keys.
	raw := "tank\x09app:k\x09local\x09" + strings.Repeat("a", 40) + "\ntank\x09app:k\x09local\x09short\n"
	p, err := ParseProperties([]byte(raw), map[string]bool{"tank": true}, []string{"app:k", "app:k"})
	if err == nil || p != nil {
		t.Fatalf("accepted duplicate property: %+v %v", p, err)
	}
	// Error paths return nil slices/maps rather than unnamed partial rows.
	if got, err := ParseSnapshots([]byte("tank@a\x091\x091\x091\x091\x091\x091\x091\x091.00\x090\x09-\x09off\nbad\n")); err == nil || got != nil {
		t.Fatalf("ParseSnapshots partial on error: %v %v", got, err)
	}
	if got, err := parseNames([]byte("tank\nbad\x09line\n")); err == nil || got != nil {
		t.Fatalf("parseNames partial on error: %v %v", got, err)
	}
}
