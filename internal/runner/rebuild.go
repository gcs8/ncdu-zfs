package runner

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/zdbcache"
)

// VdevCost describes one top-level row in a validated summary. The
// allowlist takes no device argument from the terminal or a deep cache.
type VdevCost struct {
	ID, Bytes uint64
	Slabs     int
	At        time.Time
}

type rebuild struct {
	summary     Inspection
	backend     Runner
	cost        VdevCost
	host, build string
	ordinal     int
}

func (d *rebuild) matches(q Inspection) bool {
	q.Flag = d.summary.Flag
	q.deep = nil
	return q == d.summary
}

func (q Inspection) CheckBudget() error {
	if q.deep == nil {
		return errDenied
	}
	d := q.deep
	current, err := d.read()
	if err != nil {
		return err
	}
	if current != d.cost {
		return errors.New("summary changed; reselect the vdev")
	}
	return current.allowed()
}

func (v VdevCost) allowed() error {
	if age := time.Since(v.At); age < 0 || age > 5*time.Minute {
		return errors.New("summary expired; refresh 1 or 2 with r")
	}
	switch {
	case v.ID >= 4096:
		return errDenied
	case v.Slabs <= 0:
		return fmt.Errorf("vdev %d has no slabs to reconstruct", v.ID)
	case v.Slabs > 4096:
		return fmt.Errorf("vdev %d: %d slabs exceed the 4096 limit", v.ID, v.Slabs)
	case v.Bytes > 512<<20:
		return fmt.Errorf("vdev %d: %d map bytes exceed 512 MiB", v.ID, v.Bytes)
	}
	return nil
}

// Reconstruct accepts only an ordinal into the private summary cache, not
// an ID, estimated cost or argv supplied by a caller.
func (q Inspection) Reconstruct(r Runner, host, build string, at time.Time, index int) (Inspection, error) {
	if _, err := q.Argv(); err != nil || (q.Flag != "-m" && q.Flag != "-mm") || index < 0 || index >= 4096 {
		return Inspection{}, errDenied
	}
	switch b := r.(type) {
	case *SSH:
		if b.host != host {
			return Inspection{}, errDenied
		}
	case *Record, *Replay:
		return Inspection{}, ErrEvidenceMode
	case Local, *Local:
		if host != "" {
			return Inspection{}, errDenied
		}
	}
	d := &rebuild{summary: q, backend: r, host: host, build: build, ordinal: index}
	cost, err := d.read()
	if err != nil {
		return Inspection{}, err
	}
	if !cost.At.Equal(at) {
		return Inspection{}, errSummary
	}
	if err = cost.allowed(); err != nil {
		return Inspection{}, err
	}
	d.cost = cost
	q.deep = d
	q.Flag = "-mmm"
	return q, nil
}

var errSummary = errors.New("missing or changed slab summary; refresh 1 or 2 with r")

// Decode only the budget fields. Require explicit fields even for zero:
// an omitted length must not turn an expensive map into a free read.
func (d *rebuild) read() (VdevCost, error) {
	var zero VdevCost
	dir, err := zdbcache.Dir(d.summary.GUID, false)
	if err != nil {
		return zero, errSummary
	}
	defer dir.Close()
	file := d.summary.CacheFile(d.host, d.build)
	raw, err := zdbcache.Read(dir, file, 64<<20)
	if err != nil {
		return zero, errSummary
	}
	var capture struct {
		Source    string
		At        time.Time
		Allocator struct {
			Vdevs []struct {
				ID    *uint64
				Slabs []struct{ Length *uint64 }
			}
		}
	}
	if json.Unmarshal(raw, &capture) != nil || capture.Source != file ||
		len(capture.Allocator.Vdevs) > 4096 || d.ordinal >= len(capture.Allocator.Vdevs) {
		return zero, errSummary
	}
	v := capture.Allocator.Vdevs[d.ordinal]
	if v.ID == nil || *v.ID != uint64(d.ordinal) {
		return zero, errSummary
	}
	cost := VdevCost{ID: *v.ID, At: capture.At, Slabs: len(v.Slabs)}
	for _, s := range v.Slabs {
		if s.Length == nil || *s.Length > math.MaxUint64-cost.Bytes {
			return zero, errSummary
		}
		cost.Bytes += *s.Length
	}
	return cost, nil
}

func (q Inspection) MatchesSource(host, build string) bool {
	return (q.logs == nil || q.logs.host == host && q.logs.build == build) && (q.share == nil || q.share.build == build) && (q.deep == nil || q.deep.host == host && q.deep.build == build)
}

func (q Inspection) CacheFile(host, build string) string {
	a, _ := q.Argv()
	// The selected decimal ID is already in argv. Reuse one file per
	// target rather than leaking a file for every summary timestamp.
	key, _ := json.Marshal([]any{host, build, q.GUID, q.Leaf, a})
	if q.logs != nil {
		key, _ = json.Marshal([]any{host, build, q.GUID, q.logs.guid, q.logs.target, a})
		switch q.Flag {
		case block.CommandHistory:
			return fmt.Sprintf("commands-v1-%x.json", sha256.Sum256(key))
		case "-h":
			return fmt.Sprintf("logs-v3-%x.json", sha256.Sum256(key))
		}
		return fmt.Sprintf("logs-v1-%x.json", sha256.Sum256(key))
	}
	if q.Allocator() {
		return fmt.Sprintf("allocator-v2-%x.json", sha256.Sum256(key))
	}
	return fmt.Sprintf("evidence-v1-%x.json", sha256.Sum256(key))
}

func (q Inspection) Budget() VdevCost {
	if q.deep == nil {
		return VdevCost{}
	}
	return q.deep.cost
}
