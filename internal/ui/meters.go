package ui

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

const historyLimit = 120

// Keep the admission deadlines across tab changes and close/reopen. Samples
// belong only to the active subscription, never to a pool name alone.
type meters struct {
	current         *subscription
	scope           meterScope
	feed            zfs.Feed
	paused, blurred bool
	earliest        time.Time
	due             [zfs.FeedCount]time.Time
}

type meterScope struct{ host, pool, guid string }

type subscription struct {
	ctx    context.Context
	cancel context.CancelFunc
	meterScope
	feed     zfs.Feed
	busy     bool
	skipped  int
	problem  string
	at       time.Time
	elapsed  time.Duration
	sample   zfs.MeterSample
	baseline map[string]int64 // deltas only; keep the last good sample on gaps
	trends   [3]series
	txgs     []zfs.TXG
	device   int
}
type meterTick struct{ s *subscription }
type reading struct {
	s       *subscription
	sample  zfs.MeterSample
	err     error
	elapsed time.Duration
}

// Store only the last two minutes at the fastest cadence. NaN is a gap.
type series struct {
	values  [historyLimit]float64
	next, n int
}

func (s *series) add(v float64) {
	s.values[s.next] = v
	s.next = (s.next + 1) % len(s.values)
	s.n = min(s.n+1, len(s.values))
}
func (s *series) recent(back int) float64 {
	if back >= s.n {
		return math.NaN()
	}
	return s.values[(s.next+historyLimit-1-back)%historyLimit]
}
func delta(before, after map[string]int64, key string) float64 {
	a, ok := before[key]
	b, found := after[key]
	if !ok || !found || b < a {
		return math.NaN()
	}
	return float64(b - a)
}
func hitRate(before, after map[string]int64, prefix string) float64 {
	h, m := delta(before, after, prefix+"hits"), delta(before, after, prefix+"misses")
	if h+m == 0 {
		return math.NaN()
	}
	return 100 * h / (h + m)
}
func (s *subscription) gap() {
	for i := range s.trends {
		s.trends[i].add(math.NaN())
	}
	s.baseline = nil
}
func (s *subscription) accept(sample zfs.MeterSample, now time.Time) {
	switch s.feed {
	case zfs.ARC:
		for i, prefix := range []string{"", "demand_metadata_", "l2_"} {
			s.trends[i].add(hitRate(s.baseline, sample.Counters, prefix))
		}
		s.baseline = sample.Counters
	case zfs.TXGs:
		s.updateTXGs(sample.TXGs)
	case zfs.IO, zfs.Latency, zfs.Queues:
		row := sample.Devices[0].Rows[0]
		for i := range 2 {
			n := row[4+i]
			if s.feed == zfs.Latency {
				n = row[6+i]
			}
			if s.feed == zfs.Queues {
				n = queueSum(row, i)
			}
			v := float64(n)
			if n < 0 {
				v = math.NaN()
			}
			s.trends[i].add(v)
		}
	}
	if s.device >= len(sample.Devices) || s.device > 0 && s.sample.Devices[s.device].Name != sample.Devices[s.device].Name {
		s.device = 0
	}
	s.sample = sample
	s.at = now
	s.problem = ""
}

func queueSum(row []int64, offset int) int64 {
	var sum int64
	for i := 6 + offset; i < len(row); i += 2 {
		if row[i] < 0 || row[i] > math.MaxInt64-sum {
			return -1
		}
		sum += row[i]
	}
	return sum
}

func (s *subscription) updateTXGs(rows []zfs.TXG) {
	if len(rows) == 0 {
		return
	}
	if n := len(s.txgs); n > 0 {
		last := s.txgs[n-1]
		end := rows[len(rows)-1]
		reset := end.ID < last.ID || end.Birth < last.Birth
		for _, x := range rows {
			if x.ID == last.ID && x.Birth != last.Birth {
				reset = true
			}
		}
		if reset {
			s.txgs = nil
			s.trends = [3]series{}
			s.gap()
		}
	}
	for _, x := range rows {
		if n := len(s.txgs); n > 0 {
			prev := s.txgs[n-1].ID
			if x.ID <= prev {
				continue
			}
			if x.ID != prev+1 {
				s.gap()
			}
		}
		s.trends[0].add(float64(x.Dirty))
		s.trends[1].add(float64(x.Sync))
		s.txgs = append(s.txgs, x)
	}
	if len(s.txgs) > historyLimit {
		copy(s.txgs, s.txgs[len(s.txgs)-historyLimit:])
		s.txgs = s.txgs[:historyLimit]
	}
}

