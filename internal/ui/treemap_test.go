package ui

import (
	"crypto/sha256"
	"fmt"
	"image"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

func TestTreemapSetup(t *testing.T) {
	m := labBrowser(t)
	m.key("enter")
	if err := m.prefs.save(); err != nil {
		t.Fatal(err)
	}
	m.key("f2")
	for _, row := range m.setup.rows() {
		if strings.HasPrefix(row, "Treemap") {
			break
		}
		m.key("down")
	}
	if m.setup.Treemap || !strings.HasPrefix(m.setup.rows()[m.setup.at], "Treemap") {
		t.Fatal("missing off-by-default Treemap toggle")
	}
	m.key(" ")
	m.key("s")
	m.loadPreferences()
	if m.setup != nil || m.configError != "" || !strings.Contains(m.View(), "Treemap") {
		t.Fatal(m.View())
	}
}

func TestTreemapLayout(t *testing.T) {
	if got := layout([]tile{{row: 1, size: 1}, {row: 2, size: 1}}, 67, 8, 1); len(got) != 2 || got[0].box.Dx() != 34 || got[1].box.Dx() != 33 {
		t.Fatal(got)
	}
	rng := rand.New(rand.NewPCG(2, 3))
	for n := 0; n <= 500; n++ {
		w, h := 15+rng.IntN(150), 4+rng.IntN(60)
		weights := make([]tile, n)
		if n == 500 {
			weights = make([]tile, 100_000)
		}
		for i := range weights {
			weights[i] = tile{row: i + 1, size: 1 + rng.Int64N(math.MaxInt64)}
		}
		cells := layout(slices.Clone(weights), w, h, n)
		if !slices.Equal(cells, layout(weights, w, h, n)) {
			t.Fatal("unstable", n)
		}
		if n == 0 {
			if len(cells) != 0 {
				t.Fatal(cells)
			}
			continue
		}
		seen := make([]bool, w*h)
		count := 0
		for _, c := range cells {
			if !c.box.In(image.Rect(0, 0, w, h)) || c.box.Dx() < 15 || c.box.Dy() < 4 {
				t.Fatalf("%dx%d: %+v", w, h, c)
			}
			count += max(1, c.smaller)
			for y := c.box.Min.Y; y < c.box.Max.Y; y++ {
				for x := c.box.Min.X; x < c.box.Max.X; x++ {
					if seen[y*w+x] {
						t.Fatal("overlap", n, x, y)
					}
					seen[y*w+x] = true
				}
			}
		}
		if slices.Contains(seen, false) || count != len(weights) {
			t.Fatal("missing cells or rows", n, count)
		}
	}
}

func mapBrowser(t *testing.T) *browser {
	m := newBrowser(t.Context(), zfs.Collector{}, "pool")
	m.prefs.Theme, m.prefs.Treemap = "mono", true
	m.inv = &model.Inventory{Datasets: map[string]*model.Dataset{}}
	for name, nums := range map[string][3]int{
		"pool": {1000, 110, 90}, "pool/Media Files": {420, 90, 30}, "pool/Media Files/TV Shows": {300, 300, 0},
		"pool/long name 界 with spaces and a very long ending": {250, 50, 200}, "pool/a": {1, 1, 0}, "pool/b": {2, 2, 0}, "pool/empty": {},
	} {
		m.inv.Datasets[name] = &model.Dataset{Name: name, Type: "filesystem", Props: model.Properties{
			"used": {Value: fmt.Sprint(nums[0])}, "usedbydataset": {Value: fmt.Sprint(nums[1])}, "usedbysnapshots": {Value: fmt.Sprint(nums[2])},
		}}
	}
	m.inv.Link(nil, nil)
	m.open("pool", "")
	return m
}

func TestTreemapNavigation(t *testing.T) {
	m := mapBrowser(t)
	keys := func(ks ...string) {
		t.Helper()
		for _, k := range ks {
			if m.key(k) != nil || m.active != nil {
				t.Fatal("unexpected command", k)
			}
		}
	}
	tm := m.datasetMap()
	if len(tm.tiles) != 6 || tm.tiles[0].size != 127 || tm.tiles[5].smaller != 2 || tm.tiles[5].size != 3 {
		t.Fatal(tm)
	}
	keys("down", "up", "enter")
	if m.dir != "pool/Media Files" || m.focusID() != "pool/Media Files/TV Shows" {
		t.Fatal(m.View())
	}
	keys("backspace", "S")
	if m.focusID() != "pool/Media Files" || m.datasetMap().tiles[0].size != 200 {
		t.Fatal(m.View())
	}
	keys("s", "end", "enter")
	if !m.listOnly || m.focusID() != "pool/b" {
		t.Fatal(m.View())
	}
	keys("down", "tab", "?", "q", "tab")
	if m.focusID() != "pool/a" || !m.listOnly || m.help {
		t.Fatal(m.View())
	}
	keys("tab", "left")
	if m.dir != "" || m.key("q") == nil {
		t.Fatal("up/quit")
	}
	m.open("pool/empty", "")
	if !strings.Contains(m.View(), "No positive sizes") {
		t.Fatal(m.View())
	}
	keys("enter")
	if !m.listOnly {
		t.Fatal("missing list fallback")
	}
}

func TestTreemapScreens(t *testing.T) {
	m := mapBrowser(t)
	for _, s := range []struct {
		w, h int
		hash string
	}{
		{68, 24, "293efbddb570561ee9f02ac45d5ffd5cbbafc1e6dde6173e8a2d9f851c0449bd"},
		{80, 24, "bb31c555142108cde555265ce40a861d572010eaa783c46f5e90bc176853c7c2"},
		{120, 40, "18893058e389e7773dc02fa8bd67f82592390da6c8d9d861e745385b2f1ece12"},
	} {
		m.Update(tea.WindowSizeMsg{Width: s.w, Height: s.h})
		v := m.View()
		lines := strings.Split(v, "\n")
		if len(lines) != s.h {
			t.Fatal(len(lines))
		}
		for _, line := range lines[3 : s.h-3] {
			if lipgloss.Width(line) != s.w-1 || strings.HasSuffix(line, "…") {
				t.Fatal(line)
			}
		}
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(v))); got != s.hash {
			t.Errorf("%dx%d %s\n%s", s.w, s.h, got, v)
		}
	}
	m.Update(tea.WindowSizeMsg{Width: 67, Height: 24})
	m.key("enter")
	if m.dir != "pool" || m.listOnly || !strings.Contains(m.View(), "too narrow") {
		t.Fatal(m.View())
	}
}
