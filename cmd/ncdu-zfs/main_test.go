package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/gcs8/ncdu-zfs/internal/analyze"
)

func TestReplay(t *testing.T) {
	invoke := func(dir string, result any, args ...string) {
		t.Helper()
		var b bytes.Buffer
		args = append([]string{"--replay", "../../testdata/lab-zfs-2.2.2/" + dir}, args...)
		if err := run(t.Context(), args, &b); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b.Bytes(), result); err != nil {
			t.Fatal(err)
		}
	}
	var r struct {
		Datasets []struct{ Display string } `json:"top_by_used"`
	}
	invoke("report", &r, "report", "--json", "qs-5e1f0c2a-0000-4b1d-9a77-1a2b3c4d5e6f")
	if len(r.Datasets) != 3 ||
		r.Datasets[0].Display != "Lab-HA-Pool" ||
		r.Datasets[1].Display != "Lab-ESXi-Boot" ||
		r.Datasets[2].Display != "lab-share" {
		t.Fatal(r.Datasets)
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
}
