package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

var meterNames = [zfs.FeedCount]string{"ARC", "TXGs", "Maintenance", "I/O", "Latency", "Queues", "Requests", "Waits", "Trim"}

func (s *series) spark(width int, scale float64) string {
	const levels = "▁▂▃▄▅▆▇█"
	n := min(width, s.n)
	if scale == 0 {
		for i := range n {
			v := s.recent(i)
			if v > scale {
				scale = v
			}
		}
	}
	var b strings.Builder
	for i := n - 1; i >= 0; i-- {
		v := s.recent(i)
		if math.IsNaN(v) {
			b.WriteString("·")
			continue
		}
		idx := int(math.Round(7 * (v / max(1, scale))))
		b.WriteRune([]rune(levels)[min(7, max(0, idx))])
	}
	return b.String()
}

func (m *browser) liveView() string {
	l := &m.live
	mode, scope := "Live", known(m.selectedPool().Name)
	if m.metadata.Replay {
		mode = "Recorded"
	}
	if l.feed == zfs.ARC {
		scope = "host-wide"
	}
	title := mode + "  /  " + meterNames[l.feed] + "  /  " + scope
	tabs := make([]string, 0, len(meterNames))
	labels := meterNames
	if m.width < 101 {
		labels = [zfs.FeedCount]string{"ARC", "TXG", "Scan", "I/O", "Avg", "Q", "Size", "Wait", "Trim"}
	}
	for i, label := range labels {
		t := fmt.Sprintf("%d %s", i+1, label)
		if i == int(l.feed) {
			t = "[" + t + "]"
		}
		tabs = append(tabs, t)
	}
	summary := fmt.Sprintf("Every %s", m.pollPeriod())
	note := "Waiting for sample"
	detail := "Esc stops polling · ? help · 1–9 sources"
	closeHint := "Esc stop"
	s := l.current
	switch {
	case m.metadata.Replay:
		note = "Replay frozen · no live queries"
		detail = "1–9 sources"
		closeHint = "Esc close"
		switch {
		case l.feed == zfs.ARC && len(m.inv.ARC) > 0 && m.prefs.enabled("arc"):
			summary = "Press Esc, then A for the recorded ARC reading"
		case s == nil:
			summary = "No recorded sample shown"
		case s.busy:
			summary = "Loading sample…"
		case s.problem != "":
			summary = s.problem
		default:
			summary = "Last recorded sample"
		}
	case s == nil:
		note = "Polling paused"
	default:
		if !s.at.IsZero() {
			summary += fmt.Sprintf("  ·  last %s ago  ·  query %s", time.Since(s.at).Round(time.Second), s.elapsed.Round(time.Millisecond))
			note = "· gap or reset    ? unavailable"
		}
		if s.busy {
			summary += "  ·  reading"
		}
		if s.skipped > 0 {
			summary += fmt.Sprintf("  ·  skipped %d", s.skipped)
		}
		if s.problem != "" {
			note = warning.Render(s.problem)
			if !s.at.IsZero() {
				note += " · last sample stale"
			}
		} else if s.at.IsZero() && !s.busy {
			note = "Waiting for next allowed interval"
		}
	}
	if s != nil && len(s.sample.Devices) > 0 {
		detail = "← → device  ·  one-second sample  ·  ↑ ↓ scroll"
		if s.feed == zfs.Requests || s.feed == zfs.Waits {
			detail = "← → device · counts/s · zero bins hidden · ↑ ↓ scroll"
		}
		if m.metadata.Replay {
			detail = "1–9 sources  " + detail
		}
	}
	start := min(m.detail.at, len(m.lines))
	end := min(start+m.page(), len(m.lines))
	return m.screen(title, summary, strings.Join(tabs, " "), m.lines[start:end], note, detail, "Tab source", "↑↓ scroll", closeHint, "Ctrl-Z suspend")
}

func (m *browser) meterLines() []string {
	s := m.live.current
	if s == nil || s.at.IsZero() {
		return nil
	}
	v := s.sample
	w := min(64, max(8, m.width-35))
	var rows []string
	size := func(k string) string { return m.size(report.Counter(v.Counters, k)) }
	switch s.feed {
	case zfs.ARC:
		rows = append(rows, "Size "+size("size")+"   target "+size("c")+"   min "+size("c_min")+"   max "+size("c_max"))
		for _, metric := range [][2]string{{"size", "ARC"}, {"c", "Target"}, {"mru_size", "MRU"}, {"mfu_size", "MFU"}, {"data_size", "Data"}, {"metadata_size", "Metadata"}} {
			scale := report.Counter(v.Counters, "size")
			if metric[0] == "size" || metric[0] == "c" {
				scale = report.Counter(v.Counters, "c_max")
			}
			// Kstat gauges need not be atomic. Saturate the bar, not the reading.
			value := report.Counter(v.Counters, metric[0])
			if value != nil && scale != nil && *value > *scale {
				scale = value
			}
			rows = append(rows, pad(metric[1], 10)+cell(size(metric[0]), 12)+bar(value, scale, w))
		}
		rows = append(rows, "", "L2ARC logical "+size("l2_size")+"   allocated "+size("l2_asize"), "", bold.Render("Interval hits   ·   0–100%   ·   newest at right"))
		for i, label := range []string{"ARC", "Demand metadata", "L2ARC"} {
			trend := &s.trends[i]
			value := "?"
			if n := trend.recent(0); !math.IsNaN(n) {
				value = fmt.Sprintf("%.2f%%", n)
			}
			rows = append(rows, pad(label, 17)+cell(value, 9)+accent.Render(trend.spark(w, 100)))
		}
	case zfs.TXGs:
		rows = append(rows, "Dirty at sync   "+s.trends[0].spark(w, 0), "Sync time       "+s.trends[1].spark(w, 0), "", bold.Render("       TXG         DIRTY      OPEN ms   QUIESCE ms    WAIT ms    SYNC ms"))
		if len(v.TXGs) == 0 {
			rows = append(rows, "No completed TXG in latest sample")
		}
		for i := len(s.txgs) - 1; i >= 0; i-- {
			x := s.txgs[i]
			rows = append(rows, fmt.Sprintf("%10d  %12s  %11.3f  %11.3f  %9.3f  %9.3f", x.ID, m.size(&x.Dirty), float64(x.Open)/1e6, float64(x.Quiesce)/1e6, float64(x.Wait)/1e6, float64(x.Sync)/1e6))
			if i > 0 && x.ID != s.txgs[i-1].ID+1 {
				rows = append(rows, "  · TXG history gap")
			}
		}
	case zfs.Maintenance:
		for _, line := range v.Status {
			rows = append(rows, strings.Split(ansi.Wrap(report.Text(line), max(1, m.width-2), ""), "\n")...)
		}
	case zfs.Trim:
		rows = append(rows, "Pool trim counters · cumulative bytes, not throughput", "", bold.Render("                       Written        Skipped         Failed"))
		for _, k := range []string{"trim", "autotrim", "simple_trim"} {
			rows = append(rows, pad(k, 16)+cell(size(k+"_bytes_written"), 14)+cell(size(k+"_bytes_skipped"), 14)+cell(size(k+"_bytes_failed"), 14))
		}
	default:
		return m.ioLines(s, w)
	}
	return rows
}

