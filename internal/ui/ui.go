// Package ui implements the read-only, keyboard-driven ZFS browser.
package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/scan"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

type browser struct {
	live          meters
	prefs         preferences
	setup         *setup
	configError   string
	bandMode      int
	history       map[*model.Dataset]map[int]analyze.Point
	ctx           context.Context
	collector     zfs.Collector
	idle          chan struct{} // single token: collection and reclaim share the runner
	shutdownErr   error         // written under idle, read after the final drain
	collecting    bool
	loading       bool
	loadFailed    bool
	active        context.Context
	cancel        context.CancelFunc
	frame         int
	notice        string
	width, height int
	inv           *model.Inventory
	dir           string // empty at the pool list
	rows          []datasetRow
	mapCache      treemap
	listOnly      bool // Tab temporarily restores the dataset list
	largest       int64
	order         string
	ascending     bool
	list, detail  cursor
	panel         string
	lines         []string
	help          bool
	helpScroll    cursor
	snapshotState

	summaries      map[*model.Dataset]model.Properties // original properties of lazily expanded rows
	verifyingCache bool                                // waiting for identity checks on cached rows, including ancestors

	metadata MetadataOptions
	meta     metadataPanel
	evidence poolPanel
	configs  map[*model.Pool]*zfs.Evidence
	files    filePanel
	scans    map[string]*scan.Tree // one host per browser, keyed by dataset GUID
	cache    *reclaimCache
	progress *progress
	latency  time.Duration
	baseline time.Duration
	output   io.Writer

	summarySince time.Time
	inspector    *inspector
}

const datasetChangedNotice = "Dataset changed; press R to refresh"

type datasetDetails struct {
	inv      *model.Inventory
	target   *model.Dataset
	props    model.Properties
	withheld bool
	snaps    map[*model.Dataset][]*model.Snapshot
}

type result struct {
	job       context.Context
	inventory *model.Inventory
	baseline  time.Duration
	details   *datasetDetails
	meta      *metadataPanel
	evidence  *poolPanel
	inspector *inspector
	files     *filePanel
	curve     *analyze.Curve
	freed     *int64
	reclaim   *reclaimUpdate
	err       error
}
type tick struct{ job context.Context }

// The renderer and OSC 52 commands write from different goroutines.
type lockedWriter struct {
	mu  sync.Mutex
	out io.Writer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.out.Write(p)
}

func serialized(out io.Writer) io.Writer {
	w := &lockedWriter{out: out}
	// Preserve Bubble Tea's term.File detection without promoting an
	// underlying WriteString method that would bypass the lock.
	type terminal interface {
		io.ReadCloser
		Fd() uintptr
	}
	if f, ok := out.(terminal); ok {
		return struct {
			*lockedWriter
			terminal
		}{w, f}
	}
	return w
}

func Run(ctx context.Context, c zfs.Collector, scope string, out io.Writer, options MetadataOptions) error {
	ctx, cancel := context.WithCancel(ctx)
	m := newBrowser(ctx, c, scope)
	m.loadPreferences()
	m.output = serialized(out)
	m.metadata = options
	_, err := tea.NewProgram(m, tea.WithAltScreen(), tea.WithContext(ctx), tea.WithOutput(m.output)).Run()
	// Bubble Tea does not join outstanding commands. Drain the active IO
	// before the CLI closes the SSH master or the recording directory.
	cancel()
	<-m.idle
	return errors.Join(err, m.shutdownErr)
}

func newBrowser(ctx context.Context, c zfs.Collector, scope string) *browser {
	idle := make(chan struct{}, 1)
	idle <- struct{}{}
	return &browser{prefs: defaults(), cache: newCache(), idle: idle, ctx: ctx, collector: c, dir: scope, order: "s", width: 80, height: 24}
}

func (m *browser) Init() tea.Cmd { return m.start(nil) }

func pulse(ctx context.Context) tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg { return tick{ctx} })
}

func (m *browser) stop() {
	if m.active != nil {
		m.cancel()
		m.active = nil
		m.collecting = false
		m.loading = false
		m.verifyingCache = false
	}
}

