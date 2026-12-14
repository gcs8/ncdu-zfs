package block

import (
	"bytes"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	MaxLogRecords   = 16384 // hard limit for ZIL records; retention window for history
	MaxHistoryBytes = 64 << 20
	MaxCommandLines = 1_000_000
	CommandHistory  = "history" // zpool subcommand, never a zdb flag
)

var logBuild = regexp.MustCompile(`^zfs-2\.(?:1\.14|2\.2|3\.9)(?:[-+][A-Za-z0-9.+_~-]+)?$`)

func LogBuild(build string) bool { return logBuild.MatchString(build) }

// Logs contains only the projected observation. An absent header is a
// hole, not an assertion about sync writes. No counts means zdb printed
// no histogram (it can even skip zil_parse for a checkpoint).
type Logs struct {
	Intent  *Intent  `json:",omitempty"`
	Events  []Event  // newest window in print order
	History *History `json:",omitempty"`
}
type Intent struct {
	Creation uint64
	Header   *ZILHeader
	Counts   map[string]uint64
}
type ZILHeader struct{ ClaimTXG, ClaimBlock, ClaimRecord, Replay, Flags uint64 }
type Event struct {
	Time     string // host wall clock, not UTC
	TXG      *uint64
	Category string
}

// History summarizes the entire printed stream, including evicted events.
// First and last are in print order, not extrema of the host clock or TXG.
type History struct {
	All        EventStats
	ByCategory map[string]EventStats
}

type EventStats struct {
	Count             int
	First, Last       string
	FirstTXG, LastTXG *uint64
}

func (s *EventStats) add(e Event) {
	if s.Count == 0 {
		s.First = e.Time
	}
	s.Count++
	s.Last = e.Time
	if e.TXG != nil {
		if s.FirstTXG == nil {
			s.FirstTXG = e.TXG
		}
		s.LastTXG = e.TXG
	}
}

func (h *History) add(e Event) {
	h.All.add(e)
	// Only the fixed category vocabulary reaches this map.
	s := h.ByCategory[e.Category]
	s.add(e)
	h.ByCategory[e.Category] = s
}

type LogDecoder struct {
	Flag, Build, Pool string
	Target            Target
	lines             int
	footer            bool
	result            Logs
	zil               censusZIL
	lastSeq           uint64
	remap             bool
	next              int // oldest slot once the history ring is full
	ioctl             int
}

func (d *LogDecoder) Line(row []byte) error {
	if len(row) > MaxCensusLine {
		return ErrLimit
	}
	if bytes.ContainsAny(row, "\x00\r\n") {
		return ErrFrame
	}
	if d.Flag == CommandHistory {
		return d.command(row)
	}
	if len(row) == 0 {
		return nil
	}
	if d.Flag == "-h" {
		return d.event(row)
	}
	if d.remap {
		return ErrFrame
	}
	v := d.result.Intent
	if v == nil {
		h, err := d.Target.Count(row)
		if err != nil {
			return err
		}
		d.result.Intent = &Intent{Creation: h.Creation}
		return nil
	}
	if bytes.Equal(row, []byte("ds_remap_deadlist:")) {
		d.remap = true
		return nil
	}
	if v.Header == nil {
		m := zilHeader.FindSubmatch(row)
		if m == nil {
			return ErrFrame
		}
		h := new(ZILHeader)
		for i, p := range []*uint64{&h.ClaimTXG, &h.ClaimBlock, &h.ClaimRecord, &h.Replay, &h.Flags} {
			base := 10
			if i == 4 {
				base = 16
			}
			n, err := strconv.ParseUint(string(m[i+1]), base, 64)
			if err != nil {
				return ErrFrame
			}
			*p = n
		}
		v.Header = h
		return nil
	}
	if d.Flag != "-ii" {
		return ErrFrame
	}
	if m := zilRecord.FindSubmatch(row); m != nil {
		if d.zil.counts[0] >= MaxLogRecords {
			return ErrLimit
		}
		for _, field := range m[2:4] {
			if n, err := strconv.ParseUint(string(field), 10, 64); err != nil || n == 0 {
				return ErrFrame
			}
		}
		// zil_parse requires strictly increasing sequence numbers, even
		// when two different record types share a transaction group.
		seq, err := strconv.ParseUint(string(m[4]), 10, 64)
		if err != nil || seq <= d.lastSeq {
			return ErrFrame
		}
		d.lastSeq = seq
	}
	if done, err := d.zil.consume(row, d.Target, false); err != nil || done {
		return ErrFrame
	}
	return nil
}

