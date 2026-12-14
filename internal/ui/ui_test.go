package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/scan"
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
	if m.rows[0].dataset != other || m.rows[2].used != nil || m.selected() != d {
		t.Fatal("reverse lost focus or ranked unknown as zero")
	}
	m.key("n")
	if m.rows[1].dataset != unknown || m.selected() != d {
		t.Fatal("name sort lost focus")
	}
	m.key("right")
	if m.panel != "Properties" || !strings.Contains(m.View(), d.Name) {
		t.Error("leaf should open Properties")
	}
	m.key("?")
	m.key("i")
	if m.help || m.panel != "Properties" {
		t.Error("help toggled the underlying panel")
	}
	m.key("t")
	if m.panel != "Snapshots" {
		t.Error("did not switch to snapshots")
	}
	m.key("t")
	if m.panel != "" {
		t.Error("panel toggle")
	}
	m.key("i")
	m.key("R")
	refresh := m.active
	if m.key("q") != nil || m.panel != "" || refresh.Err() != nil || m.active != refresh {
		t.Error("closing panel interrupted refresh")
	}
	next := *m.inv
	m.finish(result{job: refresh, inventory: &next})
	if m.inv != &next || m.panel != "" {
		t.Error("refresh did not finish on list")
	}
	if m.selected() != d || m.dir != root.Name {
		t.Fatal("closing panel lost selection")
	}
	m.key("R")
	job := m.active
	if !strings.Contains(m.View(), "Media Files") || m.key("R") != nil {
		t.Error("refresh hid or replaced current work")
	}
	m.key("esc")
	m.finish(result{job: job, inventory: &model.Inventory{}})
	if m.active != nil || m.notice != "Refresh canceled" || m.selected() != d {
		t.Fatal("canceled refresh replaced the inventory")
	}
	m.key("g")
	if m.notice != "" {
		t.Error("sticky notice")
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

func TestOwnSpace(t *testing.T) {
	d := &model.Dataset{Name: "tank", Props: model.Properties{
		"usedbydataset": {Value: "130"}, "usedbysnapshots": {Value: "15"}, "usedbyrefreservation": {Value: "10"},
		"org.freenas:description": {Source: "inherited from pool", Value: "parent"},
	}}
	d.Children = []*model.Dataset{{Name: "tank/a", Props: model.Properties{"used": {Value: "8"}}}}
	m := newBrowser(t.Context(), zfs.Collector{}, d.Name)
	m.inv = &model.Inventory{Datasets: map[string]*model.Dataset{d.Name: d}}
	m.open(d.Name, "")
	if m.largest != 130 || len(m.rows) != 4 || m.focusID() != own || description(d) != "" {
		t.Fatal("wrong own allocation or inherited label")
	}
	m.key("j")
	m.key("S")
	m.key("enter")
	if m.panel != "Snapshots" || m.selected() != d {
		t.Fatal("snapshot part lost its parent across sort")
	}
}

func TestZeroSnapshotSpace(t *testing.T) {
	d := &model.Dataset{Name: "tank", Props: model.Properties{"usedbysnapshots": {Value: "0"}}}
	if len(directoryRows(d)) != 1 {
		t.Error("empty snapshot row")
	}
	d.Snapshots = []*model.Snapshot{{}}
	if len(directoryRows(d)) != 2 {
		t.Error("hid existing snapshots with zero allocation")
	}
}

func TestTinyStack(t *testing.T) {
	// tank/Media Files: a little local metadata, almost all space in children.
	s := analyze.Breakdown(model.Properties{
		"used": {Value: "52746240"}, "usedbydataset": {Value: "98304"},
		"usedbychildren": {Value: "52647936"}, "usedbysnapshots": {Value: "0"}, "usedbyrefreservation": {Value: "0"},
	})
	for _, cols := range []int{80, 120} {
		if got := stack(s, 1092616192, barWidth(cols)); !strings.Contains(got, "▒") || strings.Contains(got, "█") {
			t.Errorf("%d columns: %q", cols, got)
		}
	}
}

func TestColumns(t *testing.T) {
	if got := nameCell("friendly", "pool-id", "", 8, false); got != "friendly" {
		t.Errorf("clipped exact fit: %q", got)
	}
	m := newBrowser(t.Context(), zfs.Collector{}, "")
	m.height = 16
	m.key("?")
	if lipgloss.Height(m.View()) > 16 {
		t.Error("help overflow")
	}
	if m.classSize(nil, "logs") != "?" || m.classSize(map[string]*int64{"normal": nil}, "logs") != "—" || m.classSize(map[string]*int64{"logs": nil}, "logs") != "?" {
		t.Error("missing class and missing reading conflated")
	}
	if m.propertyValue(model.Properties{"origin": {Value: "-"}}, "origin") != "-" || m.propertyValue(nil, "origin") != "?" {
		t.Error("missing property conflated with not applicable")
	}
	vol := &model.Dataset{Type: "volume"}
	if m.limit(vol, "quota") != "—" || m.limit(vol, "refquota") != "—" || m.limit(vol, "reservation") != "?" {
		t.Error("wrong zvol limits")
	}
	narrow := m.snapshotFields(nil, analyze.Point{}, 80)
	wide := m.snapshotFields(nil, analyze.Point{}, 200)
	if strings.Contains(narrow, "WRITTEN") || !strings.Contains(wide, "WRITTEN") || !strings.Contains(narrow, "RECLAIM") {
		t.Fatal(narrow, wide)
	}
	missing := m.snapshotFields(&model.Snapshot{}, analyze.Point{}, 200)
	if strings.Contains(missing, "0") || !strings.Contains(missing, "?") {
		t.Fatal(missing)
	}
	name := nameCell("TV Shows", "TV Shows", "long description with spaces\n\x1b[2J", 28, false)
	if lipgloss.Width(name) != 28 || !strings.Contains(name, "…") || strings.ContainsAny(name, "\n\r") || strings.Contains(name, "\x1b[2J") {
		t.Fatalf("unsafe comment %q", name)
	}
}

func TestLabReclaim(t *testing.T) {
	r, err := runner.NewReplay("../../testdata/lab-zfs-2.2.2/report", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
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
	// Find the pool by name; the lab inventory also contains a spaced pool.
	for range m.inv.Pools {
		if d := m.selected(); d != nil && d.Name == "tank" {
			break
		}
		m.key("j")
	}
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
	for _, width := range []int{68, 72, 79, 80, 200} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		lines := strings.Split(m.View(), "\n")
		if !strings.Contains(lines[2], "Δ SPACE") || !strings.Contains(lines[23], "? help") || !strings.Contains(lines[23], "q close") {
			t.Errorf("clipped controls at %d: %s / %s", width, lines[2], lines[23])
		}
		for _, line := range lines {
			if lipgloss.Width(line) > width {
				t.Fatalf("line wider than %d: %q", width, line)
			}
		}
	}

	// Sorting is visual only: measurements still refer to creation order.
	m.key("h")
	if m.index(0) != 3 || m.index(1) != 1 {
		t.Fatal("held sort lost marginal attribution")
	}
	m.key("h")
	target := func(input string) {
		m.key("T")
		for _, ch := range input {
			m.key(string(ch))
		}
		complete(m.key("enter"))
	}
	complete(m.key("x"))
	if m.progress.calls.Load() != 0 || m.progress.cached.Load() != 4 {
		t.Error("exact curve repeated prefix dry runs")
	}
	target("500MiB")
	if m.curve.Minimum == nil || m.curve.Minimum.N != 4 || m.progress.calls.Load() != 0 {
		t.Fatal("wrong target or uncached curve")
	}
	m.key("c")
	if m.command != "tank/snaptest2@s1%s4" {
		t.Fatal(m.command)
	}
	m.key("esc")
	target("700MiB")
	if m.curve.Minimum != nil || !strings.Contains(m.curve.Blocker, "@s5") || !strings.Contains(m.curve.Blocker, "[keep]") {
		t.Fatalf("%+v", m.curve)
	}
	m.key("c")
	if m.modal != "" {
		t.Fatal("offered an unreachable target")
	}
	m.key("g")
	m.key("j")
	m.key("v")
	m.key("j")
	m.key("j")
	complete(m.key("enter"))
	if m.freed == nil || *m.freed != 419512320 || m.progress.calls.Load() != 1 {
		t.Fatal("expected one s2 through s4 dry run")
	}
	complete(m.key("enter"))
	if m.progress.calls.Load() != 0 {
		t.Fatal("repeated range was not cached")
	}
	m.key("c")
	var out bytes.Buffer
	m.output = serialized(&out)
	t.Setenv("TERM", "xterm")
	m.key("y")()
	if out.String() != ansi.SetSystemClipboard("zfs destroy tank/snaptest2@s2%s4") {
		t.Error("clipboard range changed")
	}
	m.key("esc")
	m.key("k")
	m.key(" ")
	if m.key("enter") != nil || m.freed != nil {
		t.Fatal("measured disjoint snapshots")
	}
	complete(m.key("R"))
	target("500MiB")
	if m.progress.calls.Load() == 0 {
		t.Error("refresh retained old reclaim results")
	}
	m.key("q")
	m.prefs.Advanced = true
	if m.key("T") != nil || !strings.Contains(m.View(), "200.01 MiB") || !strings.Contains(m.View(), "[hold 1]") {
		t.Fatal(m.View())
	}
}

func TestTargetAndRange(t *testing.T) {
	for text, want := range map[string]int64{"50G": 50 << 30, "avail+20GiB": 20 << 30, "10%": 11, "12.5%": 13, "100%": 101} {
		if n, err := parseTarget(text, new(int64(101))); err != nil || n != want {
			t.Errorf("%s: %d %v", text, n, err)
		}
	}
	for _, s := range []string{"0", "-1", "101%", "avail+", "1e6%", "avail+10%"} {
		if _, err := parseTarget(s, new(int64(101))); err == nil {
			t.Error("accepted", s)
		}
	}
	if _, err := parseTarget("50%", nil); err == nil {
		t.Fatal("unknown space treated as zero")
	}
	if r, ok := contiguous(map[int]bool{3: true, 2: true, 4: true}); !ok || r != (span{2, 4}) {
		t.Fatal(r)
	}
	if _, ok := contiguous(map[int]bool{2: true, 4: true}); ok {
		t.Fatal("gap collapsed")
	}
}

func TestExactGuard(t *testing.T) {
	d := &model.Dataset{Name: "tank"}
	for range 201 {
		d.Snapshots = append(d.Snapshots, &model.Snapshot{UserRefs: new(int64)})
	}
	m := newBrowser(t.Context(), zfs.Collector{}, d.Name)
	m.inv = &model.Inventory{Datasets: map[string]*model.Dataset{d.Name: d}}
	m.latency = time.Second
	m.setPanel("Snapshots")
	if cmd := m.key("x"); cmd != nil || m.active != nil || !strings.Contains(m.View(), "201 dry runs") || !strings.Contains(m.View(), "3m21s") {
		t.Fatal("missing confirmation or estimate")
	}
	m.key("esc")
	if m.exact || m.active != nil {
		t.Error("ran canceled request")
	}
	m.key("x")
	if m.key("y") == nil || !m.exact || m.progress.planned != 201 {
		t.Error("lost confirmed request")
	}
	m.key("esc")
	m.exact = false
	*d.Snapshots[200].UserRefs = 1
	if m.key("x") == nil || m.modal != "" || m.progress.planned != 200 {
		t.Error("guard counted blocked snapshots")
	}
	m.key("esc")
}

func TestCommandTarget(t *testing.T) {
	word, err := report.DestroyTarget("lab pool/My Data", "snap one", "snap two")
	if err != nil || word != "'lab pool/My Data@snap one%snap two'" {
		t.Fatal(word, err)
	}
	word, err = report.DestroyTarget("tank", "a", "a")
	if err != nil || word != "tank@a" {
		t.Fatal(word, err)
	}
	for _, bad := range []string{"a%b", "a;echo", "a\n", "a@b"} {
		if _, err := report.DestroyTarget("tank", bad, "b"); err == nil {
			t.Error("unsafe target", bad)
		}
	}
}

func TestClipboardDuringRender(t *testing.T) {
	t.Setenv("TERM", "xterm")
	var out bytes.Buffer
	m := newBrowser(t.Context(), zfs.Collector{}, "")
	m.output = serialized(&out)
	m.modal, m.command = "command", "tank@s1%s2"
	copyCmd := m.key("y")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			_, _ = m.output.Write([]byte("frame"))
		}
	}()
	for range 100 {
		copyCmd()
	}
	<-done
	if strings.Count(out.String(), ansi.SetSystemClipboard("zfs destroy tank@s1%s2")) != 100 {
		t.Fatal("clipboard writes interleaved")
	}
}

