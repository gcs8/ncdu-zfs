package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

// Exercise actual subprocess gates, identity rechecks, decoder, cache and
// review UI together. The snapshot has different unique/list/dry-run values.
func TestCensusConsent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("LAB", dir)
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	sample, err := os.ReadFile("../../testdata/census/linux-snap-ddd.txt")
	if err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		"zpool": `case "$5" in guid) echo 1000;; cachefile) echo "$LAB/cache";; *) exit 1;; esac`,
		"zfs":   `case "$1:$3" in get:-o) echo -;; list:-o) printf 'tank/snaptest2@s4\t99\t401\tsnapshot\n';; list:-t) printf 'tank/snaptest2@s3\t%s\t48\ntank/snaptest2@s4\t99\t53\n' "$PREV";; *) exit 1;; esac`,
		"zdb":   `echo "$4" >>"$LAB/calls";case "$4" in -d) head -1 "$LAB/sample";; -ddd) cat "$LAB/sample";; *) exit 1;; esac`,
		"cache": "fixture",
	} {
		if err = os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.WriteFile(filepath.Join(dir, "sample"), sample, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PREV", "98")
	m := newBrowser(t.Context(), zfs.Collector{Runner: runner.Local{}}, "tank/snaptest2")
	snap := &model.Snapshot{Bookmark: model.Bookmark{Name: "tank/snaptest2@s4", GUID: "99"}, Used: new(int64(4096))}
	d := &model.Dataset{Name: m.dir, Type: "filesystem", Snapshots: []*model.Snapshot{snap}}
	m.inv = &model.Inventory{Pools: []*model.Pool{{Name: "tank", GUID: "1000"}}, Datasets: map[string]*model.Dataset{m.dir: d}}
	m.prefs.Advanced = true
	m.setPanel("Snapshots")
	m.points = map[int]analyze.Point{1: {N: 1, Reclaim: 8192}}
	key := func(k string) {
		if cmd := m.key(k); cmd != nil {
			for _, task := range cmd().(tea.BatchMsg) {
				m.Update(task())
			}
		}
	}
	key("i")
	key("6")
	key("enter")
	if !m.inspector.armed {
		t.Fatal(m.View())
	}
	m.Update(tea.BlurMsg{})
	if m.inspector.armed {
		t.Fatal("blur retained consent")
	}
	if _, err := os.Stat(dir + "/calls"); !os.IsNotExist(err) {
		t.Fatal("cold launch")
	}
	key("enter")
	key("enter")
	key("l")
	key("enter")
	if !m.inspector.armed {
		t.Fatal(m.View())
	}
	m.Update(tea.WindowSizeMsg{Width: 68, Height: 24})
	if m.inspector.armed {
		t.Fatal("resize retained consent")
	}
	for range 5 {
		key("pgdown")
	}
	key("enter")
	key("enter")
	for _, width := range []int{68, 80, 120} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		v := m.View()
		if lipgloss.Width(v) > width || lipgloss.Height(v) != 24 {
			t.Fatal(v)
		}
		for _, want := range []string{"Observed -ddd", "65536", "Snapshot unique now: 4.00 KiB", "Dry run · oldest 1: 8.00 KiB", "not reclaim", "TXG 48"} {
			if !strings.Contains(v, want) {
				t.Fatal(want, v)
			}
		}
	}
	key("esc")
	key("i")
	key("6")
	if !strings.Contains(m.View(), "Cached -ddd") {
		t.Fatal(m.View())
	}
	t.Setenv("PREV", "97")
	key("esc")
	key("i")
	key("6")
	if !strings.Contains(m.View(), "Count only") {
		t.Fatal("stale edge cache")
	}
	key("enter")
	t.Setenv("PREV", "96")
	key("enter")
	if m.inspector.census.report != nil || !strings.Contains(m.View(), "changed") {
		t.Fatal("identity drift")
	}
	calls, err := os.ReadFile(dir + "/calls")
	if err != nil || string(calls) != "-d\n-ddd\n" {
		t.Fatal("unexpected launch", err, string(calls))
	}
}