func (d *LogDecoder) Finish() (*Logs, error) {
	if d.Flag == "-h" || d.Flag == CommandHistory {
		// Linearize the wrapped tail once, in place. No sorting by clock.
		if d.next != 0 {
			events := d.result.Events
			slices.Reverse(events[:d.next])
			slices.Reverse(events[d.next:])
			slices.Reverse(events)
			d.next = 0
		}
	} else {
		v := d.result.Intent
		if v == nil || d.Target.Build != d.Build {
			return nil, ErrFrame
		}
		// End of stream stands in for the first non-ZIL row in a census.
		if done, err := d.zil.consume(nil, d.Target, false); err != nil || !done {
			return nil, ErrFrame
		}
		if d.zil.counts[0] != 0 {
			v.Counts = make(map[string]uint64)
			for i, name := range logOps(d.Build) {
				if n := d.zil.counts[i]; n != 0 {
					v.Counts[name] = n
				}
			}
		}
	}
	if !d.result.Valid(d.Flag, d.Build) {
		return nil, ErrFrame
	}
	return &d.result, nil
}

func (l *Logs) Valid(flag, build string) bool {
	if l == nil || !LogBuild(build) {
		return false
	}
	v := l.Intent
	if flag == "-h" || flag == CommandHistory {
		return v == nil && l.History.valid(l.Events, flag == CommandHistory)
	}
	if flag != "-i" && flag != "-ii" || v == nil || v.Creation == 0 || l.Events != nil || l.History != nil {
		return false
	}
	if v.Counts == nil {
		return true
	}
	if flag != "-ii" || v.Header == nil {
		return false
	}
	total := uint64(0)
	for k, n := range v.Counts {
		if n == 0 || n > MaxLogRecords || !slices.Contains(logOps(build), k) {
			return false
		}
		if k != "Total" {
			total += n
		}
	}
	return total > 0 && total == v.Counts["Total"]
}

// Reconcile cached summaries with everything still observable in the ring.
func (h *History) valid(events []Event, commands bool) bool {
	if h == nil || events == nil || h.ByCategory == nil || len(events) != min(h.All.Count, MaxLogRecords) {
		return false
	}
	if commands && (h.All.Count >= MaxCommandLines || h.All.FirstTXG != nil || h.All.LastTXG != nil) {
		return false
	}
	tail := History{ByCategory: make(map[string]EventStats)}
	for _, e := range events {
		if !wallClock(e.Time) || !validCategory(e.Category, commands) || commands && e.TXG != nil {
			return false
		}
		tail.add(e)
	}
	if !h.All.covers(tail.All) {
		return false
	}
	total := 0
	for k, s := range h.ByCategory {
		if !validCategory(k, commands) || commands && (s.FirstTXG != nil || s.LastTXG != nil) ||
			s.Count <= 0 || !s.covers(tail.ByCategory[k]) {
			return false
		}
		total += s.Count
		delete(tail.ByCategory, k)
	}
	return total == h.All.Count && len(tail.ByCategory) == 0
}