func TestRangeTXG(t *testing.T) {
	replay, err := runner.NewReplay("../../testdata/lab-zfs-2.2.2/report", false)
	if err != nil {
		t.Fatal(err)
	}
	c := zfs.Collector{Runner: replay}
	inv, err := c.Collect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	d := inv.Datasets["tank/snaptest2"]
	m := newBrowser(t.Context(), c, d.Name)
	m.inv = inv
	m.setPanel("Snapshots")
	r := span{0, 1}
	m.marked = &r
	m.marks = map[int]bool{0: true, 1: true}
	m.freed = new(int64)
	// s5 is held and outside the highlighted slice. Its true TXG might
	// be inside the range or equal to its endpoint.
	for _, txg := range []*int64{nil, d.Snapshots[1].CreateTXG} {
		d.Snapshots[4].CreateTXG = txg
		d.Snapshots[4].Clones = []string{"tank/clone"}
		p := &progress{}
		got := m.cache.measure(t.Context(), c, d, analyze.Options{}, &r, p)
		if txg != nil && (got.err == nil || !strings.Contains(got.err.Error(), "clones: tank/clone; 1 user hold [keep]")) {
			t.Error("missed held snapshot at endpoint TXG")
		}
		if got.err == nil || p.calls.Load() != 0 {
			t.Error("measured an unsafe TXG interval")
		}
		m.preview()
		if m.modal != "" {
			t.Error("offered unsafe command")
		}
	}
}

func TestShiftExtension(t *testing.T) {
	d := &model.Dataset{Name: "tank", Snapshots: []*model.Snapshot{{}, {}, {}, {}}}
	m := newBrowser(t.Context(), zfs.Collector{}, d.Name)
	m.inv = &model.Inventory{Datasets: map[string]*model.Dataset{d.Name: d}}
	m.setPanel("Snapshots")
	m.key("shift+down")
	m.key("shift+down")
	m.key("j")
	if r, ok := contiguous(m.marks); !ok || r != (span{0, 2}) {
		t.Error("plain move changed marks", m.marks)
	}
	m.key("v")
	m.key("k")
	if r, ok := contiguous(m.marks); !ok || r != (span{2, 3}) {
		t.Error("visual mode lost its anchor", m.marks)
	}
}

func TestRangeIdentity(t *testing.T) {
	d := &model.Dataset{Name: "tank", Snapshots: []*model.Snapshot{
		{Bookmark: model.Bookmark{GUID: "10"}}, {Bookmark: model.Bookmark{GUID: "11"}},
	}}
	r := span{0, 1}
	key, ok := keyFor(d, r)
	if !ok {
		t.Fatal("valid GUID range not cacheable")
	}
	d.Snapshots[1].GUID = "12"
	if other, _ := keyFor(d, r); key == other {
		t.Fatal("replacement snapshot inherited a cached result")
	}
	d.Snapshots[0].GUID = "-"
	if _, ok := keyFor(d, r); ok {
		t.Fatal("cached unknown identity")
	}
}

func BenchmarkBrowse(b *testing.B) {
	root := &model.Dataset{Name: "tank"}
	for n := range 10000 {
		root.Children = append(root.Children, &model.Dataset{Name: fmt.Sprintf("tank/d%05d", n), Props: model.Properties{
			"used": {Value: fmt.Sprint(n * 7919 % 10000)}, "usedbysnapshots": {Value: fmt.Sprint(n % 17)}, "compressratio": {Value: "1.25"},
		}})
	}
	for n := range 50000 {
		root.Snapshots = append(root.Snapshots, &model.Snapshot{Bookmark: model.Bookmark{Name: fmt.Sprintf("tank@s%d", n)}})
	}
	m := newBrowser(b.Context(), zfs.Collector{}, root.Name)
	m.inv = &model.Inventory{Datasets: map[string]*model.Dataset{root.Name: root}}
	m.open(root.Name, "")
	b.Run("Open10k", func(b *testing.B) {
		for b.Loop() {
			m.open(root.Name, "")
		}
	})
	b.Run("Resort10k", func(b *testing.B) {
		for b.Loop() {
			m.key("s")
		}
	})
	b.Run("Ancestry50k", func(b *testing.B) {
		for b.Loop() {
			ancestryLines(m.inv, root, false, false)
		}
	})
}

func TestFiles(t *testing.T) {
	d := &model.Dataset{Name: "tank/fs", Type: "filesystem", Props: model.Properties{"guid": {Value: "12"}, "mounted": {Value: "yes"}, "mountpoint": {Value: "/mnt/fs"}}}
	m := newBrowser(t.Context(), zfs.Collector{}, d.Name)
	m.inv = &model.Inventory{Datasets: map[string]*model.Dataset{d.Name: d}}
	m.open(d.Name, own)
	p := scan.Plan{Dataset: d.Name, GUID: "12", Mount: "/mnt/fs", Referenced: new(int64(51 << 30))}
	p.Argv, _ = runner.Find("Linux", p.Mount)
	m.setPanel("Files")
	m.files.plan = p
	m.cacheFiles(&scan.Tree{Plan: p, Incomplete: true, Root: &scan.Node{Dir: true}})
	if m.scans[p.GUID] != nil {
		t.Fatal("cached incomplete scan")
	}
	if m.key("enter") != nil || !m.files.armed {
		t.Fatal("large scan not gated")
	}
	m.key("esc")
	child := &scan.Node{Name: "- λ\n\xff", Dir: true, Apparent: 999}
	m.cacheFiles(&scan.Tree{Plan: p, Root: &scan.Node{Dir: true, Children: []*scan.Node{child, {Name: "allocated", Allocated: 256}}}})
	if m.key("enter") != nil || m.files.dir == nil || m.files.dir.Children[0] == child {
		t.Fatal("not using allocated order or cache")
	}
	m.key("a")
	m.key("j")
	m.key("enter")
	if m.files.dir != child || !strings.Contains(m.View(), `- λ\n\xff`) {
		t.Fatal(m.View())
	}
	m.key("enter")
	if m.detail.at != 1 || m.files.dir == child {
		t.Fatal(".. lost focus")
	}
	m.key("q")
	d.Props["guid"] = model.Property{Value: "13"}
	if m.key("enter") == nil || m.files.tree != nil {
		t.Fatal("reused stale dataset")
	}
	m.key("esc")
}

