package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

func TestInspectorOverlay(t *testing.T) {
	m := labBrowser(t)
	m.key("i")
	if m.panel != "Properties" {
		t.Fatal("ordinary info changed")
	}
	m.key("i")
	m.prefs.Advanced = true
	m.prefs.ShowZDB = false
	m.key("i")
	if m.panel != "Properties" {
		t.Fatal("hidden zdb intercepted i")
	}
	m.key("i")
	m.prefs.ShowZDB = true
	m.open("tank/snaptest2", "")
	m.setPanel("Snapshots")
	m.detail = cursor{at: 2}
	m.marks = map[int]bool{2: true}
	m.visual = true
	m.anchor = 1
	if m.key("i") != nil || m.inspector == nil || m.inspector.scope.Name != m.selected().Snapshots[2].Name {
		t.Fatal("cold open or snapshot identity")
	}
	p := m.inspector
	p.data = &zfs.BlockReport{At: time.Now(), Summary: &block.Summary{Boundary: 42}, Selected: 1024, Eligible: 1050}
	for _, width := range []int{68, 80, 120} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		for i, tab := range inspectorTabs {
			p.tab = i
			v := m.View()
			if lipgloss.Width(v) > width || lipgloss.Height(v) != 24 || !strings.Contains(v, "["+tab+"]") || i > 0 && !strings.Contains(v, "SAMPLE 1024/1050") {
				t.Fatal(v)
			}
		}
	}
	m.key("esc")
	if m.panel != "Snapshots" || m.detail.at != 2 || !m.marks[2] || !m.visual || m.anchor != 1 {
		t.Fatal("selection lost")
	}
}

func TestInspectorReviewGate(t *testing.T) {
	m := labBrowser(t)
	m.prefs.Advanced = true
	m.key("i")
	p := m.inspector
	p.tab = 1
	for i := 0; i < 30; i++ {
		p.plan.Commands = append(p.plan.Commands, []string{"zdb", "-U", "/data/cache file", "-P", "-dd", "lab pool/test", "42"})
	}
	m.Update(tea.WindowSizeMsg{Width: 68, Height: 24})
	m.key("end")
	m.key("enter")
	if p.armed {
		t.Fatal("skipped unseen commands")
	}
	m.key("home")
	for range 8 {
		m.key("pgdown")
	}
	m.key("enter")
	if !p.armed {
		t.Fatal(m.View())
	}
	m.Update(tea.BlurMsg{})
	if p.armed {
		t.Fatal("retained consent on blur")
	}
	m.key("r")
	ctx := m.active
	m.key("esc")
	if ctx.Err() == nil || m.inspector == nil || len(p.plan.Commands) != 0 {
		t.Fatal("cancel did not invalidate the job")
	}
}

func TestM6LocalTime(t *testing.T) {
	m := labBrowser(t)
	m.prefs.Advanced = true
	m.width = 120
	stamp := time.Unix(1710000123, 0).UTC()
	want := stamp.Local().Format("2006-01-02 15:04:05 MST")
	m.key("i")
	m.inspector.tab = 1
	m.inspector.data = &zfs.BlockReport{At: stamp, Summary: &block.Summary{}}
	if !strings.Contains(m.View(), want) {
		t.Error("inspector timestamp")
	}
	m.key("esc")
	m.key("E")
	pool := m.evidence.pool
	cfg := &zfs.Evidence{At: stamp, Nodes: []zfs.DiskNode{{Depth: 1, MetaslabShift: 29}}}
	m.configs = map[*model.Pool]*zfs.Evidence{pool: cfg}
	m.evidence.flag = "-m"
	m.evidence.data = &zfs.Evidence{At: stamp, Allocator: &zfs.Allocator{Vdevs: []zfs.SlabGroup{{Class: "normal"}}}}
	if strings.Count(m.View(), want) != 2 {
		t.Error("slab / config timestamps")
	}
	m.evidence.flag = "-u"
	m.evidence.data = &zfs.Evidence{At: stamp, Uber: []zfs.Uber{{Timestamp: uint64(stamp.Unix())}}}
	m.panelLines()
	if strings.Count(m.View(), want) != 2 || !strings.Contains(topologyEvidence(cfg)[0], want) {
		t.Error("evidence / uberblock / topology timestamps")
	}
}
