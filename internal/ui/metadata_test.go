package ui

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

// Refuse everything except planning reads and the exact cache probes.
type planOnly struct {
	t    *testing.T
	guid string
}

func (p *planOnly) Run(_ context.Context, a []string) (runner.Result, error) {
	if len(a) == 5 && a[0] == "sudo" && a[1] == "-n" {
		a = a[2:]
	}
	if len(a) == 3 && a[0] == "test" && (a[1] == "-s" || a[1] == "-f") && a[2] == "/data/zfs/zpool.cache" {
		return runner.Result{}, nil
	}
	if len(a) != 7 || a[0] != "zpool" || a[1] != "get" || a[6] != "lab pool" {
		p.t.Fatalf("implicit command: %q", a)
	}
	switch a[5] {
	case "guid":
		return runner.Result{Stdout: []byte(p.guid)}, nil
	case "cachefile":
		return runner.Result{Stdout: []byte("/data/zfs/zpool.cache")}, nil
	default:
		p.t.Fatalf("unexpected query: %q", a)
		return runner.Result{}, nil
	}
}

func TestMetadataOptIn(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	r := &planOnly{t, "123"}
	m := newBrowser(t.Context(), zfs.Collector{Runner: r}, "")
	m.metadata = MetadataOptions{Host: "test", Sudo: true}
	m.inv = &model.Inventory{Pools: []*model.Pool{{Name: "lab pool", GUID: r.guid}}}
	press := func(k string) {
		t.Helper()
		if cmd := m.key(k); cmd != nil {
			for _, job := range cmd().(tea.BatchMsg) {
				m.Update(job())
			}
		}
	}
	press("M")
	if !strings.Contains(m.View(), "sudo -n zdb -U /data/zfs/zpool.cache -P -Lbbbs 'lab pool'") {
		t.Fatal(m.View())
	}
	for _, k := range []string{"enter", "down", "enter", "esc", "M", "q"} {
		press(k)
	}
	if m.panel != "" {
		t.Fatal("did not leave preview")
	}
	// A name reused for a different GUID must not inherit the confirmation.
	press("M")
	press("enter")
	r.guid = "456"
	press("enter")
	if !strings.Contains(m.notice, "changed") {
		t.Fatal(m.notice)
	}
}

func TestMetadataFromCache(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	replay, err := runner.NewReplay("../../testdata/lab-zfs-2.2.2/report", false)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.Close()
	c := zfs.Collector{Runner: replay}
	inv, err := c.Collect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../testdata/zdb/2.2.2.txt")
	if err != nil {
		t.Fatal(err)
	}
	capture := zfs.Capture{Argv: []string{"zdb", "-P", "-Lbbbs", "tank"}, Host: "test", Stdout: raw, Duration: 83 * time.Minute, End: time.Now().Add(-time.Hour)}
	panel := metadataPanel{pool: &model.Pool{Name: "tank"}}
	if err := panel.analyze(&capture, "file"); err != nil {
		t.Fatal(err)
	}
	for _, width := range []int{80, 120} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			lines := panel.lines(width - 2)
			text := strings.Join(lines, "\n")
			if lipgloss.Width(text) > width-2 || strings.Contains(text, "Raw 3-way") != (width == 120) || strings.Contains(text, "How (") {
				t.Fatal(text)
			}
			for _, want := range []string{"35.41 MiB", "Metadata Total", "Usable at 75%", "128 KiB", "Top metadata levels by blocks", "Zvol L0", "log spacemap"} {
				if !strings.Contains(text, want) {
					t.Errorf("missing %q", want)
				}
			}
		})
	}
	m := newBrowser(t.Context(), c, "tank/home")
	m.inv = inv
	m.open(m.dir, "")
	for _, p := range inv.Pools {
		if p.Name == "tank" {
			if err := capture.Save(p.GUID); err != nil {
				t.Fatal(err)
			}
		}
	}
	m.metadata.Host = capture.Host
	for _, job := range m.key("M")().(tea.BatchMsg) {
		m.Update(job())
	}
	if !strings.Contains(m.View(), "cache · capture age 1h") || !strings.Contains(m.View(), "35.41 MiB") || !strings.Contains(m.View(), "1h23m0s") {
		t.Fatal(m.View())
	}
	m.key("?")
	if !strings.Contains(m.View(), "How (metadata)") {
		t.Fatal(m.View())
	}
	m.key("h")
	if m.key("enter") != nil || m.meta.armed {
		t.Fatal("cached view armed a run without r")
	}
	m.key("q")
	m.prefs.Advanced = true
	// A missing or existing cache must never trigger a storage read for B.
	m.collector.Runner = nil
	for _, width := range []int{80, 120} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		for _, key := range []string{"M", "B"} {
			cmd := m.key(key)
			_ = m.View() // render while the cache read is in flight
			for _, job := range cmd().(tea.BatchMsg) {
				m.Update(job())
			}
			v := m.View()
			if lipgloss.Width(v) > width || lipgloss.Height(v) > 24 {
				t.Fatal(v)
			}
			m.key("tab")
			if key == "M" && (!strings.Contains(v, "[Observed]") || strings.Contains(v, "Usable at 75%") || !strings.Contains(m.View(), "Usable at 75%")) {
				t.Fatal(v, m.View())
			}
			if key == "B" && (!strings.Contains(v, "PSIZE") || !strings.Contains(m.View(), "4297")) {
				t.Fatal(v, m.View())
			}
			m.key("q")
		}
	}
	m.metadata.Host = "other"
	for _, job := range m.key("B")().(tea.BatchMsg) {
		m.Update(job())
	}
	if m.meta.data != nil || m.meta.plan != nil {
		t.Fatal("cross-host cache hit or plan")
	}

}

