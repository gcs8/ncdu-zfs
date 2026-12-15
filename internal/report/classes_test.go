package report

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

func TestSpecialHintNormalOnly(t *testing.T) {
	if got := Units("iec").SpecialHint(map[string]model.ClassSpace{"normal": {}}); got != "Special allocation (zpool): no special class" {
		t.Fatal(got)
	}
}

func TestPoolUserProperties(t *testing.T) {
	p := &model.Pool{Name: "tank", Props: model.Properties{
		"app:tag":                            {Value: "blue", Source: "local"},
		"app:other":                          {Value: "-", Source: "default"},
		"feature@org.zfsonlinux:large_dnode": {Value: "enabled", Source: "local"},
		"ashift":                             {Value: "12", Source: "local"},
	}}
	if got := p.UserProperties(); len(got) != 1 || got["app:tag"] != p.Props["app:tag"] {
		t.Errorf("UserProperties: %v", got)
	}
	var out strings.Builder
	if err := Report(&out, &model.Inventory{Pools: []*model.Pool{p}}, "", "", true); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Pools []struct {
			UserProperties map[string]string `json:"user_properties"`
		} `json:"pools"`
	}
	if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Pools) != 1 || !maps.Equal(doc.Pools[0].UserProperties, map[string]string{"app:tag": "blue"}) {
		t.Errorf("report pools: %+v", doc.Pools)
	}
}

func TestAuxiliaryClasses(t *testing.T) {
	// OpenZFS 2.2.2 lab, zpool list -vp. L2ARC usage is not pool allocation.
	const listing = `NAME                                               SIZE       ALLOC         FREE  CKPOINT  EXPANDSZ   FRAG    CAP  DEDUP    HEALTH  ALTROOT
lab pool                                     1006632960    10733568    995899392        -         -      0      1   1.00    ONLINE  -
  /var/lib/ncdu-zfs-lab/space.img           1073741824  10733568  995899392        -         -      0      1      -    ONLINE
cache                                           -      -      -        -         -      -      -      -         -
  /var/lib/ncdu-zfs-lab/issue11-cache.img   268435456  20480  263695872        -         -      0      0      -    ONLINE
spare                                           -      -      -        -         -      -      -      -         -
  /var/lib/ncdu-zfs-lab/issue11-spare.img   1073741824      -      -        -         -      -      -      -     AVAIL
`
	for _, input := range []string{listing, strings.NewReplacer("HEALTH", "STATE", "\nspare ", "\nspares ").Replace(listing)} {
		p := &model.Pool{Name: "lab pool"}
		inv := &model.Inventory{Pools: []*model.Pool{p}}
		trees, err := zfs.ParseVdevs([]byte(input), inv.Pools)
		if err != nil {
			t.Error(err)
			continue
		}
		p.Vdevs = trees[p.Name]
		if len(p.Vdevs) != 3 || p.Vdevs[1].Health != "ONLINE" || p.Vdevs[2].Health != "AVAIL" {
			t.Fatal(p.Vdevs)
		}
		p.Vdevs = append(p.Vdevs, &model.Vdev{Class: "special"})
		classes := model.ClassSpaceByName(p.Vdevs)
		if len(classes) != 2 || classes["normal"].Allocated == nil || *classes["normal"].Allocated != 10733568 {
			t.Errorf("unexpected allocations: %v", classes)
		}
		var out strings.Builder
		if err := Report(&out, inv, "", "", false); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"cache: 1 (ONLINE)", "spare: 1 (AVAIL)", "special: ? allocated"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("missing %q in %s", want, out.String())
			}
		}
	}
}

func TestDuration(t *testing.T) {
	for input, want := range map[string]string{
		"0s": "0.0s", "1.75s": "1.8s",
		"9.949s": "9.9s", "9.95s": "10.0s", "10s": "10s",
		"41.5s": "42s", "59.49s": "59s", "59.5s": "1m0s", "1m": "1m0s",
		"32m27.8s": "32m28s", "1h13m54.868458063s": "1h13m55s",
	} {
		d, err := time.ParseDuration(input)
		if err != nil {
			t.Fatal(err)
		}
		if got := Duration(d); got != want {
			t.Errorf("Duration(%s) = %s, want %s", input, got, want)
		}
	}
	var out strings.Builder
	r := MetadataReport{Duration: 1763188229}
	if err := r.Write(&out, false); err != nil || !strings.Contains(out.String(), "Traversal duration: 1.8s\n") {
		t.Fatal(out.String(), err)
	}
}