// A nil dataset requests a new inventory. Each command captures its own
// inputs; canceled jobs cannot replace the current view with stale results.
func (m *browser) start(d *model.Dataset) tea.Cmd {
	if d != nil && d.SnapsPending {
		m.notice = "Snapshots not loaded; reopen t to load"
		return nil
	}
	m.stop()
	m.loadFailed = false
	m.collecting = d == nil
	opt := analyze.Options{Exact: m.exact, Target: m.target, SearchOnly: m.target > 0}
	if m.collecting {
		m.cache = newCache()
		m.configs = nil
		m.summarySince = time.Now()
		m.history = nil
		m.latency = 0
	} else {
		m.progress = plan(d, opt.Exact, opt.Target, m.marked != nil)
	}
	cache, p, marked := m.cache, m.progress, m.marked
	return m.background(func(ctx context.Context) result {
		if d == nil {
			timer := &timingRunner{Runner: m.collector.Runner}
			c := zfs.Collector{Runner: timer}
			i, err := c.CollectUI(ctx)
			return result{job: ctx, inventory: i, err: err, baseline: timer.average()}
		}
		return cache.measure(ctx, m.collector, d, opt, marked, p)
	})
}

func (m *browser) ensurePanelDetails() tea.Cmd {
	d := m.selected()
	if d == nil {
		return nil
	}
	switch m.panel {
	case "Properties":
		return m.ensureDetails(d, true, false, false)
	case "Snapshots", "timeline":
		return m.ensureDetails(d, false, true, false)
	case "Ancestry":
		return m.ensureDetails(d, false, true, true)
	}
	return nil
}

// ensureDetails fetches deferred full properties and/or per-dataset snapshots
// on demand, returning them through finish so View never races with mutations.
func (m *browser) ensureDetails(d *model.Dataset, needProps, needSnaps, needAncestry bool) tea.Cmd {
	if d == nil {
		return nil
	}
	fetchProps := needProps && d.PartialProps
	c, inv := m.collector, m.inv
	var snapTargets []*model.Dataset
	var cached []string
	replay := zfs.IsReplay(c.Runner)
	seen := map[*model.Dataset]bool{}
	for cur := d; cur != nil && !seen[cur]; {
		seen[cur] = true
		if needSnaps && cur.SnapsPending {
			snapTargets = append(snapTargets, cur)
		} else if !fetchProps && m.summaries[cur] != nil && !replay {
			cached = append(cached, cur.Name)
		}
		parent, _, ok := strings.Cut(cur.OriginProp(), "@")
		if !needAncestry || !ok || inv == nil {
			break
		}
		cur = inv.Datasets[parent]
	}
	if !fetchProps && len(snapTargets) == 0 && len(cached) == 0 {
		return nil
	}
	// Renaming an origin snapshot changes the clone's origin, not the
	// source dataset's identity. Check its linked clones in the same read.
	if needSnaps && !d.SnapsPending && len(cached) != 0 {
		for _, s := range d.Snapshots {
			for _, name := range s.Clones {
				if clone := inv.Datasets[name]; clone != nil && !seen[clone] {
					cached = append(cached, name)
					seen[clone] = true
				}
			}
		}
	}
	m.stop()
	m.loadFailed = false
	m.loading = true
	m.verifyingCache = len(cached) != 0 || m.inspector != nil && m.summaries[d] != nil
	m.panelLines()
	return m.background(func(ctx context.Context) result {
		det := &datasetDetails{inv: inv, target: d}
		if fetchProps {
			var err error
			if det.props, det.withheld, err = c.DatasetProps(ctx, d.Name); err != nil {
				return result{job: ctx, details: det, err: err}
			}
		}
		if len(snapTargets) > 0 || len(cached) > 0 {
			snapNames := make([]string, len(snapTargets))
			for i, target := range snapTargets {
				snapNames[i] = target.Name
			}
			names := append(snapNames, cached...)
			before, idErr := c.DatasetIdentities(ctx, names...)
			if idErr != nil {
				return result{job: ctx, details: det, err: idErr}
			}
			for _, name := range names {
				if id, ok := before[name]; !ok || !identityMatches(inv.Datasets[name], id.Type, id.GUID, id.Origin) {
					return result{job: ctx, details: det, err: zfs.ErrDatasetChanged}
				}
			}
			if len(snapTargets) == 0 {
				return result{job: ctx, details: det}
			}
			det.snaps = make(map[*model.Dataset][]*model.Snapshot, len(snapTargets))
			for _, target := range snapTargets {
				snaps, sErr := c.DatasetSnapshots(ctx, target.Name)
				if sErr != nil {
					return result{job: ctx, details: det, err: sErr}
				}
				det.snaps[target] = snaps
			}
			after, idErr := c.DatasetIdentities(ctx, snapNames...)
			if idErr != nil {
				return result{job: ctx, details: det, err: idErr}
			}
			for _, target := range snapTargets {
				if id, ok := after[target.Name]; !ok || id != before[target.Name] {
					return result{job: ctx, details: det, err: zfs.ErrDatasetChanged}
				}
			}
			if err := c.CheckSnapshotIdentities(ctx, before, det.snaps); err != nil {
				return result{job: ctx, details: det, err: err}
			}
		}
		return result{job: ctx, details: det}
	})
}