func waitMS(n int64) string {
	if n < 0 {
		return "?"
	}
	return fmt.Sprintf("%.3f", float64(n)/1e6)
}
func count(n int64) string {
	if n < 0 {
		return "?"
	}
	return fmt.Sprint(n)
}
func (m *browser) ioLines(s *subscription, w int) []string {
	devices := s.sample.Devices
	if len(devices) == 0 {
		return nil
	}
	i := min(s.device, len(devices)-1)
	d := devices[i]
	v := d.Rows[0]
	rows := []string{bold.Render(fmt.Sprintf("%d/%d  %s", i+1, len(devices), known(d.Name)))}
	switch s.feed {
	case zfs.IO:
		rows = append(rows, "Pool read B/s   "+s.trends[0].spark(w, 0), "Pool write B/s  "+s.trends[1].spark(w, 0), "", pad("DEVICE", max(10, m.width-51))+"   R IOPS    W IOPS       READ/s      WRITE/s")
		for j, dev := range devices {
			r := dev.Rows[0]
			rows = append(rows, marker(i == j)+pad(known(dev.Name), max(8, m.width-53))+cell(count(r[2]), 9)+cell(count(r[3]), 9)+cell(m.size(&r[4]), 12)+cell(m.size(&r[5]), 12))
		}
	case zfs.Latency:
		rows = append(rows, "Pool total R ms  "+s.trends[0].spark(w, 0), "Pool total W ms  "+s.trends[1].spark(w, 0), "", "Average wait (ms)            Read          Write")
		for j, key := range []string{"Total", "Disk", "Sync queue", "Async queue"} {
			rows = append(rows, pad(key, 20)+cell(waitMS(v[6+2*j]), 13)+cell(waitMS(v[7+2*j]), 13))
		}
		for j, n := range v[14:] {
			rows = append(rows, pad([]string{"Scrub", "Trim", "Rebuild"}[j], 20)+cell(waitMS(n), 13))
		}
	case zfs.Queues:
		rows = append(rows, "Pool pending    "+s.trends[0].spark(w, 0), "Pool active     "+s.trends[1].spark(w, 0), "", "Sampled queue depth      Pending      Active")
		for j := 0; j < len(v)-6; j += 2 {
			rows = append(rows, pad(queueNames[j/2], 20)+cell(count(v[6+j]), 12)+cell(count(v[7+j]), 12))
		}
	case zfs.Requests, zfs.Waits:
		rows = append(rows, m.histogram(s.feed, d.Rows)...)
	}
	return rows
}

var queueNames = []string{"Sync read", "Sync write", "Async read", "Async write", "Scrub", "Trim", "Rebuild"}

func (m *browser) histogram(feed zfs.Feed, bins [][]int64) []string {
	// Counts are already scaled by iostat over the one-second interval.
	// Keep queue waits separate: they are not extra disk operations.
	labels := []string{"Individual", "Aggregate"}
	edge := "Size ≥"
	if feed == zfs.Waits {
		labels = []string{"Total R+W", "Disk R+W", "Queue"}
		edge = "Wait ≤ ns"
	}
	width := max(1, min(30, (m.width-16)/len(labels)-11))
	header := cell(edge, 13)
	for _, label := range labels {
		header += cell(label, 10) + pad("", width)
	}
	rows := []string{header}
	var peak int64
	values := make([][3]int64, len(bins))
	for i, bin := range bins {
		v := &values[i]
		if feed == zfs.Waits {
			v[0], v[1] = bin[1]+bin[2], bin[3]+bin[4]
			for _, n := range bin[5:] {
				v[2] += n
			}
		} else {
			for j, n := range bin[1:] {
				v[j%2] += n
			}
		}
		peak = max(peak, v[0], v[1], v[2])
	}
	for i, v := range values {
		if v == [3]int64{} {
			continue
		}
		label := m.size(&bins[i][0])
		if feed == zfs.Waits {
			label = count(bins[i][0])
		}
		row := cell(label, 13)
		for _, n := range v[:len(labels)] {
			row += cell(count(n), 10) + bar(&n, &peak, width)
		}
		rows = append(rows, row)
	}
	if peak == 0 {
		rows = append(rows, "No nonzero buckets in this sample")
	}
	return rows
}
