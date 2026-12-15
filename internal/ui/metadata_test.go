package ui

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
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