// A cached snapshot can be another row's origin and a reclaim blocker.
// Clear origin pointers involving this row. Keep the ZFS clone lists
// on other rows intact until their own snapshots are reloaded.
func (m *browser) discardDetails(d *model.Dataset) {
	for _, s := range d.Snapshots {
		for _, name := range s.Clones {
			if clone := m.inv.Datasets[name]; clone != nil && clone.Origin == s {
				clone.Origin = nil
			}
		}
	}
	d.Origin = nil
	props := m.summaries[d]
	if props == nil {
		return
	}
	d.Props, d.SummaryOrigin, d.PartialProps = props, "", true
	delete(m.summaries, d)
	d.Snapshots, d.SnapsPending = nil, true
	delete(m.history, d)
	m.cache = newCache()
	m.open(m.dir, m.focusID())
	m.mapCache = treemap{}
}

func (m *browser) cachedOrigin(origin string) *model.Snapshot {
	name, _, ok := strings.Cut(origin, "@")
	parent := m.inv.Datasets[name]
	if !ok || parent == nil {
		return nil
	}
	for _, s := range parent.Snapshots {
		if s.Name == origin {
			return s
		}
	}
	return nil
}

func normalizedOrigin(v string) string {
	if v == "-" {
		return ""
	}
	return v
}

func identityMatches(d *model.Dataset, gotType, gotGUID, gotOrigin string) bool {
	if d.Type != "" && gotType != d.Type {
		return false
	}
	if wantGUID := d.Props["guid"].Value; wantGUID != "" && wantGUID != "-" && gotGUID != wantGUID {
		return false
	}
	return normalizedOrigin(gotOrigin) == normalizedOrigin(d.OriginProp())
}

// Serialize all I/O, including metadata planning and traversal, on the same runner.
func (m *browser) background(work func(context.Context) result) tea.Cmd {
	ctx, cancel := context.WithCancel(m.ctx)
	m.active, m.cancel = ctx, cancel
	m.notice = ""
	return tea.Batch(pulse(ctx), func() tea.Msg {
		select {
		case <-ctx.Done():
			return nil
		case <-m.idle:
		}
		defer func() { m.idle <- struct{}{} }()
		if ctx.Err() != nil {
			return nil
		}
		r := work(ctx)
		// Ctrl-C can end the event loop before finish receives the orphan PID.
		var orphan *runner.OrphanError
		if errors.As(r.err, &orphan) {
			m.shutdownErr = errors.Join(m.shutdownErr, orphan)
		}
		return r
	})
}

