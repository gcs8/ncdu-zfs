package ui

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/gcs8/ncdu-zfs/internal/analyze"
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
	if classSize(nil, "logs") != "?" || classSize(map[string]*int64{"normal": nil}, "logs") != "—" || classSize(map[string]*int64{"logs": nil}, "logs") != "?" {
		t.Error("missing class and missing reading conflated")
	}
	if propertyValue(model.Properties{"origin": {Value: "-"}}, "origin") != "-" || propertyValue(nil, "origin") != "?" {
		t.Error("missing property conflated with not applicable")
	}
	vol := &model.Dataset{Type: "volume"}
	if limit(vol, "quota") != "—" || limit(vol, "refquota") != "—" || limit(vol, "reservation") != "?" {
		t.Error("wrong zvol limits")
	}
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
			ancestry(m.inv, root)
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