func labBrowser(t *testing.T) *browser {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	r, err := runner.NewReplay("../../testdata/lab-zfs-2.2.2/report", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	c := zfs.Collector{Runner: r}
	m := newBrowser(t.Context(), c, "")
	m.inv, err = c.Collect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	m.open("", "tank")
	return m
}

// Pin the original terminal bytes, including spacing, column breakpoints and hints.
func TestDefaultScreens(t *testing.T) {
	// Lip Gloss styles and help text are initialized before tests run.
	// Pin color detection before package initialization, even on a TTY.
	if os.Getenv("NO_COLOR") != "1" || os.Getenv("CLICOLOR_FORCE") != "0" {
		t.Setenv("NO_COLOR", "1")
		t.Setenv("CLICOLOR_FORCE", "0")
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDefaultScreens$", "-test.v")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("default screens: %v\n%s", err, out)
		}
		t.Logf("%s", out)
		return
	}
	m := labBrowser(t)
	m.loadPreferences()
	h := sha256.New()
	for _, w := range []int{80, 120} {
		m.width = w
		m.open("", "tank")
		fmt.Fprint(h, m.View())
		m.open("tank", "")
		fmt.Fprint(h, m.View())
		m.key("?")
		fmt.Fprint(h, m.View())
		m.key("?")
	}
	got := fmt.Sprintf("%x", h.Sum(nil))
	t.Logf("default screens SHA-256: %s", got)
	if got != "d93933f2f7bd17fb7914454aef39eaff4689414ea57a98aa16e4e961ba66bc95" {
		t.Fatalf("default layout changed: %s", got)
	}
}

func TestSetup(t *testing.T) {
	m := labBrowser(t)
	file := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "ncdu-zfs", "config")
	keys := func(steps ...string) {
		t.Helper()
		for _, k := range steps {
			if m.key(k) != nil {
				t.Fatalf("unexpected command for %s", k)
			}
		}
	}
	keys("W", "V", "T", "B", "f2", " ", "esc")
	if m.prefs.Advanced || m.panel != "" {
		t.Fatal("advanced view before opt-in")
	}
	keys("f2", " ", "down", " ", "down", " ", "down", " ", "down", "+", "right", " ", "enter")
	keys("M", "B", "W")
	if m.panel != "" || !m.prefs.Advanced || strings.Contains(m.View(), "M metadata") || m.size(new(int64(1024))) != "1.02 kB" {
		t.Fatal(m.View())
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("implicit save")
	}
	keys("f2", "left", " ", "d", "end", "-", "up", " ", "s")
	if m.setup != nil {
		t.Fatal(m.setup.message)
	}
	p, err := loadConfig()
	if err != nil || !reflect.DeepEqual(p, m.prefs) || p.Theme != "dark" || p.Refresh != 6 {
		t.Fatal(p, err)
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	m.open("tank", "")
	if strings.Contains(strings.Split(m.View(), "\n")[2], "TYPE") {
		t.Fatal("hidden column")
	}
	original, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{
		"{",
		strings.Replace(string(original), `"version": 1`, `"version": 2`, 1),
		strings.Replace(string(original), `"version": 1`, `"version": 1,"version":1`, 1),
	} {
		if err := os.WriteFile(file, []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		m.loadPreferences()
		if m.configError == "" || m.prefs.Advanced || m.prefs.ShowZDB {
			t.Fatal("invalid config accepted")
		}
		keys("f2", "s")
		if m.setup == nil {
			t.Fatal("overwrote invalid config")
		}
		keys("esc")
		if got, err := os.ReadFile(file); err != nil || string(got) != input {
			t.Fatal("changed invalid config", err)
		}
	}
}

func TestLayoutEvidence(t *testing.T) {
	m := labBrowser(t)
	m.prefs.Advanced = true
	p := m.selectedPool()
	c := analyze.NormalCapacity(p)
	// 32 data sectors + 16 parity; floor(131072 / 384) = 341.
	if c == nil || *c != (analyze.Capacity{
		Raw: 51508150272, Top: 51002736640, Deflated: 33968619520,
		Parity: 17000912213, Padding: 0, Slop: 1061519360,
	}) || *analyze.PoolGap(p) != 149092736 {
		t.Fatalf("tank: %+v", c)
	}
	vol := analyze.Breakdown(m.inv.Datasets["tank/vol-thick"].Props)
	if *vol.Reservation != 1092558848 || *vol.Gap != 0 {
		t.Fatal(vol)
	}
	for _, width := range []int{80, 120} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		for key, words := range map[string][]string{
			"f2": {"Setup"}, "W": {"parity", "refreservation", "slop"},
			"V": {"raidz1-0", "special", "mirror-1", "logs"}, "T": {"HELD"},
		} {
			if m.key(key) != nil {
				t.Fatalf("%s launched a command", key)
			}
			v := m.View()
			for _, word := range words {
				if !strings.Contains(v, word) {
					t.Fatal(v)
				}
			}
			if lipgloss.Width(v) > width || lipgloss.Height(v) > 24 {
				t.Fatal(v)
			}
			m.Update(tea.WindowSizeMsg{Width: 15, Height: 5})
			m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
			m.key("esc")
		}
	}
	for _, pool := range m.inv.Pools {
		if strings.HasPrefix(pool.Name, "qs-") {
			pool.Vdevs = append(pool.Vdevs,
				&model.Vdev{Class: "cache", Name: "read-cache", Allocated: new(int64(9))},
				&model.Vdev{Class: "spare", Name: "replacement", Health: "AVAIL"})
			m.open("", pool.Name)
			m.key("V")
			v := m.View()
			if !strings.Contains(v, "qs.img") || !strings.Contains(v, "read-cache") || !strings.Contains(v, "AVAIL") ||
				analyze.NormalCapacity(pool).Top != 2013265920 {
				t.Fatal(v)
			}
			return
		}
	}
	t.Fatal("missing QS-shaped pool")
}

func TestWaterfallDelegatedChild(t *testing.T) {
	m := labBrowser(t)
	m.prefs.Advanced = true
	m.selectedPool().Root = nil
	delete(m.inv.Datasets, "tank")
	m.open("tank/home/alice", "")
	m.key("W")
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "tank/home/alice") || !strings.Contains(strings.Join(strings.Fields(view), " "), "Root USED ? ? ALLOC − root USED ?") {
		t.Fatal(view)
	}
}

func TestTopologyWithoutRoot(t *testing.T) {
	m := labBrowser(t)
	m.prefs.Advanced = true
	p := m.selectedPool()
	p.Root = nil
	p.Health = "FAULTED"
	for _, key := range []string{"W", "T", "B"} {
		if m.key(key) != nil || m.panel != "" {
			t.Fatalf("opened %s without a dataset", key)
		}
	}
	m.key("V")
	if v := m.View(); !strings.Contains(v, "Vdev topology  /  tank") || !strings.Contains(v, "raidz1-0") {
		t.Fatal(v)
	}
}

func TestDatasetNameGutter(t *testing.T) {
	m := labBrowser(t)
	m.prefs.Columns.Datasets = []string{"name", "used", "refer", "snap", "comp", "type"}
	m.selectedPool().Root.Children = []*model.Dataset{{
		Name:  "tank/" + strings.Repeat("x", 100),
		Props: model.Properties{"used": {Value: "1073731338"}},
	}}
	m.open("tank", "")
	for _, w := range []int{80, 120} {
		m.width = w
		if v := ansi.Strip(m.View()); !strings.Contains(v, "… 1023.99 MiB ") {
			t.Errorf("%d: missing gutter around full-width USED: %s", w, v)
		}
	}
}

func TestTopologyHealthColumn(t *testing.T) {
	m := labBrowser(t)
	m.prefs.Advanced = true
	m.key("V")
	for _, w := range []int{80, 120} {
		m.Update(tea.WindowSizeMsg{Width: w, Height: 24})
		rows := strings.Split(ansi.Strip(m.View()), "\n")
		column := func(line, label string) int {
			left, _, ok := strings.Cut(line, label)
			if !ok {
				t.Fatalf("no %s in %s", label, line)
			}
			return lipgloss.Width(left)
		}
		want := column(rows[2], "HEALTH")
		for _, row := range rows[3:5] {
			if got := column(row, "ONLINE"); got != want {
				t.Errorf("%d: ONLINE at %d, HEALTH at %d", w, got, want)
			}
		}
	}
}

func TestWaterfallEmptyDataset(t *testing.T) {
	m := labBrowser(t)
	p := m.selectedPool()
	d := p.Root
	for _, k := range []string{"used", "usedbydataset", "usedbychildren", "usedbysnapshots", "usedbyrefreservation"} {
		d.Props[k] = model.Property{Value: "0"}
	}
	rows := func() string { return ansi.Strip(strings.Join(m.waterfall(p, d), "\n")) }
	if got := strings.Count(rows(), "0 B   ·"); got != 6 {
		t.Errorf("got %d empty bars, want root, USED and four partitions", got)
	}
	delete(d.Props, "usedbychildren")
	if strings.Count(rows(), "0 B   ·") != 2 {
		t.Fatal("stacked an incomplete partition")
	}
}