func (m *browser) finish(r result) tea.Cmd {
	// Even a canceled job can report a privileged process left behind.
	var orphan *runner.OrphanError
	if errors.As(r.err, &orphan) {
		if r.job == m.active {
			m.stop()
			m.meta.started = time.Time{}
			if m.panel == "Evidence" {
				m.evidence = poolPanel{pool: m.evidence.pool}
				m.panelLines()
			}
		}
		m.notice = orphan.Error()
		return nil
	}
	if r.job != m.active {
		return nil
	}
	verifyingCache := m.verifyingCache
	m.stop()
	if r.details != nil {
		if r.details.inv != m.inv || m.inv == nil || m.inv.Datasets[r.details.target.Name] != r.details.target {
			return nil
		}
		fail := func(err error) tea.Cmd {
			if verifyingCache || m.inspector != nil {
				m.inspector = nil
				m.setPanel("")
			}
			m.loadFailed = true
			m.notice = err.Error()
			if errors.Is(err, zfs.ErrDatasetChanged) {
				m.discardDetails(r.details.target)
				m.notice = datasetChangedNotice
			}
			m.panelLines()
			return nil
		}
		if r.err != nil {
			return fail(r.err)
		}
		for ds := range r.details.snaps {
			if m.inv.Datasets[ds.Name] != ds {
				return nil
			}
		}
		// Validate dataset identity (type, GUID, and clone origin) before mutating inventory state.
		if r.details.props != nil && !identityMatches(r.details.target, r.details.props["type"].Value, r.details.props["guid"].Value, r.details.props["origin"].Value) {
			return fail(zfs.ErrDatasetChanged)
		}
		if m.summaries == nil {
			m.summaries = make(map[*model.Dataset]model.Properties)
		}
		if r.details.props != nil {
			// Keep T0 inventory summary properties immutable so directory rows,
			// graphs and parent totals stay mutually consistent until R refresh,
			// without carrying over absent T0 placeholders (e.g. volsize on a
			// filesystem, mountpoint on a volume, or unset user properties).
			if orig := r.details.target.Props["origin"].Value; orig != "" {
				r.details.target.SummaryOrigin = orig
			}
			m.summaries[r.details.target] = r.details.target.Props
			merged := maps.Clone(r.details.props)
			for k, v := range r.details.target.Props {
				if _, ok := merged[k]; ok {
					merged[k] = v
				}
			}
			r.details.target.Props = merged
			r.details.target.PartialProps = false
			r.details.target.TextWithheld = r.details.withheld
		}
		if len(r.details.snaps) > 0 {
			byName := make(map[string]*model.Snapshot)
			for ds, snaps := range r.details.snaps {
				if ds.PartialProps {
					m.summaries[ds] = ds.Props
				}
				ds.Snapshots = snaps
				ds.SnapsPending = false
				for _, s := range snaps {
					byName[s.Name] = s
				}
			}
			for _, ds := range m.inv.Datasets {
				origin := ds.OriginProp()
				orig := byName[origin]
				// A discarded clone can reload while its parent stays cached.
				if _, loaded := r.details.snaps[ds]; loaded && orig == nil && ds.Origin == nil {
					orig = m.cachedOrigin(origin)
				}
				if orig != nil && slices.Contains(orig.Clones, ds.Name) {
					ds.Origin = orig
				}
			}
			if m.dir != "" {
				if dirDS := m.inv.Datasets[m.dir]; dirDS != nil {
					if _, ok := r.details.snaps[dirDS]; ok {
						focus := m.focusID()
						if focus == snapshots && len(dirDS.Snapshots) == 0 {
							if s := analyze.Breakdown(dirDS.Props); s.Snapshots != nil && *s.Snapshots == 0 {
								focus = own
							}
						}
						m.open(m.dir, focus)
						m.mapCache = treemap{}
					}
				}
			}
		}
		m.panelLines()
		m.fit()
		return nil
	}
	if r.inspector != nil {
		m.inspector = r.inspector
		if r.err != nil {
			m.notice = r.err.Error()
		}
		return nil
	}
	if r.files != nil {
		m.files = *r.files
		if errors.Is(r.err, runner.ErrFindStdin) {
			m.notice = runner.ErrFindStdin.Error()
		} else if r.err != nil {
			m.notice = r.err.Error()
		} else if m.files.tree != nil {
			m.cacheFiles(m.files.tree)
		}
		return nil
	}
	if r.evidence != nil {
		m.evidence = *r.evidence
		m.detail = cursor{}
		if p := m.evidence; p.data != nil && p.flag == "-C" {
			if m.configs == nil {
				m.configs = map[*model.Pool]*zfs.Evidence{}
			}
			m.configs[p.pool] = p.data
		}
		if r.err != nil {
			m.notice = r.err.Error()
		}
		m.panelLines()
		return nil
	}
	if r.meta != nil {
		m.meta = *r.meta
		m.notice = ""
		m.detail = cursor{}
		m.panelLines()
		switch {
		case errors.Is(r.err, runner.ErrNoPTY):
			m.notice = runner.ErrNoPTY.Error()
		case errors.Is(r.err, runner.ErrZDBStdin):
			m.notice = runner.ErrZDBStdin.Error()
		case r.err != nil:
			m.notice = r.err.Error()
		}
		return nil
	}
	if r.curve != nil || r.freed != nil {
		if n := m.progress.calls.Load(); n > 0 {
			m.latency = time.Duration(m.progress.elapsed.Load()) / time.Duration(n)
		}
	}
	if r.err != nil {
		m.notice = r.err.Error()
		return nil
	}
	if r.reclaim != nil {
		maps.Copy(m.cache.ranges, r.reclaim.ranges)
		if r.reclaim.curve != nil {
			m.cache.curves[r.reclaim.key] = r.reclaim.curve
		}
	}
	if r.freed != nil {
		m.freed = r.freed
		return nil
	}
	if r.curve != nil {
		m.curve = r.curve
		m.points = make(map[int]analyze.Point, len(r.curve.Points))
		m.peak = 0
		for _, p := range r.curve.Points {
			m.points[p.N] = p
			if p.Marginal != nil {
				m.peak = max(m.peak, *p.Marginal)
			}
		}
		if m.history == nil {
			m.history = make(map[*model.Dataset]map[int]analyze.Point)
		}
		m.history[m.selected()] = m.points
		if m.heldOrder != nil {
			m.sortHeld(true)
		}
		return nil
	}
	focus := m.focusID()
	m.inv = r.inventory
	m.summaries = nil
	m.mapCache = treemap{} // release the old inventory even if the map is hidden
	m.baseline = r.baseline
	if m.dir != "" && m.inv.Datasets[m.dir] == nil {
		missing := m.dir
		m.open("", "")
		m.setPanel("")
		m.notice = fmt.Sprintf("Dataset %q not found", missing)
		return nil
	}
	m.open(m.dir, focus)
	// Never silently retarget an open panel if the selected dataset vanished.
	if m.panel != "ARC" && (focus != m.focusID() || m.selected() == nil) {
		m.setPanel("")
		return nil
	}
	m.setPanel(m.panel)
	return m.ensurePanelDetails()
}

