// Package sharing decodes the aggregate-only zdb DDT and BRT printers.
// See DESIGN.md (Sharing boundary) for source versions and wire units.
package sharing

import (
	"errors"
	"fmt"
	"math/bits"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	MaxLine    = 256
	MaxBytes   = 32 << 20
	MaxEntries = 65536
	MaxVdevs   = 256
)

func ValidDedupRatio(s string) bool { return fixed.MatchString(s) && s[0] != '0' }

var ErrFormat = errors.New("unknown or incomplete sharing report")
var release = regexp.MustCompile(`^zfs-2\.([123])\.[0-9]+(?:[-+][A-Za-z0-9.+_~-]+)?$`)

func Version(build string) int {
	if m := release.FindStringSubmatch(build); m != nil {
		return int(m[1][0] - '0')
	}
	return 0
}

type Report struct {
	Empty, Unsupported bool
	Tables             []Table
	Ratio              *Ratios
	Histogram          []Bucket // final row is the printed Total
	Clone              *Clone
	Vdevs              []Vdev
}

type Table struct {
	Checksum           string
	Fast, Flat, Logged bool
	LogsNotCreated     bool `json:",omitempty"` // both slots printed, neither object allocated
	Classes            []Class
	Logs               []Log
}
type Class struct {
	Name            string
	Entries         uint64
	PerEntry, Total *Sizes // mutually exclusive; never multiply to recover totals
}
type Sizes struct{ Disk, Fill uint64 }
type Log struct {
	Length, TXG, Entries uint64
	Flushing, Checkpoint bool
}
type Ratios struct{ Dedup, Compress, Copies, Combined string }

// libzutil uses rounded, five-character quantities even with -P. Preserve
// their precision and units, not a false integer byte count.
type Bucket struct {
	Refcnt                string
	Allocated, Referenced [4]string
}
type Clone struct {
	Used, Saved uint64
	Ratio       string
}
type Vdev struct {
	ID     uint64
	Counts *Counts
} // nil means explicitly empty
type Counts struct{ Refs, Used, Saved uint64 }

var checksums = []string{"fletcher2", "fletcher4", "sha256", "sha512", "skein", "edonr", "blake3"}
var classes = []string{"ditto", "duplicate", "unique"}

const decimal = `(0|[1-9][0-9]{0,19})`
const ratio = `((?:0|[1-9][0-9]{0,19})\.[0-9]{2})`

var (
	header     = regexp.MustCompile(`^DDT-([a-z0-9]+): version=([01]) \[(LEGACY|FDT)\]; flags=0x0([0-3])( \[FLAT\]| \[LOG\]| \[FLAT LOG\])?; rootobj=` + decimal + `$`)
	oldClass   = regexp.MustCompile(`^DDT-([a-z0-9]+)-zap-([a-z]+): ` + decimal + ` entries, size ` + decimal + ` on disk, ` + decimal + ` in core$`)
	newClass   = regexp.MustCompile(`^DDT-([a-z0-9]+)-zap-([a-z]+): dspace=` + decimal + `; mspace=` + decimal + `; entries=` + decimal + `$`)
	logRow     = regexp.MustCompile(`^DDT-log-([a-z0-9]+)-([01]): flags=0x0([013])( \[FLUSHING\]| \[FLUSHING CHECKPOINT\])?; obj=` + decimal + `; len=` + decimal + `; txg=` + decimal + `; entries=` + decimal + `$`)
	checkpoint = regexp.MustCompile(`^    checkpoint: [0-9a-f]{16}(:[0-9a-f]{16}){4}$`)
	ratios     = regexp.MustCompile(`^dedup = ` + ratio + `, compress = ` + ratio + `, copies = ` + ratio + `, dedup \* compress / copies = ` + ratio + `$`)
	summary    = regexp.MustCompile(`^BRT: used ` + decimal + `; saved ` + decimal + `; ratio ` + ratio + `x$`)
	vdev       = regexp.MustCompile(`^BRT: vdev ` + decimal + `: (?:empty|refcnt ` + decimal + `; used ` + decimal + `; saved ` + decimal + `)$`)
	scaled     = regexp.MustCompile(`^[1-9][0-9]{0,3}(?:\.[0-9]{1,2})?[KMGTPE]$`)
	fixed      = regexp.MustCompile(`^` + ratio + `$`)
)