func TestBlockBandUpperBound(t *testing.T) {
	m := labBrowser(t)
	d := m.selected()
	m.meta.data = &report.MetadataReport{Blocks: &zfs.ZDB{Histogram: []zfs.Bucket{{Size: 128 << 10}}}}
	for _, limit := range []int{128 << 10, 256 << 10, 1 << 20} {
		d.Props["special_small_blocks"] = model.Property{Value: fmt.Sprint(limit)}
		if marked := strings.HasPrefix(m.blockBands(d)[0], "▶"); marked != (limit == 128<<10) {
			t.Errorf("threshold %d: last bin marked=%v", limit, marked)
		}
	}
}

func TestMeterRates(t *testing.T) {
	pair := func(h, m int64) map[string]int64 { return map[string]int64{"hits": h, "misses": m} }
	a := pair(100, 40)
	if hitRate(a, pair(103, 41), "") != 75 {
		t.Fatal("not an interval rate")
	}
	for _, b := range []map[string]int64{nil, a, pair(1, 43), pair(150, 1)} {
		if !math.IsNaN(hitRate(a, b, "")) {
			t.Fatal("reset, missing or idle is not a rate")
		}
	}
	var s subscription
	for i := int64(1); i <= 250; i++ {
		s.updateTXGs([]zfs.TXG{{ID: i, Birth: i, Dirty: i}})
	}
	s.updateTXGs([]zfs.TXG{{ID: 250, Birth: 250}})
	if len(s.txgs) != 120 || s.trends[0].recent(119) != 131 || s.trends[0].recent(0) != 250 {
		t.Fatal("ring or deduplication")
	}
	s.updateTXGs([]zfs.TXG{{ID: 253, Birth: 253}})
	if !math.IsNaN(s.trends[0].recent(1)) {
		t.Fatal("missing history gap")
	}
	s.updateTXGs([]zfs.TXG{{ID: 2, Birth: 9}})
	if len(s.txgs) != 1 || !math.IsNaN(s.trends[0].recent(1)) {
		t.Fatal("mixed imports")
	}
}

type blockedMeter struct{ calls int }

func (r *blockedMeter) Run(ctx context.Context, a []string) (runner.Result, error) {
	r.calls++
	<-ctx.Done()
	return runner.Result{}, ctx.Err()
}

func TestMeterLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := new(blockedMeter)
		m := newBrowser(t.Context(), zfs.Collector{Runner: r}, "")
		m.inv = &model.Inventory{Pools: []*model.Pool{{Name: "lab pool", GUID: "1"}}}
		m.prefs.Live = true
		m.prefs.Refresh = 1
		key := func(k string) tea.Cmd {
			_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
			return cmd
		}
		if key("L") != nil || m.panel != "" {
			t.Fatal("started while advanced off")
		}
		m.prefs.Advanced = true
		m.prefs.Live = false
		if key("L") != nil || m.panel != "" {
			t.Fatal("started while live off")
		}
		m.prefs.Live = true
		// Run the actual timer and slow runner independently, as Bubble Tea does.
		start := key("L")().(tea.BatchMsg)[1]().(tea.BatchMsg)
		old := m.live.current
		result := make(chan tea.Msg, 1)
		go func() { result <- start[1]() }()
		synctest.Wait()
		timer := start[0]
		for range 3 {
			_, timer = m.Update(timer())
		}
		if old.skipped != 3 || r.calls != 1 || !old.busy {
			t.Fatal(old.skipped, r.calls)
		}
		key("q")
		synctest.Wait()
		if old.ctx.Err() == nil || timer() != nil || m.live.current != nil || len(m.idle) != 1 {
			t.Fatal("did not cancel and drain")
		}
		m.Update(<-result)
		if _, cmd := m.Update(meterTick{old}); cmd != nil || r.calls != 1 {
			t.Fatal("late result rearmed polling")
		}
		key("L")
		m.Update(reading{s: old, sample: zfs.MeterSample{Counters: map[string]int64{"size": 100}}})
		if !m.live.current.at.IsZero() {
			t.Fatal("displayed stale sample")
		}
		m.Update(tea.BlurMsg{})
		if m.live.current != nil {
			t.Fatal("polling on blur")
		}
		m.Update(tea.FocusMsg{})
		m.Update(tea.SuspendMsg{})
		if m.live.current != nil {
			t.Fatal("polling while suspended")
		}
		m.Update(tea.ResumeMsg{})
		if m.live.current == nil {
			t.Fatal("did not resume")
		}
		m.Update(tea.WindowSizeMsg{Width: 40, Height: 5})
		if m.live.current != nil {
			t.Fatal("polling hidden card")
		}
		key("q")
		m.metadata.Replay = true
		key("L")
		if m.live.current != nil || r.calls != 1 {
			t.Fatal("poll in replay")
		}
	})
}

func TestMeterCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newBrowser(t.Context(), zfs.Collector{}, "")
		m.inv = &model.Inventory{Pools: []*model.Pool{{Name: "tank", GUID: "1"}}}
		m.prefs.Advanced, m.prefs.Live, m.prefs.Refresh = true, true, 1
		m.setPanel("Live")
		m.live.feed = zfs.Waits
		m.syncLive()
		s := m.live.current
		if !s.busy || m.pollPeriod() != 10*time.Second {
			t.Fatal("histogram cadence")
		}
		m.receive(reading{s: s, err: context.DeadlineExceeded})
		m.setPanel("")
		m.setPanel("Live")
		m.syncLive()
		s = m.live.current
		time.Sleep(59 * time.Second)
		m.nextPoll(s)
		if s.busy {
			t.Fatal("reopen bypassed failure backoff")
		}
		time.Sleep(time.Second)
		m.nextPoll(s)
		if !s.busy {
			t.Fatal("did not retry")
		}
		m.prefs.Advanced = false
		m.syncLive()
		if s.ctx.Err() == nil || m.live.current != nil {
			t.Fatal("advanced disabled but not canceled")
		}
	})
}

func liveBrowser(t *testing.T, feed zfs.Feed) *browser {
	t.Helper()
	m := newBrowser(t.Context(), zfs.Collector{}, "")
	m.inv = &model.Inventory{Pools: []*model.Pool{{Name: "tank", GUID: "1"}}}
	m.prefs.Advanced, m.prefs.Live, m.prefs.Refresh = true, true, 1
	m.setPanel("Live")
	m.live.feed = feed
	m.syncLive()
	t.Cleanup(m.unsubscribe)
	return m
}

func TestMeterStaleCounters(t *testing.T) {
	for _, f := range []zfs.Feed{zfs.ARC, zfs.Trim} {
		for _, err := range []error{context.DeadlineExceeded, errSkipped} {
			m := liveBrowser(t, f)
			s := m.live.current
			first := zfs.MeterSample{Counters: map[string]int64{"size": 1 << 20, "trim_bytes_written": 1 << 20, "hits": 10, "misses": 2}}
			m.receive(reading{s: s, sample: first})
			at := s.at
			m.receive(reading{s: s, err: err})
			if v := m.View(); !s.at.Equal(at) || !strings.Contains(v, "last sample stale") || !strings.Contains(v, "1.00 MiB") {
				t.Errorf("lost stale counters: feed %d, %v", f, err)
			}
			m.receive(reading{s: s, sample: zfs.MeterSample{Counters: map[string]int64{"hits": 12, "misses": 3}}})
			if f == zfs.ARC && !math.IsNaN(s.trends[0].recent(0)) {
				t.Fatal("rate crossed a gap")
			}
		}
	}
}

func TestMeterRecordFailureStops(t *testing.T) {
	m := liveBrowser(t, zfs.ARC)
	s := m.live.current
	m.receive(reading{s: s, err: fmt.Errorf("%w: %w", runner.ErrRecord, fmt.Errorf("no space left on device"))})
	if s.ctx.Err() == nil || m.nextPoll(s) != nil {
		t.Fatal("polling continued after a recording failure")
	}
	if v := m.View(); !strings.Contains(v, "recording failed") || !strings.Contains(v, "no space left on device") {
		t.Fatal("recording failure hidden")
	}
	if m.syncLive() != nil || m.live.current != s {
		t.Fatal("stopped subscription restarted without a change")
	}
}

func TestMeterIOCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, feed := range []zfs.Feed{zfs.IO, zfs.Latency, zfs.Queues, zfs.Requests, zfs.Waits} {
			m := liveBrowser(t, feed)
			s := m.live.current
			width := map[zfs.Feed]int{zfs.IO: 6, zfs.Latency: 17, zfs.Queues: 20, zfs.Requests: 15, zfs.Waits: 12}[feed]
			sample := zfs.MeterSample{Devices: []zfs.IODevice{{Name: "tank", Rows: [][]int64{make([]int64, width)}}}}
			for range 2 {
				time.Sleep(time.Second)
				m.nextPoll(s) // OpenZFS is still sleeping or returning data.
				time.Sleep(70 * time.Millisecond)
				m.receive(reading{s: s, sample: sample, elapsed: 1070 * time.Millisecond})
				wait := 2 * time.Second
				if feed == zfs.Requests || feed == zfs.Waits {
					wait = 10 * time.Second
				}
				time.Sleep(wait - 1070*time.Millisecond + time.Millisecond)
				m.nextPoll(s)
				if !s.busy {
					t.Error("missed next interval", feed)
				}
			}
			if s.skipped != 0 || feed <= zfs.Queues && (s.trends[0].n != 2 || math.IsNaN(s.trends[0].recent(1))) {
				t.Errorf("feed %d: skipped %d, history %d", feed, s.skipped, s.trends[0].n)
			}
			if feed >= zfs.Requests && m.pollPeriod() < 10*time.Second {
				t.Fatal("lost histogram floor")
			}
		}
	})
}

func TestMeterPoolAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := liveBrowser(t, zfs.Maintenance)
		s := m.live.current
		m.receive(reading{s: s, err: errSkipped})
		time.Sleep(time.Second)
		m.nextPoll(s)
		if !s.busy {
			t.Error("charged 15 seconds for skipped worker")
		}
		m = liveBrowser(t, zfs.TXGs)
		m.receive(reading{s: m.live.current, err: context.DeadlineExceeded})
		m.setPanel("")
		m.inv.Pools[0].GUID = "2"
		m.setPanel("Live")
		m.syncLive()
		s = m.live.current
		if s.busy {
			t.Error("pool switch bypassed host minimum")
		}
		time.Sleep(time.Second)
		m.nextPoll(s)
		if !s.busy {
			t.Error("backoff leaked to replacement pool")
		}
	})
}

func TestMeterARCOverTarget(t *testing.T) {
	m := liveBrowser(t, zfs.ARC)
	sample := zfs.MeterSample{Counters: map[string]int64{
		"size": 4500000000, "c_max": 4163481600, "mru_size": 4600000000,
	}}
	m.receive(reading{s: m.live.current, sample: sample})
	for _, i := range []int{1, 3} {
		if line := ansi.Strip(m.lines[i]); !strings.HasSuffix(line, strings.Repeat("█", 45)) {
			t.Errorf("overshoot: %s", line)
		}
	}
	if !strings.Contains(m.lines[1], "4.19 GiB") || !strings.Contains(m.lines[4], "?") {
		t.Fatal("clamped raw value or invented missing MFU")
	}
}

type lazyRunner struct {
	mu           sync.Mutex
	seen         []string
	drift        string // "", "guid", "type", "origin", "promote", "pre-restore", "post-drift", "aba", "transport"
	idCalls      int
	snapsPayload string
	snapsByDS    map[string]string
}

func (l *lazyRunner) Run(_ context.Context, a []string) (runner.Result, error) {
	cmd := strings.Join(a, " ")
	l.mu.Lock()
	l.seen = append(l.seen, cmd)
	drift := l.drift
	snapOut := l.snapsPayload
	var dsSnapOut string
	var hasDSSnap bool
	if strings.HasPrefix(cmd, "zfs list -Hp -t snapshot -d 1") && l.snapsByDS != nil {
		dsSnapOut, hasDSSnap = l.snapsByDS[a[len(a)-1]]
	}
	var idCall int
	if strings.HasPrefix(cmd, "zfs list -Hp -d 0 -o name,type,guid,origin ") {
		l.idCalls++
		idCall = l.idCalls
	}
	l.mu.Unlock()
	ok := func(s string) (runner.Result, error) { return runner.Result{Stdout: []byte(s)}, nil }
	switch {
	case strings.HasPrefix(cmd, "zpool list -Hp"):
		return ok("tank\x09100\x0950\x0950\x09-\x09-\x090\x0950\x091.00\x09ONLINE\x091\n")
	case cmd == "zpool list -vp":
		return ok("NAME SIZE ALLOC FREE CKPOINT EXPANDSZ FRAG CAP DEDUP HEALTH ALTROOT\ntank 100 50 50 - - 0 50 1.00 ONLINE -\n")
	case strings.HasPrefix(cmd, "zpool get"):
		return ok("tank\x09size\x09-\x09100\n")
	case cmd == "zfs version":
		return ok("zfs-2.2.2\n")
	case strings.HasPrefix(cmd, "cat "):
		return ok("size 4 100\n")
	case strings.HasPrefix(cmd, "zfs list -H -o name -t filesystem,volume"):
		return ok("tank\ntank/d\ntank/zero\ntank/empty\n")
	case cmd == "zfs get -Hp -o name,property,source,value -t filesystem,volume all":
		return ok("tank\x09type\x09-\x09filesystem\ntank/d\x09type\x09-\x09filesystem\ntank/zero\x09type\x09-\x09filesystem\ntank/empty\x09type\x09-\x09filesystem\n")
	case strings.HasPrefix(cmd, "zfs list -Hp -t snapshot -s createtxg") || strings.HasPrefix(cmd, "zfs list -Hp -t bookmark"):
		return ok("")
	case drift == "transport" && (a[1] == "get" || strings.HasPrefix(cmd, "zfs list -Hp -t snapshot ")):
		return runner.Result{}, runner.ErrTransport
	case strings.HasPrefix(cmd, "zfs get -Hp -o name,property,source,value -d 0 all "):
		ds := a[len(a)-1]
		if ds == "tank/d" {
			switch drift {
			case "guid":
				return ok("tank/d\x09type\x09-\x09filesystem\ntank/d\x09guid\x09-\x0922\ntank/d\x09origin\x09-\x09tank@orig\ntank/d\x09used\x09-\x09500\n")
			case "type":
				return ok("tank/d\x09type\x09-\x09volume\ntank/d\x09guid\x09-\x0911\ntank/d\x09origin\x09-\x09tank@orig\ntank/d\x09used\x09-\x09500\n")
			case "origin":
				return ok("tank/d\x09type\x09-\x09filesystem\ntank/d\x09guid\x09-\x0911\ntank/d\x09origin\x09-\x09tank@renamed\ntank/d\x09used\x09-\x09500\n")
			case "promote":
				return ok("tank/d\x09type\x09-\x09filesystem\ntank/d\x09guid\x09-\x0911\ntank/d\x09used\x09-\x09500\ntank/d\x09app:extra\x09local\x09ok\n")
			}
		}
		guids := map[string]string{"tank": "10", "tank/d": "11", "tank/zero": "12", "tank/empty": "13"}
		originLine := ""
		if ds == "tank/d" {
			originLine = "tank/d\x09origin\x09-\x09tank@orig\n"
		} else if ds == "tank" && drift == "promote" {
			originLine = "tank\x09origin\x09-\x09tank/d@orig\n"
		}
		return ok(ds + "\x09type\x09-\x09filesystem\n" + ds + "\x09guid\x09-\x09" + guids[ds] + "\n" + originLine + ds + "\x09used\x09-\x09500\n" + ds + "\x09app:extra\x09local\x09ok\n")
	case strings.HasPrefix(cmd, "zfs get -Hp -o name,property,source,value -d 0 "):
		// Include T0 placeholder volsize on filesystem tank/d and explicit origin "-" on non-clone tank/zero (both absent from `get all`).
		return ok("tank\x09type\x09-\x09filesystem\ntank\x09guid\x09-\x0910\ntank\x09used\x09-\x09100\ntank\x09usedbysnapshots\x09-\x090\ntank\x09origin\x09-\x09-\n" +
			"tank/d\x09type\x09-\x09filesystem\ntank/d\x09guid\x09-\x0911\ntank/d\x09used\x09-\x0910\ntank/d\x09usedbydataset\x09-\x0910\ntank/d\x09usedbysnapshots\x09-\x094096\ntank/d\x09origin\x09-\x09tank@orig\ntank/d\x09volsize\x09-\x09-\n" +
			"tank/zero\x09type\x09-\x09filesystem\ntank/zero\x09guid\x09-\x0912\ntank/zero\x09used\x09-\x0910\ntank/zero\x09usedbydataset\x09-\x0910\ntank/zero\x09usedbysnapshots\x09-\x090\ntank/zero\x09origin\x09-\x09-\n" +
			"tank/empty\x09type\x09-\x09filesystem\ntank/empty\x09guid\x09-\x0913\ntank/empty\x09used\x09-\x0910\ntank/empty\x09usedbydataset\x09-\x0910\ntank/empty\x09usedbysnapshots\x09-\x090\n")
	case strings.HasPrefix(cmd, "zfs list -Hp -d 0 -o name,type,guid,origin "):
		var b strings.Builder
		for _, ds := range a[7:] {
			guid, kind, origin := map[string]string{"tank": "10", "tank/d": "11", "tank/zero": "12", "tank/empty": "13"}[ds], "filesystem", "-"
			if ds == "tank/d" {
				origin = "tank@orig"
				switch drift {
				case "guid":
					guid = "22"
				case "type":
					kind = "volume"
				case "origin":
					origin = "tank@renamed"
				case "promote":
					origin = "-"
				case "pre-restore":
					if idCall == 1 {
						guid = "22"
					}
				case "post-drift":
					if idCall == 2 {
						guid = "22"
					}
				}
			} else if ds == "tank" && drift == "promote" {
				origin = "tank/d@orig"
			}
			fmt.Fprintf(&b, "%s\x09%s\x09%s\x09%s\n", ds, kind, guid, origin)
		}
		return ok(b.String())
	case len(a) > 9 && reflect.DeepEqual(a[:9], []string{"zfs", "list", "-Hp", "-t", "filesystem,volume,snapshot", "-d", "1", "-o", "name,guid,createtxg,origin"}):
		var b strings.Builder
		for _, ds := range a[9:] {
			guid := map[string]string{"tank": "10", "tank/d": "11", "tank/zero": "12", "tank/empty": "13"}[ds]
			origin := "-"
			if ds == "tank/d" {
				origin = "tank@orig"
			}
			fmt.Fprintf(&b, "%s	%s	1	%s\n", ds, guid, origin)
			if drift == "aba" && ds == "tank/d" && len(a) == 10 {
				return ok(b.String() + "tank/d@other	1	10	-\n") // same short name and TXG, restored GUID
			}
			if data, found := l.snapsByDS[ds]; found {
				for line := range strings.Lines(data) {
					b.WriteString(strings.Join(strings.SplitN(line, "	", 4)[:3], "	") + "	-\n")
				}
			} else if ds != "tank/empty" {
				b.WriteString(ds + "@s1	1	10	-\n")
			}
		}
		return ok(b.String())
	case strings.HasPrefix(cmd, "zfs list -Hp -t snapshot -d 1 -s createtxg "):
		ds := a[len(a)-1]
		if hasDSSnap {
			return ok(dsSnapOut)
		}
		if ds == "tank/empty" {
			return ok("")
		}
		if snapOut != "" {
			return ok(snapOut)
		}
		if drift == "promote" && ds == "tank" {
			return ok("tank@orig\x0999\x0920\x091700000001\x090\x094096\x090\x094096\x091.00\x090\x09-\x09off\n")
		}
		if drift == "promote" && ds == "tank/d" {
			return ok("tank/d@orig\x091\x0910\x091700000000\x090\x094096\x090\x094096\x091.00\x090\x09tank\x09off\n")
		}
		return ok(ds + "@s1\x091\x0910\x091700000000\x090\x094096\x090\x094096\x091.00\x090\x09-\x09off\n")
	case strings.HasPrefix(cmd, "zfs destroy -nvp "):
		return ok("reclaim\x094096\n")
	}
	return runner.Result{}, fmt.Errorf("unexpected %q", cmd)
}