func (m *browser) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	wasFocusPanel := m.inspector != nil || m.panel == "Live" || m.panel == "Evidence"
	_, cmd := m.update(msg)
	focusPanel := m.inspector != nil || m.panel == "Live" || m.panel == "Evidence"
	if !wasFocusPanel && !focusPanel {
		return m, cmd
	}
	var focus tea.Cmd
	if wasFocusPanel && !focusPanel {
		m.live.blurred = false
		m.unsubscribe()
		// A concurrent Quit could win a Batch and strand focus reporting.
		return m, tea.Sequence(tea.DisableReportFocus, cmd)
	}
	if !wasFocusPanel && focusPanel {
		focus = tea.EnableReportFocus
	}
	return m, tea.Batch(cmd, focus, m.syncLive())
}
func (m *browser) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if p := m.inspector; p != nil {
		switch msg.(type) {
		case tea.WindowSizeMsg, tea.SuspendMsg, tea.BlurMsg:
			p.armed = false
			p.reviewed = 0
			p.scroll = cursor{}
		}
	}
	switch v := msg.(type) {
	case meterTick:
		return m, m.nextPoll(v.s)
	case reading:
		m.receive(v)
	case tea.BlurMsg:
		m.evidence.armed = false
		if m.panel == "Live" {
			m.live.blurred = true
		}
	case tea.FocusMsg:
		m.live.blurred = false
	case tea.SuspendMsg:
		m.evidence.armed = false
		m.live.paused = true
	case tea.ResumeMsg:
		m.live.paused = false
	case tea.WindowSizeMsg:
		m.evidence.armed = false
		reflow := v.Width != m.width && (m.panel == "Evidence" || m.panel == "Live" || m.panel == "Properties" || m.panel == "Metadata" || panelLabels[m.panel] != "")
		m.meta.armed = false
		m.files.armed = false
		m.width, m.height = max(1, v.Width), max(1, v.Height)
		if reflow {
			m.panelLines()
		}
		m.scrollHelp("")
		m.fit()
	case result:
		return m, m.finish(v)
	case tick:
		if v.job == m.active {
			m.frame++
			return m, pulse(v.job)
		}
	case tea.KeyMsg:
		if v.Paste && m.modal == "target" {
			if !m.modalFits() {
				return m, nil
			}
			for _, ch := range v.Runes {
				if ch >= 32 && ch < 127 && len(m.input) < 64 {
					m.notice = ""
					m.input += string(ch)
				}
			}
			return m, nil
		}
		// Terminals can coalesce repeated keypresses in a single read.
		if v.Type == tea.KeyRunes && !v.Alt && !v.Paste && len(v.Runes) > 1 {
			var cmds []tea.Cmd
			for _, r := range v.Runes {
				cmds = append(cmds, m.key(string(r)))
				if r == 'q' && cmds[len(cmds)-1] != nil {
					break
				}
			}
			return m, tea.Batch(cmds...)
		}
		return m, m.key(v.String())
	}
	return m, nil
}

