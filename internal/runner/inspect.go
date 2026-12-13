package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
)

// Objects is a capability issued only by a successful, typed MOS-directory
// read. Serialized evidence is never an authority to select a MOS object.
type Objects struct {
	ids               [3]string
	pool, guid, cache string
	backend           Runner
}

func (o Objects) IDs() []string {
	if o.ids[0] == "" {
		return nil
	}
	if o.ids[2] == "" {
		return slices.Clone(o.ids[:2])
	}
	return slices.Clone(o.ids[:])
}

type Inspection struct {
	Pool, GUID, Cache, Flag string
	Sudo                    bool
	Leaf                    Leaf
	Objects                 Objects
	deep                    *rebuild
}

func decimalID(s string) bool {
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && n != 0 && strconv.FormatUint(n, 10) == s
}

// Argv is the complete streaming-only allowlist. No free-form options,
// numeric ranges, user-entered device paths or recording backend.
func (q Inspection) Argv() ([]string, error) {
	if !validPool(q.Pool) || !decimalID(q.GUID) || !cachePath(q.Cache) || q.deep != nil && q.Flag != "-mmm" {
		return nil, errDenied
	}
	a := []string{"zdb", "-U", q.Cache, "-P", q.Flag}
	if q.Sudo {
		a = append([]string{"sudo", "-n"}, a...)
	}
	switch q.Flag {
	case "-C", "-u", "-m", "-mm":
		a = append(a, q.Pool)
	case "-mmm":
		if q.deep == nil || !q.deep.matches(q) {
			return nil, errDenied
		}
		a = append(a, q.Pool, strconv.FormatUint(q.deep.cost.ID, 10))
	case "-l", "-lu":
		if !device(q.Leaf.Path) || !resolvedDisk.MatchString(q.Leaf.Resolved) || !decimalID(q.Leaf.GUID) {
			return nil, errDenied
		}
		a = append(a, q.Leaf.Path)
	case "-dddd":
		a = append(a, q.Pool)
		o := q.Objects
		if o == (Objects{}) {
			return append(a, "1"), nil
		}
		if o.pool != q.Pool || o.guid != q.GUID || o.cache != q.Cache || o.backend == nil {
			return nil, errDenied
		}
		a = append(a, o.IDs()...)
	default:
		return nil, errDenied
	}
	return a, nil
}

var ErrEvidenceMode = errors.New("pool evidence unavailable in record or replay mode")
var errShape = errors.New("unrecognized or incomplete inspection output")

func (q Inspection) Inspect(ctx context.Context, r Runner, line func([]byte) error) (Objects, error) {
	var none Objects
	a, err := q.Argv()
	if err != nil {
		return none, err
	}
	return q.inspect(ctx, r, a, line, nil)
}