func TestReplayPlacement(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	r, err := runner.NewReplay("../../testdata/special", false)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	c := zfs.Collector{Runner: r}
	m := newBrowser(t.Context(), c, "tank")
	m.metadata.Replay = true
	m.inv, err = c.CollectUI(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	m.open("tank", "")
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})
	press := func(keys ...string) {
		for _, k := range keys {
			if cmd := m.key(k); cmd != nil {
				for _, job := range cmd().(tea.BatchMsg) {
					m.Update(job())
				}
			}
		}
	}
	press("M", "p")
	if v := m.meta.placement.data; v == nil || v.Coverage != nil {
		t.Fatal("expected only the bundled placement result", m.View())
	}
	press("esc", "enter", "enter")
	if !strings.Contains(m.View(), "Traversal duration: 1.8s") {
		t.Fatal(m.View())
	}
	press("r")
	if !strings.Contains(m.View(), "Previous traversal: 1.8s") {
		t.Fatal(m.View())
	}
	press("esc", "p")
	if !strings.Contains(m.View(), "Recorded metadata traversal") || !strings.Contains(m.View(), " in 11s") {
		t.Fatal(m.View())
	}
	if v := m.meta.placement.data; v == nil || v.Coverage == nil || v.Bytes.Before == 0 || !v.Estimated || v.Partial {
		t.Fatal(m.View())
	}
	if m.meta.placement.plan != nil || m.key("r") != nil || m.key("enter") != nil || m.meta.armed {
		t.Fatal("replay must not offer a live plan")
	}
	if !strings.Contains(m.View(), "file_indirect 300/512") {
		t.Fatal("did not expand selected dataset", m.View())
	}
	press("esc", "a", "down", "down", "enter")
	if !strings.Contains(m.View(), "tank/projects  exact") {
		t.Fatal("cannot inspect special-only dataset", m.View())
	}
	press("esc", "esc")
	if m.meta.placement.open || m.meta.data == nil || m.meta.data.Duration <= 0 {
		t.Fatal("lost traversal", m.View())
	}
	for _, p := range []model.Pool{{Name: "other", GUID: m.meta.pool.GUID}, {Name: "tank", GUID: "999"}} {
		if _, err := zfs.ReplayPlacement(r, p.Name, p.GUID); err == nil {
			t.Fatal("accepted result for another pool")
		}
	}
	if files, err := os.ReadDir(cache); err != nil || len(files) != 0 {
		t.Fatal("replay wrote to cache", files, err)
	}
}

func TestMetadataProgressDuration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := metadataPanel{started: time.Now()}
		time.Sleep(1763 * time.Millisecond)
		if got := p.status(); !strings.Contains(got, "elapsed 1.8s") {
			t.Fatal(got)
		}
		p.placement = placementPanel{open: true, progress: new(zfs.PlacementProgress)}
		if got := p.status(); !strings.Contains(got, "elapsed 1.8s") {
			t.Fatal(got)
		}
	})
}

func TestMetadataCancelKeys(t *testing.T) {
	m := newBrowser(t.Context(), zfs.Collector{}, "")
	m.inv = &model.Inventory{Pools: []*model.Pool{{Name: "tank"}}}
	m.setPanel("Metadata")
	m.meta.pool = m.inv.Pools[0]
	m.meta.started = time.Now()
	job, cancel := context.WithCancel(m.ctx)
	defer cancel()
	m.active, m.cancel = job, cancel
	for _, k := range []string{"q", "left", "backspace", "M", "i", "o", "t", "A", "R"} {
		if m.key(k) != nil || job.Err() != nil || m.panel != "Metadata" {
			t.Fatalf("%q interrupted traversal", k)
		}
	}
	m.key("esc")
	if job.Err() == nil {
		t.Fatal("Esc did not cancel")
	}
}