func (m *browser) pollPeriod() time.Duration {
	seconds := max(1, min(m.prefs.Refresh, 60))
	switch m.live.feed {
	case zfs.IO, zfs.Latency, zfs.Queues:
		// Each finite iostat already sleeps one second before returning.
		seconds = max(seconds, 2)
	case zfs.Maintenance:
		seconds = max(seconds, 15)
	case zfs.Requests, zfs.Waits:
		seconds = max(seconds, 10)
	}
	return time.Duration(seconds) * time.Second
}
func (m *browser) unsubscribe() {
	if s := m.live.current; s != nil {
		s.cancel()
		m.live.current = nil
		m.lines = nil
		m.detail = cursor{}
	}
}
func (m *browser) syncLive() tea.Cmd {
	l := &m.live
	if m.panel != "Live" || !m.prefs.Advanced || !m.prefs.Live || m.help || m.setup != nil || m.modal != "" || m.active != nil || l.paused || (l.blurred && !m.metadata.Replay) || m.width < 68 || m.height < 10 || m.ctx.Err() != nil {
		m.unsubscribe()
		return nil
	}
	p := m.selectedPool()
	if p == nil {
		m.unsubscribe()
		return nil
	}
	scope := meterScope{host: m.metadata.Host, pool: p.Name, guid: p.GUID}
	if s := l.current; s != nil && s.meterScope == scope && s.feed == l.feed {
		return nil
	}
	m.unsubscribe()
	if m.metadata.Replay {
		// ARC uses the inventory command. One reading cannot give interval hits.
		if _, ok := m.collector.Runner.(*runner.Replay); !ok || l.feed == zfs.ARC {
			return nil
		}
	}
	if scope != l.scope {
		// Only ARC and the host-wide start limit span pools.
		clear(l.due[zfs.TXGs:])
		if scope.host != l.scope.host {
			l.due[zfs.ARC] = time.Time{}
		}
		l.scope = scope
	}
	ctx, cancel := context.WithCancel(m.ctx)
	l.current = &subscription{ctx: ctx, cancel: cancel, feed: l.feed, meterScope: scope}
	if m.metadata.Replay {
		return m.readMeter(l.current) // One manifest lookup, no timer or retry.
	}
	return m.nextPoll(l.current)
}

// The timer belongs to a generation. A slow query drops its next slot;
// the worker also refuses to wait behind canceled or foreground runner IO.
func (m *browser) nextPoll(s *subscription) tea.Cmd {
	if s == nil || s != m.live.current || s.ctx.Err() != nil {
		return nil
	}
	now := time.Now()
	timer := func() tea.Msg {
		t := time.NewTimer(time.Second)
		defer t.Stop()
		select {
		case <-s.ctx.Done():
			return nil
		case <-t.C:
			return meterTick{s}
		}
	}
	if now.Before(m.live.earliest) || now.Before(m.live.due[s.feed]) {
		return timer
	}
	period := m.pollPeriod()
	m.live.due[s.feed] = now.Add(period)
	if s.busy {
		s.skipped++
		s.gap()
		s.problem = "slow query"
		m.panelLines()
		return timer
	}
	m.live.earliest = now.Add(time.Duration(max(1, min(m.prefs.Refresh, 60))) * time.Second)
	return tea.Batch(timer, m.readMeter(s))
}

func (m *browser) readMeter(s *subscription) tea.Cmd {
	s.busy = true
	c, idle, bsd := m.collector, m.idle, m.inv.ARCFreeBSD
	replay := m.metadata.Replay
	return func() tea.Msg {
		if replay {
			select {
			case <-idle:
			case <-s.ctx.Done():
				return nil
			}
		} else {
			select {
			case <-idle:
			default:
				return reading{s: s, err: errSkipped}
			}
		}
		defer func() { idle <- struct{}{} }()
		if s.ctx.Err() != nil {
			return nil
		}
		start := time.Now()
		v, err := c.Meter(s.ctx, s.feed, s.pool, bsd)
		return reading{s, v, err, time.Since(start)}
	}
}

var errSkipped = errors.New("runner busy")

func (m *browser) receive(r reading) {
	s := r.s
	if s == nil || s != m.live.current || s.ctx.Err() != nil {
		return
	}
	s.busy = false
	now := time.Now()
	if m.metadata.Replay && r.err != nil {
		s.problem = "Recorded sample unavailable"
	} else if errors.Is(r.err, runner.ErrRecord) {
		// Like inventory collection, a lost recording is fatal: stop this
		// subscription and say why instead of polling without capture.
		s.gap()
		s.problem = "live polling stopped · " + report.Text(r.err.Error())
		s.cancel()
	} else if r.err != nil {
		s.gap()
		s.problem = "unavailable · retry in 60 s"
		if errors.Is(r.err, context.DeadlineExceeded) {
			s.problem = "query timed out · retry in 60 s"
		}
		if errors.Is(r.err, errSkipped) {
			s.skipped++
			s.problem = "runner busy"
			// No command started. Retry at the next host slot, not the
			// status or histogram deadline reserved by nextPoll.
			m.live.due[s.feed] = time.Time{}
		} else {
			m.live.due[s.feed] = now.Add(time.Minute)
		}
	} else {
		if !s.at.IsZero() && (now.Before(s.at) || now.Sub(s.at) > 2*m.pollPeriod()) {
			s.gap()
		}
		s.elapsed = r.elapsed
		s.accept(r.sample, now)
	}
	m.panelLines()
	m.fit()
}

func (m *browser) liveKey(k string) tea.Cmd {
	switch k {
	case "esc", "q", "L", "backspace":
		m.setPanel("")
	case "f2":
		m.setPanel("")
		m.openSetup()
	case "ctrl+z":
		m.live.paused = true
		m.unsubscribe()
		return tea.Suspend
	case "tab", "shift+tab":
		step := zfs.Feed(1)
		if k == "shift+tab" {
			step = zfs.FeedCount - 1
		}
		m.live.feed = (m.live.feed + step) % zfs.FeedCount
	case "left", "right":
		if s := m.live.current; s != nil && len(s.sample.Devices) > 0 {
			step := 1
			if k == "left" {
				step = -1
			}
			n := len(s.sample.Devices)
			s.device = (s.device + n + step) % n
			m.detail = cursor{}
			m.panelLines()
		}
	default:
		if len(k) == 1 && strings.Contains("123456789", k) {
			m.live.feed = zfs.Feed(k[0] - '1')
		} else {
			m.detail.move(k, max(1, len(m.lines)-m.page()+1), m.page())
		}
	}
	return nil
}