type Decoder struct {
	Flag               string
	Version            int
	report             Report
	heading            int
	needKey, badNumber bool
}

func (d *Decoder) number(s string) uint64 {
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		d.badNumber = true
	}
	return n
}

func (d *Decoder) Line(raw []byte) error {
	if d.needKey {
		// A checkpoint key can appear even at -D. Match in scratch only.
		if !checkpoint.Match(raw) {
			return ErrFormat
		}
		d.needKey = false
		return nil
	}
	if len(raw) == 0 {
		return nil
	}
	if len(raw) > MaxLine {
		return ErrFormat
	}
	r := &d.report
	if r.Empty || r.Unsupported || r.Ratio != nil {
		return ErrFormat
	}
	if d.Flag == "-T" || d.Flag == "-TT" {
		return d.brt(string(raw))
	}
	line := string(raw)
	if d.heading > 0 && d.heading <= len(headings) {
		if line != headings[d.heading-1] {
			return ErrFormat
		}
		d.heading++
		return nil
	}
	if m := ratios.FindStringSubmatch(line); m != nil {
		r.Ratio = &Ratios{m[1], m[2], m[3], m[4]}
		return nil
	}
	if d.heading > 0 {
		return d.bucket(line)
	}
	switch line {
	case "All DDTs are empty":
		r.Empty = true
		return nil
	case "DDT histogram (aggregated over all DDTs):":
		if d.Flag != "-DD" {
			return ErrFormat
		}
		d.heading = 1
		return nil
	}
	if d.Version == 3 {
		if m := header.FindStringSubmatch(line); m != nil {
			flags := d.number(m[4])
			root := d.number(m[6])
			fast := m[2] == "1"
			if m[5] != []string{"", " [FLAT]", " [LOG]", " [FLAT LOG]"}[flags] ||
				fast && (m[3] != "FDT" || root <= 1) || !fast && (m[3] != "LEGACY" || flags != 0 || root != 1) {
				return ErrFormat
			}
			return d.start(Table{Checksum: m[1], Fast: fast, Flat: flags&1 != 0, Logged: flags&2 != 0})
		}
		if len(r.Tables) == 0 {
			return ErrFormat
		}
		t := &r.Tables[len(r.Tables)-1]
		if m := logRow.FindStringSubmatch(line); m != nil {
			flags := d.number(m[3])
			if !t.Logged || t.Checksum != m[1] || d.number(m[2]) != uint64(len(t.Logs)) ||
				m[4] != []string{"", " [FLUSHING]", "", " [FLUSHING CHECKPOINT]"}[flags] {
				return ErrFormat
			}
			// Creation is atomic per table. Keep the pair state, not object IDs.
			uncreated := d.number(m[5]) == 0
			if len(t.Logs) == 0 {
				t.LogsNotCreated = uncreated
			} else if t.LogsNotCreated != uncreated {
				return ErrFormat
			}
			d.needKey = flags == 3
			t.Logs = append(t.Logs, Log{d.number(m[6]), d.number(m[7]), d.number(m[8]), flags != 0, d.needKey})
			return nil
		}
		m := newClass.FindStringSubmatch(line)
		if m == nil || m[1] != t.Checksum || len(t.Logs) > 0 {
			return ErrFormat
		}
		t.Classes = append(t.Classes, Class{Name: m[2], Entries: d.number(m[5]), Total: &Sizes{d.number(m[3]), d.number(m[4])}})
	} else {
		m := oldClass.FindStringSubmatch(line)
		if m == nil {
			return ErrFormat
		}
		if len(r.Tables) == 0 || r.Tables[len(r.Tables)-1].Checksum != m[1] {
			if err := d.start(Table{Checksum: m[1]}); err != nil {
				return err
			}
		}
		t := &r.Tables[len(r.Tables)-1]
		t.Classes = append(t.Classes, Class{Name: m[2], Entries: d.number(m[3]), PerEntry: &Sizes{d.number(m[4]), d.number(m[5])}})
	}
	if len(r.Tables[len(r.Tables)-1].Classes) > len(classes) {
		return ErrFormat
	}
	return nil
}

func (d *Decoder) start(t Table) error {
	if len(d.report.Tables) >= len(checksums) || !slices.Contains(checksums, t.Checksum) {
		return ErrFormat
	}
	d.report.Tables = append(d.report.Tables, t)
	return nil
}