func TestPlacementConsentAndReopen(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	t.Setenv("LAB", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	for name, body := range map[string]string{
		"cache": "fixture",
		"zpool": `case "$1" in
 get) case "$5" in guid) echo 1000;;cachefile) echo "$LAB/cache";;esac;;
 status) printf 'config:\n\ttank ONLINE\n\t  1001 ONLINE\n\tspecial\n\t  1005 ONLINE\n'
 if [ "$MODE" = topology ] && [ -f "$LAB/listed" ]; then printf '\t  1009 ONLINE\n'; fi;;
 *) exit 1;; esac`,
		"zfs": `case "$1" in
 version) echo zfs-2.2.2;;
 list) printf 'tank\t100\t17\tfilesystem\n'
 if [ "$MODE" = churn ]; then
 if [ -f "$LAB/listed" ]; then printf 'tank/new\t103\t20\tfilesystem\ntank/change\t104\t19\tfilesystem\n'
 else printf 'tank/gone\t101\t18\tfilesystem\ntank/change\t102\t19\tfilesystem\n';fi;fi
 touch "$LAB/listed";;
 *) exit 1;; esac`,
		"zdb": `case "$4" in -C) cat ../../testdata/evidence/linux-config.txt; exit;; esac
 case "$5" in tank/) n=tank; id=17;;tank/gone) n=$5; id=18;;tank/change) n=$5;id=19;;*) exit 1;;esac
 echo "Dataset $n [ZPL], ID $id, cr_txg 36, 512, 1 objects"
 case "$4" in
 -dd) printf '    Object lvl iblk dblk dsize dnsize lsize %%full type\n 0 6 131072 16384 65536 512 81920 5.00 DMU dnode\n 1 1 131072 512 0 512 512 100.00 ZFS plain file\n    Dnode slots:\n\tTotal used: 1\n\tMax used: 1\n\tPercent empty: 0.000000\n';;
 -dddddbbbbbb) awk 'NR>1 && /Object / && ++n==2{exit} NR>1{print}' ../../testdata/blocks/placement-full.txt;;
 *) exit 1;;esac`,
	} {
		if err := os.WriteFile(dir+"/"+name, []byte("#!/bin/sh\nset -eu\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("MODE", "churn")
	m := newBrowser(t.Context(), zfs.Collector{Runner: runner.Local{}}, "")
	pool := &model.Pool{Name: "tank", GUID: "1000"}
	m.inv = &model.Inventory{Pools: []*model.Pool{pool}}
	press := func(keys ...string) {
		for _, k := range keys {
			if cmd := m.key(k); cmd != nil {
				for _, job := range cmd().(tea.BatchMsg) {
					m.Update(job())
				}
			}
		}
	}
	m.Update(tea.WindowSizeMsg{Width: 120 + len(dir), Height: 30})
	press("M")
	pool.GUID = "999"
	press("p")
	if !strings.Contains(m.notice, "GUID changed") || m.meta.placement.plan != nil {
		t.Fatal("stale plan", m.notice)
	}
	pool.GUID = "1000"
	press("esc", "p")
	if m.key("enter") != nil || !m.meta.armed || m.active != nil {
		t.Fatal("first Enter", m.View())
	}
	m.Update(tea.WindowSizeMsg{Width: 68, Height: 8})
	if m.meta.armed || m.key("enter") != nil || m.meta.armed {
		t.Fatal("armed cropped plan")
	}
	m.Update(tea.WindowSizeMsg{Width: 120 + len(dir), Height: 30})
	press("enter")
	if m.key("enter") == nil || m.active == nil {
		t.Fatal("second Enter")
	}
	ctx := m.active
	press("esc")
	if ctx.Err() == nil || !m.meta.placement.open || !m.meta.started.IsZero() {
		t.Fatal("Esc did not cancel in place")
	}
	press("enter", "enter")
	v := m.meta.placement.data
	if v == nil || !v.Partial || len(v.Datasets) != 4 || v.Bytes == nil || v.Bytes.Total != 65536 || v.Datasets[0].Name != "tank" {
		t.Fatal("unaffected dataset lost", m.View(), m.notice)
	}
	for _, d := range v.Datasets[1:] {
		if !d.Partial || d.Unavailable == "" || d.Bytes != nil || d.Types != nil {
			t.Fatal("changed dataset counted", d)
		}
	}
	press("esc", "p")
	if m.meta.placement.source != "cache" || !strings.Contains(m.View(), "(partial)") {
		t.Fatal("lost partial result", m.View())
	}
	t.Setenv("MODE", "complete")
	press("r", "enter", "enter", "esc", "p")
	if pp := m.meta.placement; pp.source != "cache" || pp.data == nil || pp.data.Partial || len(pp.data.Datasets) != 1 {
		t.Fatal("complete result not promoted", m.View())
	}
	if err := os.Remove(dir + "/listed"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MODE", "topology")
	press("r", "enter", "enter")
	if m.meta.placement.data != nil || !strings.Contains(m.notice, "changed") {
		t.Fatal("accepted topology change", m.notice)
	}
}
