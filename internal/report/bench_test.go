package report

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

const children = 10000
const lab = "../../testdata/lab-zfs-2.2.2/report"

// Repeat the lab's native and inherited properties, varying the counters
// used for ranking. Generate the input outside the timed region.
func synthetic(b testing.TB) (map[string]bool, []byte, []byte) {
	data, err := os.ReadFile(filepath.Join(lab, "0004.stdout"))
	if err != nil {
		b.Fatal(err)
	}
	var rows []string
	for line := range strings.Lines(string(data)) {
		if row, ok := strings.CutPrefix(line, "tank/home/alice\t"); ok && !strings.HasPrefix(row, "app:notes\t") {
			rows = append(rows, row)
		}
	}
	var props, snaps bytes.Buffer
	// Rank the pool root first so summarizing it visits every child's slack.
	names := map[string]bool{"tank": true}
	const total = 4096 * children * (children + 1) / 2
	fmt.Fprintf(&props, "tank\ttype\t-\tfilesystem\ntank\tused\t-\t%d\ntank\tusedbychildren\t-\t%d\n", total, total)
	props.WriteString("tank\tusedbyrefreservation\t-\t0\ntank\tusedbysnapshots\t-\t0\ntank\tusedbydataset\t-\t0\n")
	for i := range children {
		name := fmt.Sprintf("tank/Project %05d", i)
		names[name] = true
		for _, row := range rows {
			props.WriteString(name + "\t")
			switch key, _, _ := strings.Cut(row, "\t"); key {
			case "used", "usedbysnapshots":
				fmt.Fprintf(&props, "%s\t-\t%d\n", key, 4096*(i+1))
			default:
				props.WriteString(row)
			}
		}
		for j := len(rows); j < 90; j++ {
			fmt.Fprintf(&props, "%s\tapp:tag%d\tlocal\tproject %d\n", name, j, i)
		}
		if i%10 == 0 {
			props.WriteString("second line\tlocal\n")
		}
		for j := range 5 {
			id := i*5 + j + 1
			fmt.Fprintf(&snaps, "%s@auto %d\t%d\t%d\t1797056201\t%d\t125886464\t4096\t125913088\t1.00\t0\t-\toff\n", name, j, id, id, id*1024)
		}
	}
	return names, props.Bytes(), snaps.Bytes()
}

func syntheticReplay(b testing.TB, dir string) {
	if err := os.CopyFS(dir, os.DirFS(lab)); err != nil {
		b.Fatal(err)
	}
	names, props, snaps := synthetic(b)
	var list bytes.Buffer
	for name := range names {
		fmt.Fprintln(&list, name)
	}
	for n, data := range map[string][]byte{"0004.stdout": props, "0005.stdout": snaps, "0008.stdout": list.Bytes()} {
		if err := os.WriteFile(filepath.Join(dir, n), data, 0600); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseProperties(b *testing.B) {
	names, props, _ := synthetic(b)
	// The root has a different schema. Benchmark the explicit list shared by every child.
	delete(names, "tank")
	props = props[bytes.Index(props, []byte("tank/Project 00000\t")):]
	var keys []string
	for line := range bytes.Lines(props) {
		row, ok := bytes.CutPrefix(line, []byte("tank/Project 00000\t"))
		if !ok {
			break
		}
		k, _, _ := bytes.Cut(row, []byte("\t"))
		keys = append(keys, string(k))
	}
	for b.Loop() {
		if _, err := zfs.ParseProperties(props, names, keys); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseSnapshots(b *testing.B) {
	_, _, snaps := synthetic(b)
	for b.Loop() {
		if _, err := zfs.ParseSnapshots(snaps); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLink(b *testing.B) {
	names, _, data := synthetic(b)
	snaps, err := zfs.ParseSnapshots(data)
	if err != nil {
		b.Fatal(err)
	}
	inv := model.Inventory{Datasets: make(map[string]*model.Dataset)}
	for name := range names {
		d := &model.Dataset{Name: name}
		if name != "tank" && name != "tank/Project 00000" {
			d.Props = model.Properties{"origin": {Value: snaps[0].Name}}
			snaps[0].Clones = append(snaps[0].Clones, name)
		}
		inv.Datasets[name] = d
	}
	for b.Loop() {
		for _, d := range inv.Datasets {
			d.Snapshots = nil
			d.Children = nil
		}
		inv.Link(snaps, nil)
	}
	if len(inv.Datasets["tank"].Children) != children || len(snaps[0].Clones) != children-1 {
		b.Fatal("incorrect child or clone count")
	}
}

func replay(b *testing.B) zfs.Collector {
	dir := b.TempDir()
	syntheticReplay(b, dir)
	r, err := runner.NewReplay(dir, false)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(r.Close)
	return zfs.Collector{Runner: r}
}

func BenchmarkSummarize(b *testing.B) {
	inv, err := replay(b).Collect(b.Context())
	if err != nil {
		b.Fatal(err)
	}
	if len(inv.Datasets["tank"].Children) != children {
		b.Fatal("missing synthetic children")
	}
	for b.Loop() {
		if _, err := summarize(inv, ""); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCollectReplay(b *testing.B) {
	c := replay(b)
	for b.Loop() {
		if _, err := c.Collect(b.Context()); err != nil {
			b.Fatal(err)
		}
	}
}
