package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestReplay(t *testing.T) {
	var b bytes.Buffer
	invoke := func(args ...string) {
		t.Helper()
		b.Reset()
		if err := run(t.Context(), append([]string{"--replay", "../../testdata/demo"}, args...), &b); err != nil {
			t.Fatal(err)
		}
	}
	invoke("report", "--json")
	var r struct {
		Pools []struct {
			Display string
			Gap     int64
			Classes map[string]*int64 `json:"allocated_by_class"`
		}
		ARC struct {
			Rate float64 `json:"demand_metadata_hit_rate"`
		}
	}
	if err := json.Unmarshal(b.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.Pools[0].Gap != 2<<30 ||
		*r.Pools[0].Classes["special"] != 2<<30 ||
		r.Pools[1].Display != "Demo pool" ||
		r.ARC.Rate != 0.91 {
		t.Fatalf("summary: %+v", r)
	}
	invoke("snapshots", "--target", "2GiB", "tank/vm/disk0")
	if !strings.Contains(b.String(), "NOT executed: zfs destroy tank/vm/disk0@a%b") ||
		!strings.Contains(b.String(), "clones: tank/fork") {
		t.Fatal(b.String())
	}
	invoke("snapshots", "--json", "--exact", "--target", "3G", "tank/history")
	var c struct {
		Points  []struct{ Reclaim int64 }
		Minimum struct{ N int }
	}
	if err := json.Unmarshal(b.Bytes(), &c); err != nil ||
		len(c.Points) != 65 ||
		c.Minimum.N != 23 ||
		c.Points[64].Reclaim != 6<<30 {
		t.Fatalf("curve: %+v %v", c, err)
	}
}
