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
	share                   *sharingPlan
	logs                    *logPlan
}

func decimalID(s string) bool {
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && n != 0 && strconv.FormatUint(n, 10) == s
}

// Argv is the complete streaming-only allowlist. No free-form options,
// numeric ranges, user-entered device paths or recording backend.
func (q Inspection) Argv() ([]string, error) {
	if q.logs != nil && !q.logs.matches(q) || q.share != nil && !q.share.matches(q) ||
		!validPool(q.Pool) || !decimalID(q.GUID) || q.deep != nil && q.Flag != "-mmm" {
		return nil, errDenied
	}
	if q.Flag == block.CommandHistory {
		if q.logs == nil || q.Cache != "" {
			return nil, errDenied
		}
		a := []string{"zpool", "history", q.Pool}
		if q.Sudo {
			a = append([]string{"sudo", "-n"}, a...)
		}
		return a, check(a, q.Sudo)
	}
	if !cachePath(q.Cache) {
		return nil, errDenied
	}
	a := []string{"zdb", "-U", q.Cache, "-P", q.Flag}
	if q.Sudo {
		a = append([]string{"sudo", "-n"}, a...)
	}
	switch q.Flag {
	case "-i", "-ii", "-h":
		if q.logs == nil {
			return nil, errDenied
		}
		name := q.logs.target.Name
		if q.Flag == "-h" {
			name = q.Pool
		} else if name == q.Pool {
			name += "/"
		}
		a = append(a, name)
	case "-D", "-DD", "-T", "-TT":
		if q.share == nil {
			return nil, errDenied
		}
		a = append(a, q.Pool)
	case "-C", "-u", "-m", "-mm":
		a = append(a, q.Pool)
	case "-mmm":
		if q.deep == nil || !q.deep.matches(q) {
			return nil, errDenied
		}
		a = append(a, q.Pool, strconv.FormatUint(q.deep.cost.ID, 10))
	case "-l", "-lu":
		if !validLabelLeaf(q.Leaf) {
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
	if q.share != nil || q.logs != nil {
		return none, errDenied
	}
	a, err := q.Argv()
	if err != nil {
		return none, err
	}
	budget, lineLimit := 4<<20, inspectionLine
	if q.Allocator() {
		budget, lineLimit = 64<<20, 4096
	}
	return q.inspect(ctx, r, a, line, &budget, lineLimit)
}

// Only the validated inspection gate and sealed object plans call this.
func (q Inspection) inspect(ctx context.Context, r Runner, a []string, line func([]byte) error, remaining *int, lineLimit int) (Objects, error) {
	return q.inspectBounded(ctx, r, a, line, remaining, lineLimit, 30*time.Second)
}

type inspectionLimitError struct{}

func (inspectionLimitError) Error() string { return "inspection limit exceeded; no result saved" }
func (inspectionLimitError) Unwrap() error { return block.ErrLimit }

func (q Inspection) inspectBounded(ctx context.Context, r Runner, a []string, line func([]byte) error, remaining *int, lineLimit int, limit time.Duration) (Objects, error) {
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
		if q.History() {
			limit = time.Minute
		}
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	if q.Flag == "-l" || q.Flag == "-lu" {
		members, err := Members(ctx, r, q.Pool)
		if err != nil {
			return none, err
		}
		if !slices.Contains(members.Leaves, q.Leaf) {
			return none, errMembers
		}
	}
	sink := &inspectionSink{commandHistory: q.Flag == block.CommandHistory, visit: line, lineLimit: lineLimit, remaining: remaining}
	var directory Objects
	if q.Flag == "-dddd" && q.Objects.backend == nil {
		directory = Objects{pool: q.Pool, guid: q.GUID, cache: q.Cache, backend: r}
		sink.directory = &directory
	}
	var res Result
	if ssh != nil {
		res, err = ssh.run(ctx, a, sink)
	} else {
		res, err = local.execute(ctx, commandTimeout(local.Timeout, local.ZDBTimeout, a), a, sink)
	}
	// A sudo orphan may still own the sink. Never inspect it on that path.
	var orphan *OrphanError
	if errors.As(err, &orphan) {
		return none, orphan
	}
	clear(sink.buf[:sink.used])
	if q.History() && sink.failure == errOutputLimit {
		if *remaining < 0 {
			if q.Flag == "-h" {
				return none, errors.New("internal history exceeds 64 MiB; use H for command history")
			}
			return none, fmt.Errorf("command history exceeds 64 MiB: %w", errOutputLimit)
		}
		return none, fmt.Errorf("4 KiB line: %w", errOutputLimit)
	}
	if sink.failure == block.ErrLimit {
		if q.Flag == block.CommandHistory {
			return none, fmt.Errorf("1,000,000 lines: %w", errOutputLimit)
		}
		return none, inspectionLimitError{}
	}
	if sink.failure != nil {
		return none, sink.failure
	}
	if err != nil {
		return none, err
	}
	if res.Exit != 0 {
		if q.Flag == block.CommandHistory && !q.Sudo {
			return none, errors.New("history unavailable; if permission denied, retry with --sudo")
		}
		return none, fmt.Errorf("inspection exited %d; no evidence saved", res.Exit)
	}
	if sink.used != 0 || sink.directory != nil && (directory.ids[0] == "" || directory.ids[1] == "") {
		return none, errShape
	}
	return directory, nil
}

const inspectionLine = 64 << 10

// A line lives only in bounded scratch until the consumer has decoded it.
// Never tee untrusted lines or include them in diagnostics, even on the PTY.
type inspectionSink struct {
	progress                     *BlockProgress
	pty                          ptyDiagnostic
	cancel                       context.CancelFunc
	visit                        func([]byte) error
	directory                    *Objects
	buf                          [inspectionLine]byte
	lineLimit, used              int
	remaining                    *int
	sawDirectory, commandHistory bool
	failure                      error
}

func (q Inspection) Allocator() bool { return q.Flag == "-m" || q.Flag == "-mm" || q.Flag == "-mmm" }

func (s *inspectionSink) Write(p []byte) (int, error) {
	n := len(p)
	*s.remaining -= n
	for len(p) > 0 {
		part, rest, complete := bytes.Cut(p, []byte{'\n'})
		if *s.remaining < 0 || len(part) > min(s.lineLimit, len(s.buf))-s.used {
			return s.reject(errOutputLimit)
		}
		s.used += copy(s.buf[s.used:], part)
		p = rest
		if !complete {
			break
		}
		row := s.buf[:s.used]
		if s.commandHistory {
			// Preserve the exact pool header; tolerate only the PTY line ending.
			row = bytes.TrimSuffix(row, []byte("\r"))
		} else {
			row = bytes.TrimRight(row, " \r\t")
		}
		err := s.decode(row)
		clear(s.buf[:s.used])
		s.used = 0
		if err != nil {
			return s.reject(err)
		}
	}
	return n, nil
}

var errOutputLimit = errors.New("inspection output limit exceeded; incomplete, not cached")

func (s *inspectionSink) reject(err error) (int, error) {
	// Only fixed diagnostics may survive cancellation, never parser text.
	s.failure = errShape
	for _, safe := range []error{errOutputLimit, block.ErrFrame, block.ErrActiveZIL, block.ErrLimit} {
		if errors.Is(err, safe) {
			s.failure = safe
			break
		}
	}
	clear(s.buf[:s.used])
	s.used = 0
	s.cancel()
	return 0, errShape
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

// Only prefix lengths survive stderr writes. Each signature has no
// overlapping prefix longer than its first byte.
const sudoPassword = "sudo: a password is required"
const sudoTerminal = "sudo: a terminal is required"

type ptyDiagnostic struct{ guard, client, password, terminal int }

func (d ptyDiagnostic) sudoRefused() bool {
	return d.password == len(sudoPassword) || d.terminal == len(sudoTerminal)
}

func (d *ptyDiagnostic) Write(p []byte) (int, error) {
	d.guard = matchDiagnostic(d.guard, ttyRefused, p)
	d.client = matchDiagnostic(d.client, ptyAllocationFailed, p)
	d.password = matchDiagnostic(d.password, sudoPassword, p)
	d.terminal = matchDiagnostic(d.terminal, sudoTerminal, p)
	return len(p), nil
}

func matchDiagnostic(n int, literal string, p []byte) int {
	for _, b := range p {
		if n == len(literal) {
			break
		}
		if b == literal[n] {
			n++
		} else if b == literal[0] {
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
