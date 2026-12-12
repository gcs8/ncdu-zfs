package zfs

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
)

// One visible tab consumes one bounded query. Never infer the remote OS
// from the client, or replace a missing interval sample with a lifetime rate.
type Feed int

const (
	ARC Feed = iota
	TXGs
	Maintenance
	IO
	Latency
	Queues
	Requests
	Waits
	Trim
	FeedCount
)

func (f Feed) Command(pool string, bsd bool) ([]string, error) {
	if !runner.ValidDataset(pool) || strings.Contains(pool, "/") {
		return nil, errors.New("invalid meter pool")
	}
	var a []string
	switch f {
	case ARC:
		a = []string{"cat", "/proc/spl/kstat/zfs/arcstats"}
		if bsd {
			a = []string{"sysctl", "-q", "kstat.zfs.misc.arcstats"}
		}
	case TXGs, Trim:
		file, key := "txgs", "txgs"
		if f == Trim {
			file, key = "iostats", "misc.iostats"
		}
		a = []string{"cat", "/proc/spl/kstat/zfs/" + pool + "/" + file}
		if bsd {
			if strings.Contains(pool, ".") {
				return nil, errors.New("ambiguous FreeBSD kstat pool")
			}
			a = []string{"sysctl", "-q", "kstat.zfs." + pool + "." + key}
		}
	case Maintenance:
		a = []string{"zpool", "status", "-t", pool}
	case IO, Latency, Queues, Requests, Waits:
		flags := [...]string{IO: "-Hpvy", Latency: "-Hpvly", Queues: "-Hpvqy", Requests: "-Hpvry", Waits: "-Hpvwy"}
		a = []string{"zpool", "iostat", flags[f], pool, "1", "1"}
	default:
		return nil, errors.New("unknown meter")
	}
	return a, runner.Check(a)
}

// IO rows contain integer columns in zpool's printed order, with -1 for
// the literal dash (not measured). Histogram rows begin with a bin edge.
type IODevice struct {
	Name string
	Rows [][]int64
}
type TXG struct{ ID, Birth, Dirty, Open, Quiesce, Wait, Sync int64 }
type MeterSample struct {
	Counters map[string]int64
	TXGs     []TXG
	Status   []string
	Devices  []IODevice
}

const MaxDevices = 128

func (c Collector) Meter(ctx context.Context, f Feed, pool string, bsd bool) (MeterSample, error) {
	var m MeterSample
	a, err := f.Command(pool, bsd)
	if err != nil {
		return m, err
	}
	res, err := runner.Poll(ctx, c.Runner, a)
	if err != nil {
		return m, err
	}
	if res.Exit != 0 {
		return m, fmt.Errorf("%s exited %d; feed unavailable", a[0], res.Exit)
	}
	switch f {
	case ARC, Trim:
		prefix := "kstat.zfs.misc.arcstats."
		if f == Trim && bsd {
			prefix = a[2] + "."
		}
		m.Counters = parseKstats(res.Stdout, prefix)
		key := "size"
		if f == Trim {
			key = "trim_bytes_written"
		}
		if _, ok := m.Counters[key]; !ok {
			err = errors.New("missing kstat counters")
		}
	case TXGs:
		m.TXGs, err = parseTXGs(res.Stdout, pool)
	case Maintenance:
		m.Status, err = parseMaintenance(res.Stdout, pool)
	default:
		m.Devices, err = parseIO(res.Stdout, pool, f)
	}
	return m, err
}

func parseTXGs(data []byte, pool string) ([]TXG, error) {
	var rows []TXG
	header := false
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if line == "" || line == "kstat.zfs."+pool+".txgs:" {
			continue
		}
		fields := strings.Fields(line)
		if !header {
			if strings.Join(fields, " ") != "txg birth state ndirty nread nwritten reads writes otime qtime wtime stime" {
				return nil, errors.New("unknown txgs header")
			}
			header = true
			continue
		}
		if len(fields) != 12 {
			return nil, errors.New("invalid txgs row")
		}
		// S is still syncing. Only C has final dirty bytes and sync time;
		// admitting S would hide C when the next table is deduplicated.
		if fields[2] != "C" {
			continue
		}
		var tx TXG
		for i, dst := range []*int64{&tx.ID, &tx.Birth, nil, &tx.Dirty, nil, nil, nil, nil, &tx.Open, &tx.Quiesce, &tx.Wait, &tx.Sync} {
			if dst != nil && model.NumberInto(dst, fields[i]) == nil {
				return nil, errors.New("invalid txg counter")
			}
		}
		if len(rows) > 0 && tx.ID <= rows[len(rows)-1].ID {
			return nil, errors.New("unordered txg history")
		}
		rows = append(rows, tx)
	}
	if !header {
		return nil, errors.New("missing txgs header")
	}
	if len(rows) > 120 {
		rows = slices.Clone(rows[len(rows)-120:])
	}
	return rows, nil
}