func (m *browser) setPanel(panel string) {
	// Dry runs belong to the panel. Inventory refresh belongs to the browser.
	if !m.collecting {
		m.stop()
	}
	m.unsubscribe()
	m.panel = panel
	m.loadFailed = false
	m.bandMode = 0
	m.meta = metadataPanel{}
	m.evidence = poolPanel{}
	m.files = filePanel{}
	m.detail = cursor{}
	m.snapshotState = snapshotState{anchor: -1}
	m.lines = nil
	m.notice = ""
	m.panelLines()
}

var panels = map[string]string{"i": "Properties", "o": "Ancestry", "t": "Snapshots", "A": "ARC", "M": "Metadata"}

func (m *browser) key(k string) tea.Cmd {
	// Canceling verification must not expose the unchecked cache.
	if m.verifyingCache && !m.help &&
		(k == "esc" || k == "q" || k == "R" || k == "i" && m.inspector != nil) {
		m.inspector = nil
		m.setPanel("")
		if k != "R" {
			return nil
		}
	}
	if m.inspector != nil {
		return m.inspectorKey(k)
	}
	if m.showMap() && !m.help && m.active == nil && m.mapKey(k) {
		return nil
	}
	if k == "i" && m.prefs.Advanced && m.prefs.ShowZDB && !m.help && m.modal == "" && m.setup == nil && m.active == nil && m.inv != nil && (m.panel == "" || m.panel == "Files" || m.panel == "Snapshots") {
		return m.openInspector()
	}
	if m.setup != nil && k != "ctrl+c" {
		if (m.width < 68 || m.height < 10) && k != "esc" && k != "q" {
			return nil
		}
		m.setupKey(k)
		return nil
	}
	if k == "f2" && m.panel == "" && !m.help && m.active == nil {
		m.openSetup()
		return nil
	}
	if m.modal == "" && (k == "M" && !m.prefs.ShowZDB || k == "A" && !m.prefs.enabled("arc")) {
		return nil
	}
	if k == "ctrl+c" || k == "q" && !m.help && m.panel == "" {
		m.stop()
		if m.panel == "Live" || m.panel == "Evidence" {
			m.setPanel("")
		}
		return tea.Quit
	}
	if !m.visual && k != "shift+up" && k != "shift+down" {
		m.anchor = -1
	}
	if m.panel == "Evidence" {
		return m.evidenceKey(k)
	}
	if m.modal != "" {
		return m.modalKey(k)
	}
	if m.panel == "Metadata" && m.active != nil && !m.meta.started.IsZero() && k != "esc" {
		m.notice = "zdb running: Esc to cancel"
		return nil
	}
	if m.panel == "Metadata" && !m.help {
		if k != "enter" {
			m.meta.armed = false
		}
		if k == "R" {
			m.setPanel("")
		} else if panels[k] == "" || k == "M" {
			return m.metadataKey(k)
		}
	}
	if m.panel == "Files" && !m.help {
		if k != "enter" {
			m.files.armed = false
		}
		if k != "?" || m.active != nil {
			return m.fileKey(k)
		}
	}
	if k == "?" {
		m.help = !m.help
		m.helpScroll = cursor{}
		return nil
	}
	if m.help {
		if k == "esc" || k == "q" || m.panel != "" && panels[k] == m.panel {
			m.help = false
			return nil
		}
		if panels[k] == "" || m.showMap() {
			m.scrollHelp(k)
			return nil
		}
		m.help = false
	}
	if m.collecting {
		if k == "q" {
			m.setPanel("")
		} else if k == "esc" {
			m.stop()
			m.notice = "Refresh canceled"
		}
		return nil
	}
	if m.panel == "Live" {
		if k != "R" {
			return m.liveKey(k)
		}
		m.setPanel("")
	}
	if k == "R" {
		if panelLabels[m.panel] != "" {
			m.setPanel("")
		}
		return m.start(nil)
	}
	if m.inv == nil {
		return nil
	}
	if k == "tab" && m.panel == "bands" {
		m.bandMode = (m.bandMode + 1) % 3
		m.panelLines()
		return nil
	}
	if k == "esc" && m.active != nil {
		wasLoading := m.loading
		m.stop()
		m.notice = "Dry run canceled"
		if wasLoading {
			m.notice = "Load canceled"
			m.panelLines()
		} else if m.panel == "bands" {
			m.notice = "Cache read canceled"
		}
		return nil
	}
	m.notice = ""
	if k == "E" && (m.panel == "" || m.panel == "topology") && m.prefs.Advanced && m.prefs.ShowZDB {
		if p := m.selectedPool(); p != nil {
			m.setPanel("Evidence")
			m.evidence.pool = p
			m.panelLines()
		}
		return nil
	}
	if k == "L" && m.panel == "" && m.prefs.Advanced && m.prefs.Live && m.selectedPool() != nil {
		m.live.feed = zfs.ARC
		m.setPanel("Live")
		return nil
	}
	if k == "M" {
		return m.openMetadata()
	}
	d := m.selected()
	if id := panelKeys[k]; m.panel == "" && (d != nil || id == "topology") && m.prefs.enabled(id) {
		return m.openVisual(id)
	}
	if panel, ok := panels[k]; ok {
		if panel == m.panel {
			panel = ""
		}
		if d != nil || k == "A" {
			m.setPanel(panel)
			return m.ensurePanelDetails()
		}
		return nil
	}
	if m.panel == "Snapshots" && k != "esc" && k != "q" && k != "left" && k != "backspace" {
		return m.snapshotKey(k)
	}
	if m.panel != "" {
		switch k {
		case "esc", "q", "h", "left", "backspace":
			m.setPanel("")
		default:
			m.detail.move(k, max(1, len(m.lines)-m.page()+1), m.page())
		}
		return nil
	}
	switch k {
	case "tab":
		if m.dir != "" && m.prefs.Treemap {
			m.listOnly = false
		}
	case "enter", "l", "right":
		switch {
		case m.dir != "" && m.list.at == 0:
			m.up()
		case d == nil:
			return nil
		case m.dir != "" && m.rows[m.list.at-1].part == snapshots:
			m.setPanel("Snapshots")
			return m.ensurePanelDetails()
		case m.dir != "" && m.rows[m.list.at-1].part == own && d.Type == "filesystem":
			return m.openFiles(false)
		case m.dir != "" && (m.rows[m.list.at-1].part != "" || len(d.Children) == 0 && d.Type != "filesystem"):
			m.setPanel("Properties")
			return m.ensurePanelDetails()
		default:
			m.open(d.Name, "")
		}
	case "h", "left", "backspace", "esc":
		m.up()
	case "f":
		return m.openFiles(false)
	case "s", "n", "S", "C":
		if m.dir != "" {
			if m.order == k {
				m.ascending = !m.ascending
			} else {
				m.order, m.ascending = k, k == "n"
			}
			m.sortRows(m.focusID())
		}
	default:
		m.list.move(k, m.count(), m.page())
	}
	return nil
}