func TestPlacementSummary(t *testing.T) {
	v := &zfs.Placement{Pool: "tank", SpecialIDs: []uint64{1}, Created: 7}
	v.Bytes = new(block.Split)
	add := func(name string, n, s int64) {
		b := &block.Split{Total: n + s, Normal: n, Before: n, Special: s}
		if err := v.Bytes.AddSample(*b, 1, 1); err != nil {
			t.Fatal(err)
		}
		v.Datasets = append(v.Datasets, zfs.DatasetPlacement{Name: name, PlacementTotal: zfs.PlacementTotal{Bytes: b}})
	}
	add("tank/new", 0, 4096)
	add("tank/"+strings.Repeat("文件夹/", 20)+"old files", 1<<30, 1024)
	for i := range 26 {
		add(fmt.Sprintf("tank/small%02d", i), 1<<20, 0)
	}
	r := PlacementWithTraversal(v, nil)
	summary := func() string { return strings.Join(r.Table("iec", 100, PlacementOptions{}).Lines, "\n") }
	text := summary()
	if !strings.Contains(text, "small23") || strings.Contains(text, "small24") || strings.Contains(text, "SINCE") ||
		!strings.Contains(text, "2 datasets under 100 MiB on normal vdevs: 2.00 MiB") ||
		!strings.Contains(text, "1 dataset entirely on special") {
		t.Fatal(text)
	}
	for i := range 25 {
		add(fmt.Sprintf("tank/big%02d", i), 100<<20, 0)
	}
	v.Bytes.Since = 1024
	v.Bytes.Before -= 1024
	v.Datasets[1].Bytes.Since = 1024
	v.Datasets[1].Bytes.Before -= 1024
	text = summary()
	for _, want := range []string{"SINCE", "Possible spill", "big24", "26 datasets under", "…", "/old files"} {
		if !strings.Contains(text, want) {
			t.Fatal(text)
		}
	}
	for line := range strings.Lines(text) {
		if ansi.StringWidth(strings.TrimSuffix(line, "\n")) > 100 {
			t.Fatal(line)
		}
	}
	if strings.Index(text, "old files") > strings.Index(text, "big00") || strings.Contains(text, "small00") {
		t.Fatal(text)
	}
}

func TestPlacementJSON(t *testing.T) {
	data, err := os.ReadFile("../../testdata/special/placement-17121281554006295340.json")
	if err != nil {
		t.Fatal(err)
	}
	var v zfs.Placement
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	r := PlacementWithTraversal(&v, nil)
	for _, opt := range []PlacementOptions{{}, {All: true}, {Detail: true}} {
		var out bytes.Buffer
		if err := r.Write(&out, false, opt); err != nil {
			t.Fatal(err)
		}
		text := out.String()
		if strings.Contains(text, "tank/projects") != (opt.All || opt.Detail) ||
			strings.Contains(text, "file_indirect 300/512") != opt.Detail ||
			strings.Contains(text, "(0 B before, 0 B since)") || strings.Contains(text, "directories 3/3") {
			t.Fatal(text)
		}
		out.Reset()
		if err := r.Write(&out, true, opt); err != nil {
			t.Fatal(err)
		}
		// Digest of the pre-summary encoder on the bundled synthetic result.
		if got := fmt.Sprintf("%x", sha256.Sum256(out.Bytes())); got != "990dcf3a947f98abfe3f8377a0ce5cd539c27599a650056b1145c454cb43b9c6" {
			t.Fatal("placement JSON changed", got)
		}
	}
}

func TestPartialPlacementCoverage(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	raw, err := os.ReadFile("../../testdata/zdb/2.2.2.txt")
	if err != nil {
		t.Fatal(err)
	}
	v := &zfs.Placement{Pool: "tank", SpecialIDs: []uint64{1}, Datasets: []zfs.DatasetPlacement{{Name: "bad\nname"}}}
	v.Partial = true
	v.Bytes = &block.Split{Special: 18565120, Total: 18565120}
	end := time.Now().Add(-time.Minute)
	for i, size := range []string{"37130240", "0"} {
		c := zfs.Capture{End: end.Add(time.Duration(i) * time.Second), Argv: []string{"zdb", "-P", "-Lbbbs", "tank"},
			Stdout: []byte(strings.Replace(string(raw), "\t37130240\t10008", "\t"+size+"\t10008", 1)),
		}
		if err := c.Save("123"); err != nil {
			t.Fatal(err)
		}
		r := Placement(v, "123", "")
		if r.Traversal == nil || (*r.Traversal == 0) != (size == "0") || (r.Coverage == nil) != (size == "0") {
			t.Fatal("coverage denominator", size, r)
		}
		if size == "0" {
			continue
		}
		for _, label := range []string{"exact", "estimated"} {
			r.Estimated = label == "estimated"
			text := strings.Join(r.Table("iec", 100, PlacementOptions{}).Lines, "\n")
			if !strings.Contains(text, label+" (partial) live coverage 50.00%") || strings.Contains(text, "not cached") || strings.Contains(text, "bad\nname") {
				t.Error(text)
			}
		}
	}
}