// Preserve OpenZFS's own phases, percentages and estimates. A missing
// scan/trim line is not a zero percent or a completed scan.
func parseMaintenance(data []byte, pool string) ([]string, error) {
	var rows []string
	var matched, progress, devices, scan, config bool
	for raw := range strings.Lines(string(data)) {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		// Indented rows are data, even if the device is named pool:1 or errors:1.
		var key, value string
		if !strings.HasPrefix(raw, "\t") {
			key, value, _ = strings.Cut(line, ":")
		}
		switch key {
		case "pool":
			if matched || strings.TrimSpace(value) != pool {
				return nil, errors.New("wrong status pool")
			}
			matched = true
		case "scan", "remove", "removal", "rebuild", "checkpoint", "expand":
			progress = true
			if key == "scan" {
				scan = true
			}
			rows = append(rows, line)
		case "config":
			devices = true
			config = true
			progress = false
		case "errors":
			rows = append(rows, line)
			devices = false
			progress = false
		case "state", "status", "action", "see":
			progress = false
		default:
			if progress {
				rows = append(rows, "  "+line)
			} else if devices && strings.HasPrefix(raw, "\t") {
				rows = append(rows, strings.Join(strings.Fields(line), " "))
			}
		}
		if len(rows) > MaxDevices+16 {
			return nil, errors.New("status display limit exceeded")
		}
	}
	if !matched || !config || len(rows) == 0 {
		return nil, errors.New("incomplete pool status")
	}
	if !scan {
		rows = append([]string{"Scan: no scan line reported"}, rows...)
	}
	return rows, nil
}

func parseIO(data []byte, pool string, f Feed) ([]IODevice, error) {
	hist := f == Requests || f == Waits
	var devices []IODevice
	// OpenZFS 2.1 lacks the trailing rebuild columns.
	width := [...]int{IO: 7, Latency: 17, Queues: 19, Requests: 13, Waits: 11}[f]
	extra := [...]int{IO: 0, Latency: 1, Queues: 2, Requests: 2, Waits: 1}[f]
	// Both reviewed layouts print all latency bins, or request bins
	// from 512 B through 16 MiB. Reject an early EOF even on one pool.
	expected := 1
	if f == Requests {
		expected = 16
	} else if f == Waits {
		expected = 37
	}
	columns := 0
	for raw := range strings.Lines(string(data)) {
		line := strings.TrimSuffix(raw, "\n")
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if !hist || len(fields) == 1 {
			if len(devices) >= MaxDevices {
				return nil, errors.New("more than 128 devices")
			}
			if fields[0] == "" || len(devices) == 0 && fields[0] != pool {
				return nil, errors.New("wrong iostat pool")
			}
			devices = append(devices, IODevice{Name: fields[0]})
			if hist {
				continue
			}
		}
		if columns == 0 {
			columns = len(fields)
		}
		if len(devices) == 0 || len(fields) != columns || columns != width && columns != width+extra {
			return nil, errors.New("unknown iostat layout")
		}
		if !hist {
			fields = fields[1:]
		}
		values := make([]int64, len(fields))
		var sum int64
		for i, s := range fields {
			if s == "-" && (f == Latency && i >= 6 || !hist && i < 2) {
				values[i] = -1
				continue
			}
			n, err := strconv.ParseInt(s, 10, 64)
			if err != nil || n < 0 {
				return nil, errors.New("invalid iostat counter")
			}
			if hist && i > 0 {
				if n > math.MaxInt64-sum {
					return nil, errors.New("iostat bin overflow")
				}
				sum += n
			}
			values[i] = n
		}
		d := &devices[len(devices)-1]
		if hist {
			n := len(d.Rows)
			edge := int64(512) << n
			if f == Waits {
				edge = (int64(2) << n) - 1
			}
			if n >= expected || values[0] != edge {
				return nil, errors.New("invalid iostat bin")
			}
		}
		d.Rows = append(d.Rows, values)
	}
	if len(devices) == 0 {
		return nil, errors.New("empty iostat")
	}
	for _, d := range devices {
		if len(d.Rows) != expected {
			return nil, errors.New("incomplete iostat")
		}
	}
	return devices, nil
}
