package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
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
	m.selected().Name = "tank/" + strings.Repeat("long name ", 6) + "data"
	for _, w := range []int{68, 80, 120} {
		m.Update(tea.WindowSizeMsg{Width: w, Height: 24})
		m.panelLines()
		if view := m.View(); !strings.Contains(view, "dedup ?") || !strings.Contains(view, "cloned ?") {
			t.Errorf("%d: clipped dataset attribution: %s", w, view)
		}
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

func TestPendingFootprint(t *testing.T) {
	m := labBrowser(t)
	m.prefs.Advanced = true
	m.key("E")
	m.evidence.flag = "-D"
	m.evidence.data = &zfs.Evidence{Sharing: &sharing.Report{Empty: true, Tables: []sharing.Table{{
		Checksum: "sha256", Fast: true, Logged: true,
		Classes: []sharing.Class{{Name: "unique", Entries: 1, Total: &sharing.Sizes{Disk: 32768}}},
		Logs:    []sharing.Log{{Length: 4096, Entries: 1}, {Flushing: true}},
	}}}}
	m.panelLines()
	view := m.View()
	if !strings.Contains(view, "unflushed") || !strings.Contains(view, "32768") || !strings.Contains(view, "4096") || strings.Contains(view, "DDT · dedup") {
		t.Fatal(view)
	}
}

func TestUncreatedFDT(t *testing.T) {
	// Synthetic zfs-2.3.9 summaries, including a populated sibling table.
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	if err := os.WriteFile(filepath.Join(dir, "zdb"), []byte("#!/bin/sh\ncat ../sharing/testdata/2.3.9-$5.synthetic.txt\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, pool := range []string{"uncreated", "mixed"} {
		q := runner.Inspection{Pool: pool, GUID: "1000", Cache: "/lab/cache", Flag: "-D"}
		plan, err := q.PlanSharing("zfs-2.3.9", "1.00", "32768")
		if err != nil {
			t.Fatal(err)
		}
		r, next, err := plan.ReadSharing(t.Context(), runner.Local{})
		if err != nil {
			t.Error(pool, err)
			continue
		}
		m := &browser{width: 68}
		m.evidence.flag = "-D"
		m.evidence.data = &zfs.Evidence{Sharing: r}
		rows := strings.Join(m.sharingRows(), "\n")
		if !strings.Contains(rows, "no entries (logs not created)") || strings.Contains(rows, "unflushed") {
			t.Fatal(rows)
		}
		if pool == "uncreated" {
			if !r.Empty || r.Ratio != nil || next.CheckHistogram() == nil {
				t.Fatal(rows)
			}
			continue
		}
		if len(r.Tables) != 2 || r.Tables[1].Checksum != "sha512" || len(r.Tables[1].Classes) != 0 ||
			!strings.Contains(rows, "sha512") || next.CheckHistogram() != nil {
			t.Fatal(rows)
		}
		first := r.Tables[0]
		if first.Checksum != "sha256" || len(first.Classes) != 1 || first.Classes[0].Entries != 100 ||
			*first.Classes[0].Total != (sharing.Sizes{Disk: 32768, Fill: 16384}) ||
			first.Logs[0] != (sharing.Log{Length: 4096, TXG: 9, Entries: 10}) || r.Ratio.Dedup != "1.00" {
			t.Fatal(rows)
		}
	}
}

func TestExpiredHistogramRefresh(t *testing.T) {
	testExpiredRefresh(t, "d", "D", "136M", "rerun d")
}

func TestExpiredIntentRefresh(t *testing.T) {
	testExpiredRefresh(t, "z", "Z", "No per-type counts", "refresh z")
}

func logPanel(t *testing.T, zdb string, test func(*testing.T, *browser, func(string))) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	t.Setenv("LAB", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	for name, body := range map[string]string{
		"zpool": `case "$5" in guid) echo 1000;; cachefile) echo "$LAB/cache";; *) exit 1;; esac`,
		"zfs":   `case "$1" in version) echo zfs-2.2.2;; list) printf 'lab pool\t7\t12\tfilesystem\n';; esac`, "cache": "fixture",
		"zdb": zdb,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		m := newBrowser(t.Context(), zfs.Collector{Runner: runner.Local{}}, "")
		m.inv = &model.Inventory{Version: "zfs-2.2.2", Pools: []*model.Pool{{Name: "lab pool", GUID: "1000"}}}
		m.inv.Pools[0].Root = &model.Dataset{Name: "lab pool", Type: "filesystem", Props: model.Properties{"guid": {Value: "7"}}}
		m.prefs.Advanced, m.prefs.ShowZDB = true, true
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		press := func(k string) {
			if cmd := m.key(k); cmd != nil {
				for _, job := range cmd().(tea.BatchMsg) {
					m.Update(job())
				}
			}
		}
		test(t, m, press)
	})
}

func TestPartialHistoryNotCached(t *testing.T) {
	const script = `printf 'History:\n2025-01-01.00:00:00 zfs create private\n'
 if test -e "$LAB/refresh"; then
  printf '2025-01-02.00:00:00 zfs destroy private\n%4097s\n' ''
 else
  touch "$LAB/refresh"
 fi`
	logPanel(t, script, func(t *testing.T, m *browser, press func(string)) {
		for _, k := range []string{"E", "H"} {
			press(k)
		}
		if m.evidence.plan.Query.Flag != "history" {
			t.Fatal("H did not plan command history", m.notice)
		}
		for _, k := range []string{"I", "enter", "enter"} {
			press(k)
		}
		first := m.evidence.data
		if first == nil || len(first.Logs.Events) != 1 {
			t.Fatal("missing initial history", m.notice)
		}
		for _, k := range []string{"r", "enter", "enter"} {
			press(k)
		}
		if m.evidence.data != nil || !strings.Contains(m.notice, "incomplete") {
			t.Fatal("partial history displayed or not reported", m.notice)
		}
		press("H")
		press("I")
		if !m.evidence.cached || !m.evidence.data.At.Equal(first.At) || len(m.evidence.data.Logs.Events) != 1 {
			t.Fatal("partial read replaced good cache")
		}
	})
}

// An unexecuted -ii plan must not survive a failed replan and re-arm.
func TestExpiredIntentPlan(t *testing.T) {
	const script = `case "$4" in -i|-ii) printf 'Dataset lab pool [ZPL], ID 12, cr_txg 18, 1000, 5 objects\n';; *) exit 1;; esac`
	logPanel(t, script, func(t *testing.T, m *browser, press func(string)) {
		for _, k := range []string{"E", "z", "enter", "enter"} {
			press(k)
		}
		time.Sleep(time.Minute) // virtual time
		press("Z")              // shows the -ii plan; never executed
		if m.evidence.plan.Query.Flag != "-ii" || m.evidence.data != nil {
			t.Fatal(m.View())
		}
		time.Sleep(4*time.Minute + time.Second)
		press("r")
		press("enter")
		if m.evidence.armed {
			t.Fatal("armed expired -ii plan")
		}
	})
}

func testExpiredRefresh(t *testing.T, first, second, observation, notice string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	t.Setenv("LAB", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	for name, body := range map[string]string{
		"zpool": `case "$5" in guid) echo 1000;; cachefile) echo "$LAB/cache";; *) exit 1;; esac`,
		"zfs":   `case "$1" in version) echo zfs-2.2.2;; list) printf 'lab pool\t7\t12\tfilesystem\n';; esac`, "cache": "fixture",
		"zdb": `case "$4" in
 -i|-ii) printf 'Dataset lab pool [ZPL], ID 12, cr_txg 18, 1000, 5 objects\n';;
 -D) grep -E '^(DDT-|dedup =)' ../sharing/testdata/2.2.2-DD.txt;;
 -DD) cat ../sharing/testdata/2.2.2-DD.txt;; *) exit 1;; esac`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		m := newBrowser(t.Context(), zfs.Collector{Runner: runner.Local{}}, "")
		m.inv = &model.Inventory{Version: "zfs-2.2.2", Pools: []*model.Pool{{Name: "lab pool", GUID: "1000", Props: model.Properties{"dedupratio": {Value: "2.12"}}}}}
		m.inv.Pools[0].Root = &model.Dataset{Name: "lab pool", Type: "filesystem", Props: model.Properties{"guid": {Value: "7"}}}
		m.prefs.Advanced, m.prefs.ShowZDB = true, true
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		press := func(k string) {
			if cmd := m.key(k); cmd != nil {
				if k == "r" && !strings.Contains(m.View(), observation) {
					t.Error("lost previous result during refresh")
				}
				for _, job := range cmd().(tea.BatchMsg) {
					m.Update(job())
				}
			}
		}
		for _, k := range []string{"E", first, "enter", "enter"} {
			press(k)
		}
		time.Sleep(time.Minute) // virtual time
		for _, k := range []string{second, "enter", "enter"} {
			press(k)
		}
		before := m.evidence.data
		if before == nil || !strings.Contains(m.View(), observation) {
			t.Fatal(m.View())
		}
		time.Sleep(4*time.Minute + time.Second) // only the first read has expired
		press("r")
		if m.evidence.data != before || !strings.Contains(m.View(), observation) || !strings.Contains(m.View(), notice) {
			t.Fatal(m.View())
		}
		press("enter")
		if m.evidence.armed {
			t.Fatal("armed expired read")
		}
	})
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
