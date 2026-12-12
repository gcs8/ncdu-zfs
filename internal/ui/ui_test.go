package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

func TestBrowse(t *testing.T) {
	root := &model.Dataset{Name: "lab pool"}
	d := &model.Dataset{Name: "lab pool/Media Files", Props: model.Properties{"used": {Value: "12"}, "org.freenas:description": {Value: "Repeated label", Source: "local"}}}
	other := &model.Dataset{Name: "lab pool/Audio", Props: model.Properties{"used": {Value: "3"}}}
	unknown := &model.Dataset{Name: "lab pool/Backup"}
	m := newBrowser(t.Context(), zfs.Collector{}, root.Name)
	m.inv = &model.Inventory{Datasets: map[string]*model.Dataset{root.Name: root, d.Name: d, other.Name: other, unknown.Name: unknown}}
	m.inv.Link(nil, nil)
	m.open(root.Name, "")
	if m.selected() != d || d.DisplayName() != "Media Files" {
		t.Fatal("wrong name or default sort")
	}
	m.key("s")
	if m.children[0] != other || m.children[2] != unknown || m.selected() != d {
		t.Fatal("reverse lost focus or ranked unknown as zero")
	}
	m.key("n")
	if m.children[1] != unknown || m.selected() != d {
		t.Fatal("name sort lost focus")
	}
	m.key("right")
	if m.dir != d.Name || !strings.Contains(m.View(), "lab pool / Media Files") {
		t.Fatal("lost spaced path")
	}
	m.key("enter") // .. on a leaf
	if m.selected() != d || m.dir != root.Name {
		t.Fatal("up did not restore selection")
	}
	var c cursor
	c.move("pgdown", 37, 12)
	c.move("end", 37, 12)
	if c.at != 36 || c.top != 25 {
		t.Fatal(c)
	}
	c.move("pgup", 37, 12)
	if c.at != 24 || c.top != 24 {
		t.Fatal(c)
	}
}

func TestColumns(t *testing.T) {
	narrow := snapshotFields(nil, analyze.Point{}, 80)
	wide := snapshotFields(nil, analyze.Point{}, 200)
	if strings.Contains(narrow, "WRITTEN") || !strings.Contains(wide, "WRITTEN") || !strings.Contains(narrow, "RECLAIM") {
		t.Fatal(narrow, wide)
	}
	missing := snapshotFields(&model.Snapshot{}, analyze.Point{}, 200)
	if strings.Contains(missing, "0") || !strings.Contains(missing, "?") {
		t.Fatal(missing)
	}
	name := nameCell("TV Shows", "TV Shows", "long description with spaces\n\x1b[2J", 28, false)
	if lipgloss.Width(name) != 28 || !strings.Contains(name, "…") || strings.ContainsAny(name, "\n\r") || strings.Contains(name, "\x1b[2J") {
		t.Fatalf("unsafe comment %q", name)
	}
}

func TestLabReclaim(t *testing.T) {
	r, err := runner.NewReplay("../../testdata/lab-zfs-2.2.2/snaptest2", false)
	if err != nil {
		t.Fatal(err)
	}
	m := newBrowser(t.Context(), zfs.Collector{Runner: r}, "")
	complete := func(cmd tea.Cmd) {
		t.Helper()
		for _, job := range cmd().(tea.BatchMsg) {
			m.Update(job())
		}
		if m.notice != "" {
			t.Fatal(m.notice)
		}
	}
	complete(m.Init())
	m.key("j")
	m.key("enter")
	if m.dir != "tank" {
		t.Fatal(m.dir)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("jjjt")})
	if m.panel != "Snapshots" || m.selected().Name != "tank/snaptest2" {
		t.Fatal(m.panel, m.selected().Name)
	}
	complete(m.key("r"))
	if m.points[2].Reclaim != 209780736 || m.points[4].Reclaim != 629235712 || !strings.Contains(m.curve.Blocker, "@s5") {
		t.Fatalf("%+v", m.curve)
	}
	for _, width := range []int{80, 200} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		for _, line := range strings.Split(m.View(), "\n") {
			if lipgloss.Width(line) > width {
				t.Fatalf("line wider than %d: %q", width, line)
			}
		}
	}
}
