package ui

import (
	"os"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/sharing"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

func TestEvidenceConsent(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	r := &planOnly{t, "123"}
	m := newBrowser(t.Context(), zfs.Collector{Runner: r}, "")
	m.metadata.Sudo = true
	p := &model.Pool{Name: "lab pool", GUID: r.guid, Props: model.Properties{"feature@lz4_compress": {Value: "active"}, "cachefile": {Value: "none"}}}
	m.inv = &model.Inventory{Pools: []*model.Pool{p}}
	m.key("E")
	if m.panel != "" {
		t.Fatal("evidence before advanced")
	}
	m.prefs.Advanced = true
	m.prefs.ShowZDB = false
	m.key("E")
	if m.panel != "" {
		t.Fatal("hidden evidence")
	}
	m.prefs.ShowZDB = true
	if m.key("E") != nil || !strings.Contains(m.View(), "cachefile=none") {
		t.Fatal(m.View())
	}
	delete(p.Props, "cachefile")
	for _, task := range m.key("c")().(tea.BatchMsg) {
		m.Update(task())
	}
	if !strings.Contains(m.View(), "sudo -n zdb -U /data/zfs/zpool.cache -P -C 'lab pool'") {
		t.Fatal(m.View())
	}
	for _, msg := range []tea.Msg{tea.BlurMsg{}, tea.WindowSizeMsg{Width: 120, Height: 40}, tea.SuspendMsg{}} {
		if m.key("enter") != nil || !m.evidence.armed {
			t.Fatal("first Enter launched or did not arm")
		}
		m.Update(msg)
		if m.evidence.armed {
			t.Fatal("retained consent")
		}
	}
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 10})
	m.key("enter")
	if m.evidence.armed {
		t.Fatal("armed a clipped plan")
	}
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.key("enter")
	r.guid = "456"
	for _, task := range m.key("enter")().(tea.BatchMsg) {
		m.Update(task())
	}
	if !strings.Contains(m.View(), "GUID changed") || m.evidence.armed {
		t.Fatal(m.View())
	}
	m.key("q")
	r.guid = "123"
	m.key("E")
	cmd := m.key("u")
	ctx := m.active
	m.key("esc")
	for _, task := range cmd().(tea.BatchMsg) {
		m.Update(task())
	}
	if ctx.Err() == nil || m.evidence.plan.Query.Flag != "" {
		t.Fatal("late plan after cancellation")
	}
	for _, w := range []int{80, 120} {
		m.Update(tea.WindowSizeMsg{Width: w, Height: 24})
		if lipgloss.Width(m.View()) > w || lipgloss.Height(m.View()) > 24 {
			t.Fatal(m.View())
		}
	}
}

func TestSharingLayout(t *testing.T) {
	m := labBrowser(t)
	m.prefs.Advanced = true
	m.key("E")
	m.inv.Version = "zfs-2.1.14"
	if !strings.Contains(strings.Join(m.sharingInventory(), " "), "unsupported") {
		t.Fatal("CORE indicated clone support")
	}
	m.inv.Version = "zfs-2.2.2"
	m.evidence.pool.Props = model.Properties{"bcloneused": {Value: "0"}}
	if !strings.Contains(strings.Join(m.sharingInventory(), " "), "used 0 B  saved ?") {
		t.Fatal("missing clone stats presented as zero")
	}
	b, err := os.ReadFile("../sharing/testdata/2.2.2-DD.txt")
	if err != nil {
		t.Fatal(err)
	}
	d := sharing.Decoder{Flag: "-DD", Version: 2}
	for _, line := range strings.Split(string(b), "\n") {
		if err := d.Line([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	r, err := d.Finish()
	if err != nil {
		t.Fatal(err)
	}
	m.evidence.flag = "-DD"
	m.evidence.data = &zfs.Evidence{Sharing: r}
	for _, width := range []int{68, 80, 120} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		m.panelLines()
		view := m.View()
		if lipgloss.Width(view) > width || lipgloss.Height(view) > 24 || !strings.Contains(view, "136M  136M  136M") || !strings.Contains(view, "B/entry") {
			t.Fatal(view)
		}
	}
}

type interruptEvidence struct{ *browser }

func (m interruptEvidence) Init() tea.Cmd {
	return func() tea.Msg { return tea.KeyMsg{Type: tea.KeyCtrlC} }
}

func TestEvidenceInterrupt(t *testing.T) {
	m := labBrowser(t)
	m.prefs.Advanced = true
	m.key("E")
	if m.panel != "Evidence" {
		t.Fatal("missing panel")
	}
	disabled := false
	program := tea.NewProgram(interruptEvidence{m}, tea.WithInput(nil), tea.WithoutRenderer(), tea.WithoutSignalHandler(), tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
		if msg == tea.DisableReportFocus() {
			disabled = true
		}
		return msg
	}))
	if _, err := program.Run(); err != nil {
		t.Fatal(err)
	}
	if m.panel != "" || !disabled {
		t.Fatal("quit before disabling focus reporting")
	}

}