func (s EventStats) covers(tail EventStats) bool {
	if s.Count == 0 {
		return tail.Count == 0 && s == (EventStats{})
	}
	// Even the shortest framed event needs a timestamp, space, byte and LF.
	if s.Count < tail.Count || s.Count > MaxHistoryBytes/22 || !wallClock(s.First) || !wallClock(s.Last) ||
		(s.FirstTXG == nil) != (s.LastTXG == nil) {
		return false
	}
	if s.Count == 1 && (s.First != s.Last || !sameTXG(s.FirstTXG, s.LastTXG)) {
		return false
	}
	if tail.Count > 0 && s.Last != tail.Last || tail.LastTXG != nil && !sameTXG(s.LastTXG, tail.LastTXG) {
		return false
	}
	return s.Count > tail.Count || s.First == tail.First && sameTXG(s.FirstTXG, tail.FirstTXG)
}

func sameTXG(a, b *uint64) bool {
	return a == b || a != nil && b != nil && *a == *b
}

const historyTime = "2006-01-02.15:04:05"

func wallClock(s string) bool {
	t, err := time.Parse(historyTime, s)
	return err == nil && t.Format(historyTime) == s
}

var legacyEvent = regexp.MustCompile(`^\[internal ([a-z_ ]+) txg:([0-9]+)\](?: |$)`)
var namedEvent = regexp.MustCompile(`^\[txg:([0-9]+)\] (.+)$`)
var ioctlErr = regexp.MustCompile(`^    errno: -?[0-9]+$`)

var poolVerbs = []string{"create", "import", "export", "upgrade", "scrub", "replace", "attach", "detach", "add", "remove", "online", "offline", "clear", "set", "split"}
var fsVerbs = []string{"snapshot", "destroy", "create", "rename", "set", "inherit", "clone", "promote", "receive", "send", "rollback", "hold", "release", "bookmark", "allow", "load-key"}

func validCategory(k string, commands bool) bool {
	if commands {
		return k == "other" || slices.Contains(poolVerbs, k) || slices.Contains(fsVerbs, k)
	}
	return slices.Contains(categories, k)
}

// TrueNAS middleware records its own commands with this exact prefix.
var middlewarePrefix = []byte("py-libzfs: ")

// zfs accepts recv as an alias; replication targets log it that way.
var verbAlias = map[string]string{"recv": "receive"}

func commandCategory(command []byte) string {
	command = bytes.TrimPrefix(command, middlewarePrefix)
	tool, args, _ := bytes.Cut(command, []byte(" "))
	var verbs []string
	switch string(tool) {
	case "zpool":
		verbs = poolVerbs
	case "zfs":
		verbs = fsVerbs
	default:
		return "other"
	}
	verb, _, _ := bytes.Cut(bytes.TrimLeft(args, " "), []byte(" "))
	if alias, ok := verbAlias[string(verb)]; ok && string(tool) == "zfs" {
		verb = []byte(alias)
	}
	for _, k := range verbs {
		if string(verb) == k {
			return k
		}
	}
	return "other"
}

// zpool history prints one exact pool header, dated commands and a final
// blank separator. Never interpret command arguments as internal records.
func (d *LogDecoder) command(row []byte) error {
	d.lines++
	if d.lines > MaxCommandLines {
		return ErrLimit
	}
	if d.result.History == nil {
		if d.lines != 1 || d.Pool == "" || string(row) != "History for '"+d.Pool+"':" {
			return ErrFrame
		}
		d.startHistory()
		return nil
	}
	if d.footer {
		return ErrFrame
	}
	if len(row) == 0 {
		d.footer = true
		return nil
	}
	if len(row) < 21 || row[19] != ' ' || !wallClock(string(row[:19])) {
		return ErrFrame
	}
	command := bytes.TrimLeft(row[20:], " \t")
	if len(command) == 0 {
		return ErrFrame
	}
	d.addEvent(Event{Time: string(row[:19]), Category: commandCategory(command)})
	return nil
}

func (d *LogDecoder) startHistory() {
	d.result.History = &History{ByCategory: make(map[string]EventStats)}
	d.result.Events = make([]Event, 0, MaxLogRecords)
}