func TestLazyPanelDetailsCache(t *testing.T) {
	execCmd := func(cmd tea.Cmd) (result, bool) {
		if cmd == nil {
			return result{}, false
		}
		for _, sub := range cmd().(tea.BatchMsg) {
			if msg, ok := sub().(result); ok {
				return msg, true
			}
		}
		return result{}, false
	}
	runCmd := func(m *browser, cmd tea.Cmd) {
		if msg, ok := execCmd(cmd); ok {
			m.finish(msg)
		}
	}
	// Real TUI start(nil) path through timingRunner must take targeted fast path, not legacy get-all.
	lr := &lazyRunner{}
	m := newBrowser(t.Context(), zfs.Collector{Runner: lr}, "")
	runCmd(m, m.Init())
	hasD2, hasAll := false, false
	for _, s := range lr.seen {
		hasD2 = hasD2 || strings.Contains(s, " -d 2")
		hasAll = hasAll || s == "zfs get -Hp -o name,property,source,value -t filesystem,volume all"
	}
	var d *model.Dataset
	if m.inv != nil {
		d = m.inv.Datasets["tank/d"]
	}
	if !hasD2 || hasAll || d == nil || !d.PartialProps || !d.SnapsPending {
		t.Fatalf("start(nil) missed fast path: d2=%v all=%v d=%+v", hasD2, hasAll, d)
	}
	// Zero-byte [snapshots] row stays visible while pending, stays if snapshots exist, drops if empty.
	hasSnapRow := func(rows []datasetRow) bool {
		for _, r := range rows {
			if r.part == snapshots {
				return true
			}
		}
		return false
	}
	m.open("tank/zero", "")
	if !hasSnapRow(m.rows) {
		t.Fatal("hid zero-byte pending [snapshots] row")
	}
	runCmd(m, m.key("t"))
	if !hasSnapRow(m.rows) || len(m.inv.Datasets["tank/zero"].Snapshots) != 1 {
		t.Fatal("lost zero-byte [snapshots] row after loading snapshot")
	}
	m.setPanel("")
	m.open("tank/empty", "")
	runCmd(m, m.key("t"))
	if hasSnapRow(m.rows) {
		t.Fatal("kept zero-byte [snapshots] row after confirming 0 snapshots")
	}
	// Inspector: clone origin visible before snapshot load; Esc during load keeps Info tab 0.
	m.setPanel("")
	m.open("tank", "tank/d")
	m.prefs.Advanced, m.prefs.ShowZDB = true, true
	_ = m.key("i")
	m.key("esc")
	if m.inspector == nil || m.inspector.tab != 0 {
		t.Fatalf("Esc during inspector load broke tab: %+v", m.inspector)
	}
	m.inspector.data = &zfs.BlockReport{Summary: &block.Summary{}}
	m.inspector.tab = 3
	if !strings.Contains(strings.Join(m.inspectorLines(), "\n"), "Dataset clone of tank@orig") {
		t.Fatal("missing clone origin line in inspector Placement tab")
	}
	m.key("esc")
	m.prefs.Advanced = false
	for key, want := range map[string]string{"i": "properties (partial)", "t": "Snapshot load failed (reopen t to retry)"} {
		lr.drift = "transport"
		runCmd(m, m.key(key))
		if !strings.Contains(m.View(), want) || m.notice == "" {
			t.Errorf("cold %s error hid %q", key, want)
		}
		m.setPanel("")
	}
	// Identity drift must be rejected on GUID-only, type-only, promote, origin-rename, pre-restore rename, and post-list drift.
	for _, mode := range []string{"guid", "type"} {
		lr.drift = mode
		runCmd(m, m.key("i"))
		if !d.PartialProps || d.Props["used"].Value != "10" || d.SummaryOrigin != "" || !strings.Contains(m.notice, "refresh") {
			t.Fatalf("accepted %s-drifted props: partial=%v used=%q summary=%q notice=%q", mode, d.PartialProps, d.Props["used"].Value, d.SummaryOrigin, m.notice)
		}
		m.setPanel("")
	}
	// External promote of a clone + replacement parent snapshot must reject i, o, and parent t/r without attaching a false clone blocker.
	lr.drift = "promote"
	tank := m.inv.Datasets["tank"]
	runCmd(m, m.key("i"))
	if !d.PartialProps || d.SummaryOrigin != "" || !strings.Contains(m.notice, "refresh") {
		t.Fatalf("accepted promoted clone props: partial=%v summary=%q notice=%q", d.PartialProps, d.SummaryOrigin, m.notice)
	}
	m.key("esc")
	runCmd(m, m.key("o"))
	if !d.SnapsPending || !tank.SnapsPending || d.Origin != nil || len(tank.Snapshots) != 0 || !strings.Contains(m.notice, "refresh") {
		t.Fatalf("accepted promoted clone ancestry: copyPending=%v parentPending=%v origin=%v parentSnaps=%d notice=%q", d.SnapsPending, tank.SnapsPending, d.Origin, len(tank.Snapshots), m.notice)
	}
	m.key("esc")
	m.open("", "tank")
	runCmd(m, m.key("i"))
	if !tank.PartialProps || !strings.Contains(m.notice, "refresh") {
		t.Fatalf("accepted former-parent props after promote: partial=%v notice=%q", tank.PartialProps, m.notice)
	}
	m.key("esc")
	runCmd(m, m.key("t"))
	if !tank.SnapsPending || len(tank.Snapshots) != 0 || !strings.Contains(m.notice, "refresh") {
		t.Fatalf("accepted former-parent snaps after promote: pending=%v snaps=%v notice=%q", tank.SnapsPending, tank.Snapshots, m.notice)
	}
	if cmd := m.key("r"); cmd != nil || m.curve != nil {
		t.Fatalf("r ran after promoted parent drift: cmd=%v curve=%v", cmd != nil, m.curve)
	}
	m.setPanel("")
	m.open("tank", "tank/d")
	lr.drift = "origin"
	runCmd(m, m.key("i"))
	if !d.PartialProps || d.Props["used"].Value != "10" || d.SummaryOrigin != "" || !strings.Contains(m.notice, "refresh") {
		t.Fatalf("accepted origin-drifted props: partial=%v used=%q summary=%q notice=%q", d.PartialProps, d.Props["used"].Value, d.SummaryOrigin, m.notice)
	}
	m.setPanel("")
	for _, mode := range []string{"guid", "type", "origin", "pre-restore", "post-drift", "aba"} {
		lr.drift, lr.idCalls = mode, 0
		lr.snapsPayload = "tank/d@other\x099\x0910\x091700000000\x090\x094096\x090\x094096\x091.00\x090\x09-\x09off\n"
		runCmd(m, m.key("t"))
		if !d.SnapsPending || len(d.Snapshots) != 0 || !strings.Contains(m.notice, "refresh") {
			t.Fatalf("accepted %s-drifted snapshots: pending=%v snaps=%v notice=%q", mode, d.SnapsPending, d.Snapshots, m.notice)
		}
		m.setPanel("")
	}
	lr.drift, lr.snapsPayload = "", ""
	// Stale details for an earlier inventory must be discarded even if m.active still matches.
	stalePropsCmd := m.ensureDetails(d, true, false, false)
	stalePropsJob := m.active
	staleProps, _ := execCmd(stalePropsCmd)
	staleSnapsCmd := m.ensureDetails(d, false, true, false)
	staleSnapsJob := m.active
	staleSnaps, _ := execCmd(staleSnapsCmd)
	oldD := d
	runCmd(m, m.start(nil))
	staleProps.job, m.active = stalePropsJob, stalePropsJob
	m.finish(staleProps)
	staleSnaps.job, m.active = staleSnapsJob, staleSnapsJob
	m.finish(staleSnaps)
	if !oldD.PartialProps || len(oldD.Snapshots) != 0 || !m.inv.Datasets["tank/d"].PartialProps || !m.inv.Datasets["tank/d"].SnapsPending {
		t.Fatalf("merged stale details across refresh: oldPartial=%v oldSnaps=%d", oldD.PartialProps, len(oldD.Snapshots))
	}
	// Valid identity loads full props without keeping absent T0 placeholders, while keeping T0 used immutable.
	d = m.inv.Datasets["tank/d"]
	m.open("tank", "tank/d")
	runCmd(m, m.key("i"))
	if _, hasPlaceholder := d.Props["volsize"]; d.PartialProps || hasPlaceholder || len(d.Props) != 5 || d.Props["origin"].Value != "tank@orig" || d.Props["app:extra"].Value != "ok" || d.Props["used"].Value != "10" {
		t.Fatalf("props merge: partial=%v placeholder=%v len=%d origin=%q extra=%q used=%q", d.PartialProps, hasPlaceholder, len(d.Props), d.Props["origin"].Value, d.Props["app:extra"].Value, d.Props["used"].Value)
	}
	// Opening Properties on a stable non-clone must not flip Ancestry from "not a clone" to "?" or add an origin placeholder back.
	m.setPanel("")
	m.open("tank", "tank/zero")
	runCmd(m, m.key("o"))
	if !strings.Contains(strings.Join(m.lines, "\n"), "not a clone") {
		t.Fatalf("ancestry before i missing not a clone: %v", m.lines)
	}
	m.setPanel("")
	runCmd(m, m.key("i"))
	zero := m.inv.Datasets["tank/zero"]
	if _, hasOrigin := zero.Props["origin"]; zero.PartialProps || hasOrigin || len(zero.Props) != 4 {
		t.Fatalf("non-clone props merge: partial=%v hasOrigin=%v len=%d", zero.PartialProps, hasOrigin, len(zero.Props))
	}
	m.setPanel("")
	runCmd(m, m.key("o"))
	if text := strings.Join(m.lines, "\n"); !strings.Contains(text, "not a clone") {
		t.Fatalf("ancestry after i lost not a clone: %q", text)
	}
	m.setPanel("")
	m.open("tank", "tank/d")
	// Canceling lazy snapshot load then pressing r must not produce a zero-snapshot curve.
	m.setPanel("")
	_ = m.key("t")
	m.key("esc")
	if cmd := m.key("r"); cmd != nil || m.curve != nil || strings.Contains(m.View(), "0 snapshots") {
		t.Fatalf("r ran on unloaded snaps: cmd=%v curve=%v", cmd != nil, m.curve)
	}
	// Lazy snapshot merge must trust ZFS's clones column, never synthesize clones from stale T0 origin names.
	t.Run("opus_rename", func(t *testing.T) {
		r := &lazyRunner{snapsByDS: map[string]string{
			"tank": "tank@old\x091\x0910\x091700000000\x090\x094096\x090\x094096\x091.00\x090\x09tank/d\x09off\n" +
				"tank@orig\x0999\x0920\x091700000001\x090\x094096\x090\x094096\x091.00\x090\x09-\x09off\n",
		}}
		b := newBrowser(t.Context(), zfs.Collector{Runner: r}, "")
		runCmd(b, b.Init())
		b.open("", "tank")
		runCmd(b, b.key("t"))
		snaps := b.inv.Datasets["tank"].Snapshots
		if b.notice != "" || len(snaps) != 2 || !reflect.DeepEqual(snaps[0].Clones, []string{"tank/d"}) ||
			len(snaps[1].Clones) != 0 || analyze.Blocker(snaps[1]) != "" || b.inv.Datasets["tank/d"].Origin != nil {
			t.Fatalf("opus rename fabricated clone: notice=%q old=%v repl=%v blocker=%q origin=%v",
				b.notice, snaps[0].Clones, snaps[1].Clones, analyze.Blocker(snaps[1]), b.inv.Datasets["tank/d"].Origin)
		}
		// Marked dry run on the uncloned replacement @orig must succeed; prefix r still blocks on @old.
		b.key("j")
		b.key(" ")
		runCmd(b, b.key("enter"))
		if b.freed == nil || *b.freed != 4096 || b.notice != "" {
			t.Fatalf("marked replacement @orig blocked: freed=%v notice=%q", b.freed, b.notice)
		}
		b.key("u")
		runCmd(b, b.key("r"))
		if b.curve == nil || len(b.curve.Points) != 0 || b.curve.Blocker != "tank@old: clones: tank/d" {
			t.Fatalf("unexpected prefix curve on renamed origin: %+v", b.curve)
		}
	})
	t.Run("astra_rename_swap", func(t *testing.T) {
		r := &lazyRunner{snapsByDS: map[string]string{
			"tank": "tank@orig\x095\x095\x091700000000\x090\x094096\x090\x094096\x091.00\x090\x09-\x09off\n" +
				"tank@kept\x091\x0910\x091700000001\x090\x094096\x090\x094096\x091.00\x090\x09tank/d\x09off\n",
		}}
		b := newBrowser(t.Context(), zfs.Collector{Runner: r}, "")
		runCmd(b, b.Init())
		b.open("", "tank")
		runCmd(b, b.key("t"))
		runCmd(b, b.key("r"))
		snaps := b.inv.Datasets["tank"].Snapshots
		if b.notice != "" || len(snaps) != 2 || len(snaps[0].Clones) != 0 || !reflect.DeepEqual(snaps[1].Clones, []string{"tank/d"}) ||
			b.inv.Datasets["tank/d"].Origin != nil || b.curve == nil || len(b.curve.Points) != 1 ||
			b.curve.Points[0].Snapshot != "tank@orig" || b.curve.Blocker != "tank@kept: clones: tank/d" {
			t.Fatalf("astra swap fabricated clone: notice=%q snaps=%v/%v origin=%v curve=%+v",
				b.notice, snaps[0].Clones, snaps[1].Clones, b.inv.Datasets["tank/d"].Origin, b.curve)
		}
	})
	t.Run("destroy_recreate", func(t *testing.T) {
		r := &lazyRunner{snapsByDS: map[string]string{
			"tank": "tank@orig\x0999\x0920\x091700000001\x090\x094096\x090\x094096\x091.00\x090\x09-\x09off\n",
		}}
		b := newBrowser(t.Context(), zfs.Collector{Runner: r}, "")
		runCmd(b, b.Init())
		b.open("", "tank")
		runCmd(b, b.key("t"))
		runCmd(b, b.key("r"))
		snaps := b.inv.Datasets["tank"].Snapshots
		if b.notice != "" || len(snaps) != 1 || len(snaps[0].Clones) != 0 || b.inv.Datasets["tank/d"].Origin != nil ||
			b.curve == nil || len(b.curve.Points) != 1 || b.curve.Blocker != "" {
			t.Fatalf("destroy/recreate fabricated clone: notice=%q clones=%v origin=%v curve=%+v",
				b.notice, snaps[0].Clones, b.inv.Datasets["tank/d"].Origin, b.curve)
		}
	})
	t.Run("stable_clone", func(t *testing.T) {
		r := &lazyRunner{snapsByDS: map[string]string{
			"tank":   "tank@orig\x091\x0910\x091700000000\x090\x094096\x090\x094096\x091.00\x090\x09tank/d\x09off\n",
			"tank/d": "",
		}}
		b := newBrowser(t.Context(), zfs.Collector{Runner: r}, "")
		runCmd(b, b.Init())
		b.open("tank", "tank/d")
		runCmd(b, b.key("o"))
		if got := b.inv.Datasets["tank/d"].Origin; got == nil || got.Name != "tank@orig" || !strings.Contains(strings.Join(b.lines, "\n"), "tank@orig") {
			t.Fatalf("stable clone lost origin link: origin=%v lines=%v", got, b.lines)
		}
		b.setPanel("")
		b.open("", "tank")
		runCmd(b, b.key("o"))
		if text := strings.Join(b.lines, "\n"); !strings.Contains(text, "not a clone") || !strings.Contains(text, "tank/d") {
			t.Fatalf("stable parent ancestry missing label or clone: %q", text)
		}
		b.setPanel("")
		runCmd(b, b.key("t"))
		runCmd(b, b.key("r"))
		if b.curve == nil || len(b.curve.Points) != 0 || b.curve.Blocker != "tank@orig: clones: tank/d" {
			t.Fatalf("stable clone missing real reclaim blocker: %+v", b.curve)
		}
	})
	cloneBrowser := func(t *testing.T) (*browser, *lazyRunner) {
		r := &lazyRunner{snapsByDS: map[string]string{
			"tank": "tank@orig	1	10	1700000000	0	4096	0	4096	1.00	0	tank/d	off\n",
		}}
		b := newBrowser(t.Context(), zfs.Collector{Runner: r}, "")
		runCmd(b, b.Init())
		return b, r
	}
	t.Run("cancel_cached_parent", func(t *testing.T) {
		b, r := cloneBrowser(t)
		b.open("", "tank")
		runCmd(b, b.key("t"))
		b.setPanel("")
		b.open("tank", "tank/d")
		if b.key("o") == nil || strings.Contains(b.View(), "@orig") {
			t.Error("exposed cached parent during cold clone verification")
		}
		b.key("esc")
		if b.panel != "" || b.active != nil || strings.Contains(b.View(), "@orig") {
			t.Fatal("cancel exposed unchecked ancestry")
		}
		r.drift = "origin"
		runCmd(b, b.key("o"))
		if b.notice != datasetChangedNotice || b.panel != "" || strings.Contains(b.View(), "@orig") {
			t.Error("failed verification exposed unchecked ancestry")
		}
	})
	for _, key := range []string{"t", "o", "i"} {
		t.Run("cached_"+key, func(t *testing.T) {
			b, r := cloneBrowser(t)
			b.open("tank", "tank/d")
			runCmd(b, b.key("o"))
			b.setPanel("")
			runCmd(b, b.key("i"))
			b.setPanel("")
			if key == "t" {
				b.open("", "tank") // only the clone's origin changes, not the source ID
			}
			d := b.selected()
			if len(d.Snapshots) != 1 || b.inv.Datasets["tank/d"].PartialProps {
				t.Fatalf("failed to prime %s cache", key)
			}
			snap, calls, ids := d.Snapshots[0], len(r.seen), r.idCalls
			runCmd(b, b.key(key))
			if b.notice != "" || len(d.Snapshots) != 1 || d.Snapshots[0] != snap || len(r.seen) != calls+1 || r.idCalls != ids+1 {
				t.Errorf("stable reopen: notice=%q calls=%v", b.notice, r.seen[calls:])
			}
			b.setPanel("")
			b.key(key)
			b.key("esc")
			if b.panel != "" || b.active != nil {
				t.Fatalf("cancel kept unchecked %s panel", key)
			}
			r.drift = "origin"
			cmd := b.key(key)
			if strings.Contains(b.View(), "@orig") {
				t.Error("rendered cached origin before checking it")
			}
			runCmd(b, cmd)
			if b.notice != datasetChangedNotice || !d.SnapsPending || len(d.Snapshots) != 0 || !d.PartialProps ||
				b.inv.Datasets["tank/d"].Origin != nil || strings.Contains(b.View(), "@orig") {
				t.Fatalf("kept stale %s details: notice=%q pending=%v partial=%v", key, b.notice, d.SnapsPending, d.PartialProps)
			}
			if key == "o" {
				r.drift = ""
				runCmd(b, b.key("o"))
				if d.Origin != b.inv.Datasets["tank"].Snapshots[0] || !strings.Contains(b.View(), "← tank@orig") {
					t.Errorf("reload lost cached origin: %v", b.lines)
				}
			}
		})
	}
	// Legacy Replay through start(nil) still uses legacy path.
	rp, err := runner.NewReplay("../../testdata/lab-zfs-2.2.2/report", false)
	if err != nil {
		t.Fatal(err)
	}
	defer rp.Close()
	lm := newBrowser(t.Context(), zfs.Collector{Runner: rp}, "")
	runCmd(lm, lm.Init())
	if lm.inv.Datasets["tank"].PartialProps || lm.inv.Datasets["tank"].SnapsPending {
		t.Fatal("legacy replay did not use legacy path")
	}
}