func (m *browser) count() int {
	if m.dir == "" {
		return len(m.inv.Pools)
	}
	return len(m.rows) + 1
}

// The parent row and the space breakdown rows describe the open dataset.
func (m *browser) selected() *model.Dataset {
	if m.inv == nil {
		return nil
	}
	if m.dir == "" {
		if len(m.inv.Pools) == 0 {
			return nil
		}
		return m.inv.Pools[m.list.at].Root
	}
	if m.list.at == 0 {
		return m.inv.Datasets[m.dir]
	}
	return m.rows[m.list.at-1].dataset
}

func (m *browser) focusID() string {
	if m.inv == nil {
		return ""
	}
	if m.dir == "" && len(m.inv.Pools) > 0 {
		return m.inv.Pools[m.list.at].Name
	}
	if m.dir != "" && m.list.at > 0 {
		return m.rows[m.list.at-1].id()
	}
	return m.dir
}

func (m *browser) open(dir, focus string) {
	m.dir = dir
	m.list = cursor{}
	m.rows = nil
	m.largest = 0
	if dir == "" {
		for j, p := range m.inv.Pools {
			if p.Name == focus {
				m.list.at = j
				break
			}
		}
		m.list.move("", m.count(), m.page())
		return
	}
	m.rows = directoryRows(m.inv.Datasets[dir])
	for _, row := range m.rows {
		if row.used != nil {
			m.largest = max(m.largest, *row.used)
		}
	}
	m.sortRows(focus)
}

