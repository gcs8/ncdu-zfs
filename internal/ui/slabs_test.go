package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

func TestSlabHeatmap(t *testing.T) {
	m := labBrowser(t)
	m.prefs.Advanced = true
	m.key("E")
	group := zfs.SlabGroup{Class: "normal", Slabs: make([]zfs.Metaslab, 2048)}
	for i := range group.Slabs {
		group.Slabs[i] = zfs.Metaslab{Offset: uint64(i) << 30, Free: 1 << 30, Unflushed: new(uint64(0))}
	}
	last := &group.Slabs[len(group.Slabs)-1]
	last.Unflushed = new(uint64(177))
	last.Fragmentation = new(uint64(100))
	last.Free = 0
	last.Alloc = 1 << 30
	m.evidence.flag = "-mm"
	m.evidence.data = &zfs.Evidence{Allocator: &zfs.Allocator{Vdevs: []zfs.SlabGroup{group, {ID: 1, Class: "log"}}, Stats: &zfs.EntryCounts{}}}
	for _, w := range []int{68, 80, 120} {
		m.Update(tea.WindowSizeMsg{Width: w, Height: 24})
		m.key("home")
		v := ansi.Strip(m.View())
		for _, want := range []string{"F: flushed only", "U: flushed + unflushed", "[?]", "[·]"} {
			if !strings.Contains(v, want) {
				t.Fatal(v)
			}
		}
		m.key("end")
		v = ansi.Strip(m.View())
		if strings.Count(v, "[█]") != 2 || !strings.Contains(v, "100%") || !strings.Contains(v, "unflushed txg 177") ||
			!strings.Contains(v, "2047") || lipgloss.Width(v) > w || lipgloss.Height(v) != 24 {
			t.Fatal(v)
		}
		m.key("]")
		if !strings.Contains(m.View(), "No slab rows") {
			t.Fatal(m.View())
		}
		m.key("tab")
		if strings.Contains(m.View(), "flushed + unflushed") {
			t.Fatal("wrong vdev epoch")
		}
		m.key("tab")
		if !strings.Contains(m.View(), "flushed + unflushed") {
			t.Fatal("missing pool epoch")
		}
		m.key("shift+tab")
		m.key("shift+tab")
		m.key("[")
	}
}

func TestDeepSlabConsent(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	r := &planOnly{t, "123"}
	m := newBrowser(t.Context(), zfs.Collector{Runner: r}, "")
	m.inv = &model.Inventory{Pools: []*model.Pool{{Name: "lab pool", GUID: r.guid}}}
	m.prefs.Advanced = true
	m.key("E")
	if m.key("3") != nil || m.evidence.armed {
		t.Fatal("offered unscoped reconstruction")
	}
	m.Update(tea.WindowSizeMsg{Width: 68, Height: 24})
	p, err := m.collector.PlanEvidence(t.Context(), zfs.EvidencePlan{Query: runner.Inspection{Pool: "lab pool", GUID: r.guid, Flag: "-mm"}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	summary := &zfs.Evidence{At: time.Now(), Allocator: &zfs.Allocator{Vdevs: []zfs.SlabGroup{
		{ID: 0, Class: "normal", Slabs: []zfs.Metaslab{{Map: 1, Length: 513 << 20, Free: 1 << 30}}},
		{ID: 1, Class: "special", Slabs: []zfs.Metaslab{{Map: 2, Length: 100, Free: 1 << 20}, {Map: 3, Length: 2048, Offset: 1 << 20, Free: 1 << 20}}},
	}}}
	if err = p.Save(summary); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"2", "3"} {
		for _, task := range m.key(k)().(tea.BatchMsg) {
			m.Update(task())
		}
	}
	if !strings.Contains(m.View(), "512 MiB") || m.key("enter") != nil || m.evidence.armed {
		t.Fatal(m.View())
	}
	m.key("]")
	for _, task := range m.key("3")().(tea.BatchMsg) {
		m.Update(task())
	}
	for _, want := range []string{"Heavy I/O", "zdb -U /data/zfs/zpool.cache -P -mmm 'lab pool' 1", "Vdev 1 · 2 slabs · 2148 space-map bytes"} {
		if !strings.Contains(m.View(), want) {
			t.Fatal(m.View())
		}
	}
	if m.key("enter") != nil || !m.evidence.armed {
		t.Fatal("first Enter ran command")
	}
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	if m.evidence.armed {
		t.Fatal("resize retained consent")
	}
	m.key("enter")
	cmd := m.key("enter")
	ctx := m.active
	m.key("esc")
	for _, task := range cmd().(tea.BatchMsg) {
		m.Update(task())
	}
	if ctx.Err() == nil || m.evidence.data != nil || m.evidence.running {
		t.Fatal("cancellation lost")
	}
}

func TestSlabFullRounding(t *testing.T) {
	s := zfs.Metaslab{Alloc: 5764607523034265}
	if got := ansi.Strip(heat([]zfs.Metaslab{s}, 0, 0, 1, false)); got != "[█]" {
		t.Fatal(got)
	}
}

func TestSlabNarrowConsent(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	r := &planOnly{t, "123"}
	m := newBrowser(t.Context(), zfs.Collector{Runner: r}, "")
	m.inv = &model.Inventory{Pools: []*model.Pool{{Name: "lab pool", GUID: r.guid}}}
	m.Update(tea.WindowSizeMsg{Width: 68, Height: 24})
	m.prefs.Advanced = true
	m.key("E")
	for _, task := range m.key("2")().(tea.BatchMsg) {
		m.Update(task())
	}
	if m.key("enter") != nil || !m.evidence.armed {
		t.Fatal(m.View())
	}
}

func TestMissingHistogramHints(t *testing.T) {
	m := labBrowser(t)
	for _, flag := range []string{"-m", "-mm", "-mmm"} {
		m.evidence.flag = flag
		for _, count := range []int{0, 1} {
			rows := strings.Join(m.freeHistogram(zfs.Histogram{}, zfs.Histogram{}, count), "\n")
			if strings.Contains(rows, "2 requests") != (flag == "-m" && count > 0) ||
				strings.Contains(rows, "3 requests") != (flag != "-mmm" && count > 0) {
				t.Errorf("%s count %d: %s", flag, count, rows)
			}
		}
	}
}