func TestReclaimFailedBatchDoesNotSeedCache(t *testing.T) {
	txg1, txg2 := int64(1), int64(2)
	d := &model.Dataset{
		Name: "tank/f",
		Snapshots: []*model.Snapshot{
			{Bookmark: model.Bookmark{Name: "tank/f@s1", GUID: "101", CreateTXG: &txg1}, UserRefs: new(int64)},
			{Bookmark: model.Bookmark{Name: "tank/f@s2", GUID: "102", CreateTXG: &txg2}, UserRefs: new(int64)},
		},
	}
	var attempt int
	n2Done := make(chan struct{})
	r := &reclaimStub{fn: func(a []string) runner.Result {
		target := a[len(a)-1]
		if attempt == 1 {
			if strings.HasSuffix(target, "%s2") {
				close(n2Done)
				return runner.Result{Stdout: []byte("reclaim\x0910485760\n")}
			}
			<-n2Done
			return runner.Result{Exit: 1, Stderr: []byte("transient")}
		}
		if strings.HasSuffix(target, "%s2") {
			return runner.Result{Stdout: []byte("reclaim\x09104857600\n")}
		}
		return runner.Result{Stdout: []byte("reclaim\x090\n")}
	}}
	cache := newCache()
	opt := analyze.Options{Target: 50 << 20, SearchOnly: true}
	attempt = 1
	if res := cache.measure(t.Context(), zfs.Collector{Runner: r}, d, opt, nil, &progress{}); res.err == nil {
		t.Fatal("first attempt should fail")
	}
	attempt = 2
	p := &progress{}
	res := cache.measure(t.Context(), zfs.Collector{Runner: r}, d, opt, nil, p)
	if res.err != nil || res.curve == nil || res.curve.Minimum == nil || res.curve.Minimum.Reclaim != 100<<20 || p.cached.Load() != 0 {
		t.Fatalf("failed batch seeded cache: err=%v cached=%d curve=%+v", res.err, p.cached.Load(), res.curve)
	}
	// Rejected measurement (Esc before delivery) must not seed cache ranges or curves.
	var reply int64 = 10 << 20
	var calls int
	r2 := &reclaimStub{fn: func([]string) runner.Result {
		calls++
		return runner.Result{Stdout: fmt.Appendf(nil, "reclaim\x09%d\n", reply)}
	}}
	d1 := &model.Dataset{
		Name:      "tank/d",
		Snapshots: []*model.Snapshot{{Bookmark: model.Bookmark{Name: "tank/d@s1", GUID: "201", CreateTXG: &txg1}, UserRefs: new(int64)}},
	}
	m := newBrowser(t.Context(), zfs.Collector{Runner: r2}, "tank/d")
	m.inv = &model.Inventory{Datasets: map[string]*model.Dataset{"tank/d": d1}}
	m.setPanel("Snapshots")
	runWork := func(cmd tea.Cmd) result {
		for _, sub := range cmd().(tea.BatchMsg) {
			if msg, ok := sub().(result); ok {
				return msg
			}
		}
		t.Fatal("missing result")
		return result{}
	}
	enterTarget := func() tea.Cmd {
		m.key("T")
		for _, ch := range "50MiB" {
			m.key(string(ch))
		}
		return m.key("enter")
	}
	// Run work to completion with 10 MiB, press Esc before delivery, then deliver stale result.
	stale := runWork(enterTarget())
	m.key("esc")
	m.finish(stale)
	if m.notice != "Dry run canceled" || m.curve != nil || len(m.cache.ranges) != 0 || len(m.cache.curves) != 0 {
		t.Fatalf("Esc before delivery seeded cache: notice=%q curve=%v ranges=%d curves=%d", m.notice, m.curve, len(m.cache.ranges), len(m.cache.curves))
	}
	// Also verify marked-range Esc before delivery does not seed cache.ranges.
	m.key(" ")
	staleMark := runWork(m.key("enter"))
	m.key("esc")
	m.finish(staleMark)
	if len(m.cache.ranges) != 0 {
		t.Fatalf("rejected marked-range seeded cache: %d", len(m.cache.ranges))
	}
	m.key("u")
	// Retry with 100 MiB backend: must not reuse rejected 10 MiB result and must reach 50 MiB target.
	reply = 100 << 20
	m.finish(runWork(enterTarget()))
	if m.curve == nil || m.curve.Minimum == nil || m.curve.Minimum.Reclaim != 100<<20 || m.progress.cached.Load() != 0 {
		t.Fatalf("retry reused rejected cache: curve=%+v cached=%d calls=%d", m.curve, m.progress.cached.Load(), calls)
	}
	// Now that the 100 MiB measurement was accepted, repeating the same target must hit cache.
	m.finish(runWork(enterTarget()))
	if m.progress.cached.Load() == 0 {
		t.Fatal("accepted measurement did not populate cache")
	}
	// UI reclaim under replay must run sequentially so a user-canceled recording
	// returns Canceled rather than ErrNotRecorded on unstarted later probes.
	cancelDir := filepath.Join(t.TempDir(), "ui-canceled")
	d5 := &model.Dataset{Name: "tank/f"}
	for i := 1; i <= 5; i++ {
		txg := int64(i)
		d5.Snapshots = append(d5.Snapshots, &model.Snapshot{
			Bookmark: model.Bookmark{Name: fmt.Sprintf("tank/f@s%d", i), GUID: fmt.Sprintf("30%d", i), CreateTXG: &txg},
			UserRefs: new(int64),
		})
	}
	rec, err := runner.NewRecord(cancelDir, &reclaimStub{fn: func([]string) runner.Result { return runner.Result{Exit: -1} }, err: context.Canceled}, false)
	if err != nil {
		t.Fatal(err)
	}
	cctx, ccancel := context.WithCancel(t.Context())
	ccancel()
	for i := 1; i <= 3; i++ {
		_, _ = (zfs.Collector{Runner: rec}).DryRun(cctx, "tank/f", "s1", fmt.Sprintf("s%d", i))
	}
	rp, err := runner.NewReplay(cancelDir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rp.Close()
	if res := newCache().measure(t.Context(), zfs.Collector{Runner: rp}, d5, analyze.Options{}, nil, &progress{}); !errors.Is(res.err, context.Canceled) || errors.Is(res.err, runner.ErrNotRecorded) {
		t.Fatalf("UI replay of canceled reclaim: %v", res.err)
	}
}

type reclaimStub struct {
	fn  func([]string) runner.Result
	err error
}

func (s *reclaimStub) Run(_ context.Context, a []string) (runner.Result, error) {
	return s.fn(a), s.err
}