var headings = []string{
	"bucket              allocated                       referenced",
	"______   ______________________________   ______________________________",
	"refcnt   blocks   LSIZE   PSIZE   DSIZE   blocks   LSIZE   PSIZE   DSIZE",
	"------   ------   -----   -----   -----   ------   -----   -----   -----",
}

func (d *Decoder) bucket(line string) error {
	rows := d.report.Histogram
	if len(rows) >= 65 || strings.IndexFunc(line, func(r rune) bool { return r < 32 || r > 126 }) >= 0 {
		return ErrFormat
	}
	f := strings.Fields(line)
	if len(f) != 9 {
		return ErrFormat
	}
	b := Bucket{f[0], [4]string(f[1:5]), [4]string(f[5:])}
	if !b.valid() || len(rows) > 0 && rows[len(rows)-1].Refcnt == "Total" {
		return ErrFormat
	}
	d.report.Histogram = append(rows, b)
	return nil
}

func (d *Decoder) brt(line string) error {
	r := &d.report
	if r.Clone == nil {
		switch line {
		case "BRT: unsupported on this pool":
			r.Unsupported = true
		case "BRT: empty":
			r.Empty = true
		default:
			m := summary.FindStringSubmatch(line)
			if m == nil {
				return ErrFormat
			}
			r.Clone = &Clone{d.number(m[1]), d.number(m[2]), m[3]}
		}
		return nil
	}
	m := vdev.FindStringSubmatch(line)
	if d.Flag != "-TT" || m == nil || len(r.Vdevs) >= MaxVdevs {
		return ErrFormat
	}
	v := Vdev{ID: d.number(m[1])}
	if m[2] != "" {
		v.Counts = &Counts{d.number(m[2]), d.number(m[3]), d.number(m[4])}
	}
	r.Vdevs = append(r.Vdevs, v)
	return nil
}

func (d *Decoder) Finish() (*Report, error) {
	if d.needKey || d.badNumber || !d.report.Valid(d.Flag, d.Version) {
		return nil, ErrFormat
	}
	return &d.report, nil
}

func (r *Report) Valid(flag string, version int) bool {
	if version < 1 || version > 3 {
		return false
	}
	if flag == "-T" || flag == "-TT" {
		if version < 2 || len(r.Tables) != 0 || r.Ratio != nil || len(r.Histogram) != 0 {
			return false
		}
		if r.Clone == nil {
			return r.Empty != r.Unsupported && len(r.Vdevs) == 0
		}
		if r.Empty || r.Unsupported || !fixed.MatchString(r.Clone.Ratio) {
			return false
		}
		if flag == "-T" {
			return len(r.Vdevs) == 0
		}
		used, saved := r.Clone.Used, r.Clone.Saved
		for i, v := range r.Vdevs {
			if v.ID != uint64(i) {
				return false
			}
			if c := v.Counts; c != nil {
				if c.Used > used || c.Saved > saved {
					return false
				}
				used -= c.Used
				saved -= c.Saved
			}
		}
		return len(r.Vdevs) > 0 && len(r.Vdevs) <= MaxVdevs && used == 0 && saved == 0
	}
	if flag != "-D" && flag != "-DD" || r.Unsupported || r.Clone != nil || len(r.Vdevs) != 0 {
		return false
	}
	prev := -1
	populated := false
	for _, t := range r.Tables {
		index := slices.Index(checksums, t.Checksum)
		if index <= prev || version == 1 && t.Checksum == "blake3" || t.Fast && version != 3 || !t.Fast && (t.Logged || t.Flat) {
			return false
		}
		prev = index
		if t.Logged && (len(t.Logs) != 2 || t.Logs[0].Flushing == t.Logs[1].Flushing) || !t.Logged && len(t.Logs) != 0 {
			return false
		}
		// Before the first append zdb prints both initial slots (ddt_log.c:749-760).
		if t.LogsNotCreated && (!t.Logged || len(t.Classes) != 0 || t.Logs[0] != (Log{}) || t.Logs[1] != (Log{Flushing: true})) {
			return false
		}
		// A 2.3 logged FDT can have zero live references while deletes
		// still shadow this table's on-disk ZAP entries (ddt_stats.c:121).
		var logged uint64
		for _, l := range t.Logs {
			if l.Checkpoint && !l.Flushing {
				return false
			}
			var carry uint64
			logged, carry = bits.Add64(logged, l.Entries, 0)
			if carry != 0 {
				return false
			}
		}
		populated = populated || logged > 0
		last := -1
		for _, c := range t.Classes {
			order := slices.Index(classes, c.Name)
			if order <= last || c.Entries == 0 || (c.Total != nil) != (version == 3) || (c.PerEntry != nil) == (version == 3) {
				return false
			}
			if r.Empty {
				if c.Entries > logged {
					return false // each stale key needs a log record in this table
				}
				logged -= c.Entries
			}
			last = order
			populated = true
		}
	}
	if r.Empty {
		return r.Ratio == nil && len(r.Histogram) == 0
	}
	if !populated || r.Ratio == nil {
		return false
	}
	for _, s := range []string{r.Ratio.Dedup, r.Ratio.Compress, r.Ratio.Copies, r.Ratio.Combined} {
		if !fixed.MatchString(s) {
			return false
		}
	}
	if flag == "-D" {
		return len(r.Histogram) == 0
	}
	return validBuckets(r.Histogram)
}