// Only the validated inspection gate and sealed object plans call this.
func (q Inspection) inspect(ctx context.Context, r Runner, a []string, line func([]byte) error, remaining *int) (Objects, error) {
	var none Objects
	var err error
	var local *Local
	var ssh *SSH
	switch backend := r.(type) {
	case Local:
		local = &backend
	case *Local:
		local = backend
	case *SSH:
		ssh = backend
	default:
		return none, ErrEvidenceMode
	}
	if q.Sudo && !(local != nil && local.Sudo || ssh != nil && ssh.sudo) {
		return none, errDenied
	}
	if line == nil {
		return none, errDenied
	}
	if q.Objects.backend != nil && q.Objects.backend != r {
		return none, errDenied
	}
	if q.Flag == "-mmm" {
		if q.deep.backend != r {
			return none, errDenied
		}
		if err := q.CheckBudget(); err != nil {
			return none, err
		}
	} else {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	if q.Flag == "-l" || q.Flag == "-lu" {
		leaves, err := Members(ctx, r, q.Pool)
		if err != nil {
			return none, err
		}
		if !slices.Contains(leaves, q.Leaf) {
			return none, errMembers
		}
	}
	sink := &inspectionSink{visit: line, allocator: q.Allocator(), remaining: remaining}
	var directory Objects
	if q.Flag == "-dddd" && q.Objects.backend == nil {
		directory = Objects{pool: q.Pool, guid: q.GUID, cache: q.Cache, backend: r}
		sink.directory = &directory
	}
	var res Result
	if ssh != nil {
		res, err = ssh.run(ctx, a, sink)
	} else {
		res, err = execute(ctx, commandTimeout(local.Timeout, local.ZDBTimeout, a), a, false, sink)
	}
	// A sudo orphan may still own the sink. Never inspect it on that path.
	var orphan *OrphanError
	if errors.As(err, &orphan) {
		return none, orphan
	}
	clear(sink.buf[:sink.used])
	if sink.overrun {
		return none, errors.New("inspection output limit exceeded; incomplete, not cached")
	}
	if sink.bad {
		if sink.limit {
			return none, errors.New("block inspection limit exceeded; no result saved")
		}
		if sink.frame {
			return none, block.ErrFrame
		}
		return none, errShape
	}
	if err != nil {
		return none, err
	}
	if res.Exit != 0 {
		return none, fmt.Errorf("inspection exited %d; no evidence saved", res.Exit)
	}
	if sink.used != 0 || sink.directory != nil && (directory.ids[0] == "" || directory.ids[1] == "") {
		return none, errShape
	}
	return directory, nil
}

// A line lives only in bounded scratch until the consumer has decoded it.
// Never tee untrusted lines or include them in diagnostics, even on the PTY.
type inspectionSink struct {
	pty          ptyDiagnostic
	cancel       context.CancelFunc
	visit        func([]byte) error
	directory    *Objects
	buf          [64 << 10]byte
	used, total  int
	bad, overrun bool
	allocator    bool
	sawDirectory bool
	remaining    *int
	limit, frame bool
}

func (q Inspection) Allocator() bool { return q.Flag == "-m" || q.Flag == "-mm" || q.Flag == "-mmm" }

func (s *inspectionSink) Write(p []byte) (int, error) {
	limit, line := 4<<20, len(s.buf)
	if s.allocator {
		limit, line = 64<<20, 4096
	}
	n := len(p)
	if s.remaining != nil {
		limit = 64 << 20
		*s.remaining -= n
		if *s.remaining < 0 {
			s.bad, s.overrun = true, true
			clear(s.buf[:s.used])
			s.used = 0
			s.cancel()
			return 0, errShape
		}
	}
	s.total += n
	for len(p) > 0 {
		part, rest, complete := bytes.Cut(p, []byte{'\n'})
		if s.total > limit || len(part) > line-s.used {
			s.bad, s.overrun = true, true
			break
		}
		s.used += copy(s.buf[s.used:], part)
		p = rest
		if !complete {
			break
		}
		row := bytes.TrimRight(s.buf[:s.used], " \r\t")
		err := s.decode(row)
		clear(s.buf[:s.used])
		s.used = 0
		if err != nil {
			s.limit = errors.Is(err, block.ErrLimit)
			s.frame = errors.Is(err, block.ErrFrame)
			s.bad = true
			break
		}
	}
	if s.bad {
		clear(s.buf[:])
		s.cancel()
		return 0, errShape
	}
	return n, nil
}

func (s *inspectionSink) decode(row []byte) error {
	if s.directory != nil && bytes.HasSuffix(row, []byte("  object directory")) {
		fields := bytes.Fields(row)
		if s.sawDirectory || len(fields) != 10 || string(fields[0]) != "1" {
			return errShape
		}
		s.sawDirectory = true
	}
	if s.directory != nil && bytes.HasPrefix(row, []byte("\t\t")) {
		// Do not even construct a string for an unrecognized directory value.
		key, val, ok := bytes.Cut(row[2:], []byte(" = "))
		if !ok {
			return nil
		}
		for i, k := range []string{"features_for_read", "features_for_write", "feature_enabled_txg"} {
			if !bytes.Equal(key, []byte(k)) {
				continue
			}
			id := string(val)
			o := s.directory
			if _, err := strconv.ParseUint(id, 10, 48); err != nil || !s.sawDirectory || !decimalID(id) || id == "1" || o.ids[i] != "" || slices.Contains(o.ids[:], id) {
				return errShape
			}
			o.ids[i] = id
		}
		return nil
	}
	return s.visit(row)
}

// Only prefix lengths survive SSH stderr writes. Both literals begin with
// their only capital P, so a mismatch can restart only at that byte.
type ptyDiagnostic struct{ guard, client int }

func (d *ptyDiagnostic) Write(p []byte) (int, error) {
	d.guard = matchDiagnostic(d.guard, ttyRefused, p)
	d.client = matchDiagnostic(d.client, ptyAllocationFailed, p)
	return len(p), nil
}

func matchDiagnostic(n int, literal string, p []byte) int {
	for _, b := range p {
		if n == len(literal) {
			break
		}
		if b == literal[n] {
			n++
		} else if b == 'P' {
			n = 1
		} else {
			n = 0
		}
	}
	return n
}

func (d ptyDiagnostic) refused(exit int) bool {
	return exit == 97 && d.guard == len(ttyRefused) || exit == 255 && d.client == len(ptyAllocationFailed)
}