// dump_history prints unescaped strings. Accept only framed events and
// discard indented ioctl bodies in place. Never resynchronize past an
// unframed continuation or infer a TXG from a command's arguments.
func (d *LogDecoder) event(row []byte) error {
	if d.result.History == nil {
		if string(row) != "History:" {
			return ErrFrame
		}
		d.startHistory()
		return nil
	}
	if bytes.HasPrefix(row, []byte("    ")) {
		switch {
		case d.ioctl == 1 && string(row) == "    input:":
			d.ioctl = 2
		case (d.ioctl == 1 || d.ioctl == 2) && string(row) == "    output:":
			d.ioctl = 3
		case (d.ioctl == 2 || d.ioctl == 3) && bytes.HasPrefix(row, []byte("        ")):
		case d.ioctl > 0 && ioctlErr.Match(row):
			d.ioctl = 0
		default:
			return ErrFrame
		}
		return nil
	}
	d.ioctl = 0
	old := strings.HasPrefix(d.Build, "zfs-2.1.")
	// Only the modern legacy-event printer adds a space before the date.
	padded := !old && row[0] == ' '
	if padded {
		row = row[1:]
	}
	// spa_history timestamps records. Without a date, a command is
	// indistinguishable from a continuation of an unescaped value.
	if len(row) < 21 || row[19] != ' ' || !wallClock(string(row[:19])) {
		return ErrFrame
	}
	e := Event{Time: string(row[:19])}
	row = row[20:]
	legacy := bytes.HasPrefix(row, []byte("[internal "))
	if !old && padded != legacy {
		return ErrFrame
	}
	var tx []byte
	switch {
	case legacy:
		m := legacyEvent.FindSubmatch(row)
		if m == nil {
			return ErrFrame
		}
		tx = m[2]
		e.Category = category(m[1])
	case bytes.HasPrefix(row, []byte("[txg:")):
		m := namedEvent.FindSubmatch(row)
		if old || m == nil {
			return ErrFrame
		}
		tx = m[1]
		e.Category = category(m[2])
	case bytes.HasPrefix(row, []byte("ioctl ")):
		if old || len(row) == 6 {
			return ErrFrame
		}
		d.ioctl = 1
		e.Category = category(row[6:])
	default:
		e.Category = "other"
		// CORE can retain leading spaces in the logged command. Never
		// trim before matching the timestamp, internal or ioctl framing.
		tool, args, _ := bytes.Cut(bytes.TrimLeft(row, " "), []byte(" "))
		if string(tool) == "zpool" || string(tool) == "zfs" {
			e.Category = category(args)
		}
	}
	if tx != nil {
		n, err := strconv.ParseUint(string(tx), 10, 64)
		if err != nil {
			return ErrFrame
		}
		e.TXG = &n
	}
	d.addEvent(e)
	return nil
}

func (d *LogDecoder) addEvent(e Event) {
	d.result.History.add(e)
	if len(d.result.Events) < MaxLogRecords {
		d.result.Events = append(d.result.Events, e)
	} else {
		d.result.Events[d.next] = e
		d.next = (d.next + 1) % MaxLogRecords
	}
}

var categories = []string{"create", "snapshot", "destroy", "set property", "import", "export", "scrub", "upgrade", "other"}

func category(b []byte) string {
	for _, prefix := range []string{"pool ", "vdev ", "filesystem version "} {
		if rest, ok := bytes.CutPrefix(b, []byte(prefix)); ok {
			b = rest
			break
		}
	}
	if string(b) == "property set" || bytes.HasPrefix(b, []byte("property set ")) {
		return "set property"
	}
	verb, _, _ := bytes.Cut(b, []byte(" "))
	switch string(verb) {
	case "set", "set_prop", "set_props":
		return "set property"
	case "snap":
		return "snapshot"
	}
	for _, k := range categories {
		if string(verb) == k {
			return k
		}
	}
	return "other"
}