func validBuckets(rows []Bucket) bool {
	if len(rows) < 2 || len(rows) > 65 {
		return false
	}
	var prev uint64
	for i, b := range rows {
		if i == len(rows)-1 {
			if b.Refcnt != "Total" {
				return false
			}
		} else {
			n := bucketFloor(b.Refcnt)
			if n <= prev {
				return false
			}
			prev = n
		}
		if !b.valid() {
			return false
		}
	}
	return true
}

func (b Bucket) valid() bool {
	if b.Refcnt != "Total" && bucketFloor(b.Refcnt) == 0 {
		return false
	}
	for _, fields := range [][4]string{b.Allocated, b.Referenced} {
		for j, s := range fields {
			if len(s) > 5 {
				return false
			}
			if scaled.MatchString(s) {
				continue
			}
			if j != 0 {
				var ok bool
				s, ok = strings.CutSuffix(s, "B")
				if !ok {
					return false
				}
			}
			n, err := strconv.ParseUint(s, 10, 10)
			if err != nil || strconv.FormatUint(n, 10) != s || j == 0 && n == 0 {
				return false
			}
		}
	}
	return true
}

func bucketFloor(s string) uint64 {
	if len(s) == 0 || len(s) > 5 {
		return 0
	}
	shift := 0
	if i := strings.IndexByte("KMGTPE", s[len(s)-1]); i >= 0 {
		shift = 10 * (i + 1)
		s = s[:len(s)-1]
	}
	n, err := strconv.ParseUint(s, 10, 10)
	if err != nil || strconv.FormatUint(n, 10) != s || bits.OnesCount64(n) != 1 || bits.Len64(n)+shift > 64 {
		return 0
	}
	return n << shift
}

// Budget is for admission only. On legacy builds n*(floor(size/n)+1)
// bounds the true size from above. Never report this as an observation.
func (r *Report) Budget() error {
	if r.Empty {
		return errors.New("DDT empty; no histogram")
	}
	entries, disk, fill := uint64(MaxEntries), uint64(MaxBytes), uint64(MaxBytes)
	for _, t := range r.Tables {
		for _, c := range t.Classes {
			if c.Entries == 0 || c.Entries > entries {
				return errEntries
			}
			entries -= c.Entries
			if s := c.PerEntry; s != nil {
				if s.Disk >= disk/c.Entries || s.Fill >= fill/c.Entries {
					return errSize
				}
				disk -= (s.Disk + 1) * c.Entries
				fill -= (s.Fill + 1) * c.Entries
			} else {
				if c.Total == nil || c.Total.Disk > disk || c.Total.Fill > fill {
					return errSize
				}
				disk -= c.Total.Disk
				fill -= c.Total.Fill
			}
		}
		for _, l := range t.Logs {
			if l.Entries > entries {
				return errEntries
			}
			entries -= l.Entries
			if l.Length > disk {
				return errSize
			}
			disk -= l.Length
		}
	}
	return nil
}

var errEntries = fmt.Errorf("DDT exceeds %d entries including logs", MaxEntries)
var errSize = errors.New("DDT disk/log or fill budget exceeds 32 MiB")
