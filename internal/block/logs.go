package block

import (
	"bytes"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const MaxLogRecords = 16384

var logBuild = regexp.MustCompile(`^zfs-2\.(?:1\.14|2\.2|3\.9)(?:[-+][A-Za-z0-9.+_~-]+)?$`)

func LogBuild(build string) bool { return logBuild.MatchString(build) }

// Logs contains only the projected observation. An absent header is a
// hole, not an assertion about sync writes. No counts means zdb printed
// no histogram (it can even skip zil_parse for a checkpoint).
type Logs struct {
	Intent *Intent `json:",omitempty"`
	Events []Event
}
type Intent struct {
	Creation uint64
	Header   *ZILHeader
	Counts   map[string]uint64
}
type ZILHeader struct{ ClaimTXG, ClaimBlock, ClaimRecord, Replay, Flags uint64 }
type Event struct {
	Time     string // host wall clock, not UTC; empty if zdb omitted it
	TXG      *uint64
	Category string
}

type LogDecoder struct {
	Flag, Build    string
	Target         Target
	result         Logs
	zil            censusZIL
	lastSeq        uint64
	remap, history bool
	ioctl          int
}

func (d *LogDecoder) Line(row []byte) error {
	if len(row) > MaxCensusLine {
		return ErrLimit
	}
	if len(row) == 0 {
		return nil
	}
	if bytes.ContainsAny(row, "\x00\r\n") {
		return ErrFrame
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
	if d.Flag == "-h" {
		if !d.history {
			return nil, ErrFrame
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
	if flag == "-h" {
		if v != nil || l.Events == nil || len(l.Events) > MaxLogRecords {
			return false
		}
		for _, e := range l.Events {
			if e.Time == "" && strings.HasPrefix(build, "zfs-2.1.") ||
				e.Time != "" && !wallClock(e.Time) || !slices.Contains(categories, e.Category) {
				return false
			}
		}
		return true
	}
	if flag != "-i" && flag != "-ii" || v == nil || v.Creation == 0 || l.Events != nil {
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

const historyTime = "2006-01-02.15:04:05"

func wallClock(s string) bool {
	t, err := time.Parse(historyTime, s)
	return err == nil && t.Format(historyTime) == s
}

var legacyEvent = regexp.MustCompile(`^\[internal ([a-z_ ]+) txg:([0-9]+)\](?: |$)`)
var namedEvent = regexp.MustCompile(`^\[txg:([0-9]+)\] (.+)$`)
var ioctlErr = regexp.MustCompile(`^    errno: -?[0-9]+$`)

// dump_history prints unescaped strings. Accept only framed events and
// discard indented ioctl bodies in place. Never resynchronize past an
// unframed continuation or infer a TXG from a command's arguments.
func (d *LogDecoder) event(row []byte) error {
	if !d.history {
		if string(row) != "History:" {
			return ErrFrame
		}
		d.history = true
		d.result.Events = []Event{}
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
	if len(d.result.Events) >= MaxLogRecords {
		return ErrLimit
	}
	d.ioctl = 0
	old := strings.HasPrefix(d.Build, "zfs-2.1.")
	var e Event
	// 2.2/2.3 prefix only the legacy printer with one additional space.
	padded := !old && row[0] == ' ' && (bytes.HasPrefix(row, []byte("  [internal ")) || len(row) > 21 && bytes.HasPrefix(row[21:], []byte("[internal ")))
	if padded {
		row = row[1:]
	}
	if !old && row[0] == ' ' {
		row = row[1:]
	} else {
		if len(row) < 21 || row[19] != ' ' || !wallClock(string(row[:19])) {
			return ErrFrame
		}
		e.Time = string(row[:19])
		row = row[20:]
	}
	if len(row) == 0 || row[0] == ' ' && e.Time == "" {
		return ErrFrame
	}
	var tx []byte
	switch {
	case bytes.HasPrefix(row, []byte("[internal ")):
		m := legacyEvent.FindSubmatch(row)
		if m == nil || !old && !padded {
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
	d.result.Events = append(d.result.Events, e)
	return nil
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