func (m *browser) up() {
	if m.dir == "" {
		return
	}
	parent := path.Dir(m.dir)
	if m.inv.Datasets[parent] == nil {
		parent = ""
	}
	m.open(parent, m.dir)
}

func (m *browser) page() int { return max(1, m.height-6) }
func (m *browser) fit() {
	if m.inv == nil {
		return
	}
	m.list.move("", m.count(), m.page())
	if m.panel == "Metadata" && m.meta.placement.data != nil && m.meta.placement.expanded == nil {
		m.meta.placement.move("", m.page())
		return
	}
	if m.panel == "Evidence" && m.evidence.data != nil && m.evidence.data.Allocator != nil && m.evidence.slabPage == 0 {
		m.detail.move("", len(m.evidence.data.Allocator.Vdevs[m.evidence.group].Slabs), m.slabHeight())
	} else if m.panel == "Files" && m.files.dir != nil {
		m.detail.move("", len(m.files.dir.Children)+1, m.page())
	} else if m.panel == "Snapshots" {
		m.detail.move("", len(m.selected().Snapshots), m.page())
	} else {
		m.detail.at = min(m.detail.at, max(0, len(m.lines)-m.page()))
	}
}

type cursor struct{ at, top int }

func (c *cursor) move(key string, count, page int) {
	switch key {
	case "up", "k":
		c.at--
	case "down", "j":
		c.at++
	case "pgup":
		c.at -= page
	case "pgdown":
		c.at += page
	case "home", "g":
		c.at = 0
	case "end", "G":
		c.at = count - 1
	}
	c.at = max(0, min(c.at, count-1))
	c.top = max(0, min(c.top, c.at, count-page), c.at-page+1)
}
