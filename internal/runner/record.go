package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type entry struct {
	Argv        []string      `json:"argv"`
	Timestamp   time.Time     `json:"timestamp"`
	Duration    time.Duration `json:"duration_ns"`
	Exit        int           `json:"exit"`
	Stdout      string        `json:"stdout"`
	Stderr      string        `json:"stderr"`
	Error       string        `json:"error,omitempty"`
	StderrLines int           `json:"stderr_lines,omitempty"`
	Transport   bool          `json:"transport,omitempty"`
	Canceled    bool          `json:"canceled,omitempty"`
}

// ErrRecord is fatal even when the command being recorded is optional.
var ErrRecord = errors.New("recording failed")

type Record struct {
	dir    string
	next   Runner
	sudo   bool
	mu     sync.Mutex
	count  int
	log    *os.File
	offset int64
}

func NewRecord(dir string, next Runner, sudo bool) (*Record, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	// Claim the directory with a valid empty manifest.json; never mutate it in
	// place so concurrent readers and crashes never observe partial JSON.
	if err := create(filepath.Join(dir, "manifest.json"), []byte("[]\n")); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "manifest.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	return &Record{dir: dir, next: next, sudo: sudo, log: f}, nil
}

// Close flushes the append-only journal into a final atomically renamed manifest.json.
func (r *Record) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.log == nil {
		return nil
	}
	closeErr := r.log.Close()
	r.log = nil
	logPath := filepath.Join(r.dir, "manifest.jsonl")
	if r.count == 0 {
		if err := errors.Join(closeErr, os.Remove(logPath)); err != nil {
			return fmt.Errorf("%w: finalize manifest: %w", ErrRecord, err)
		}
		return nil
	}
	fail := func(err error) error {
		return fmt.Errorf("%w: finalize manifest (journal retained at %s): %w", ErrRecord, logPath, errors.Join(closeErr, err))
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		return fail(err)
	}
	entries, err := parseManifestLines(raw)
	if err != nil {
		return fail(err)
	}
	out, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return fail(err)
	}
	out = append(out, '\n')
	tmp := filepath.Join(r.dir, "manifest.tmp")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fail(err)
	}
	_, wErr := f.Write(out)
	sErr := f.Sync()
	cErr := f.Close()
	if err := errors.Join(wErr, sErr, cErr); err != nil {
		_ = os.Remove(tmp)
		return fail(err)
	}
	if err := os.Rename(tmp, filepath.Join(r.dir, "manifest.json")); err != nil {
		_ = os.Remove(tmp)
		return fail(err)
	}
	if err := errors.Join(closeErr, os.Remove(logPath)); err != nil {
		return fmt.Errorf("%w: finalize manifest: %w", ErrRecord, err)
	}
	return nil
}

func parseManifestLines(data []byte) ([]entry, error) {
	var entries []entry
	for len(data) > 0 {
		var line []byte
		if nl := bytes.IndexByte(data, '\n'); nl >= 0 {
			line, data = data[:nl], data[nl+1:]
		} else {
			// Ignore an incomplete trailing line without a newline terminator
			// left by an abrupt crash mid-append.
			break
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var e entry
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// Recordings can contain private property values. Never follow an existing
// output symlink or overwrite a previous session.
func create(name string, data []byte) error {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

// blockTable is the only zdb text allowed in recordings and metadata caches.
// Keep counters, not the rest of a summary line. Inside a table fail closed:
// dropping an unrecognized row could silently change the result.
type blockTable struct {
	out     bytes.Buffer
	section string
}

const BlockHeading = "Blocks LSIZE PSIZE ASIZE avg comp %Total Type"

var (
	blockHeading = regexp.MustCompile(`^` + strings.ReplaceAll(BlockHeading, " ", `\s+`) + `$`)
	blockCounter = regexp.MustCompile(`^(?:bp (?:count|logical|physical|allocated|deduped|cloned)|ganged count|additional, non-pointer bps of type [0-2]):\s+\d+(?:\s|$)`)
	blockClass   = regexp.MustCompile(`^(?:Normal|Special|Dedup|Embedded log|Log) class:?\s+\d+\s+used:\s+(?:\d+\.\d+|-?(?:nan|inf))%$`)
	blockRow     = regexp.MustCompile(`^(?:(?:-\s+){7}|(?:\d+\s+){5}(?:\d+\.\d+\s+){2})(?:L\d{1,2}\s+)?(.+)$`)
	blockColumns = regexp.MustCompile(`^(?:block\s+psize\s+lsize\s+asize|size(?:\s+Count\s+Size\s+Cum\.){3})$`)
	blockBucket  = regexp.MustCompile(`^\d+(?:\s+\d+){9}$`)
)

// dmu_ot[].ot_name and zdb_ot_extname, OpenZFS 2.1 through 2.3.
var blockNames = []string{
	"unallocated", "object directory", "object array", "packed nvlist", "packed nvlist size",
	"bpobj", "bpobj header", "SPA space map header", "SPA space map", "ZIL intent log", "DMU dnode",
	"DMU objset", "DSL directory", "DSL directory child map", "DSL dataset snap map", "DSL props",
	"DSL dataset", "ZFS znode", "ZFS V0 ACL", "ZFS plain file", "ZFS directory", "ZFS master node",
	"ZFS delete queue", "zvol object", "zvol prop", "other uint8[]", "other uint64[]", "other ZAP",
	"persistent error log", "SPA history", "SPA history offsets", "Pool properties",
	"DSL permissions", "ZFS ACL", "ZFS SYSACL", "FUID table", "FUID table size",
	"DSL dataset next clones", "scan work queue", "ZFS user/group/project used",
	"ZFS user/group/project quota", "snapshot refcount tags", "DDT ZAP algorithm", "DDT statistics",
	"System attributes", "SA master node", "SA attr registration", "SA attr layouts",
	"scan translations", "deduplicated block", "DSL deadlist map", "DSL deadlist map hdr",
	"DSL dir clones", "bpobj subobj", "deferred free", "dedup ditto", "other", "Total",
	"Metadata Total",
}

func (t *blockTable) line(row []byte) error {
	// A sudo PTY emits CRLF and redraws progress with bare CR.
	row = bytes.TrimSpace(row[bytes.LastIndexByte(row, '\r')+1:])
	switch t.section {
	case "":
		if m := blockCounter.Find(row); m != nil {
			row = bytes.TrimSpace(m)
		} else if blockHeading.Match(row) {
			row = []byte(BlockHeading)
			t.section = "types"
		} else if !blockClass.Match(row) {
			return nil
		}
	case "types":
		if string(row) == "Block Size Histogram" {
			t.section = "histogram"
		} else if len(row) == 0 || bytes.HasPrefix(row, []byte("number of ganged blocks:")) {
			return nil
		} else if m := blockRow.FindSubmatch(row); m == nil || !slices.Contains(blockNames, string(m[1])) {
			return errShape
		}
	case "histogram":
		if len(row) == 0 || blockColumns.Match(row) {
			return nil
		}
		t.section = "buckets"
		fallthrough
	case "buckets":
		if len(row) == 0 {
			t.section = "done" // -s device statistics follow a blank line.
			return nil
		}
		if !blockBucket.Match(row) {
			return errShape
		}
	case "done":
		return nil
	}
	t.out.Write(row)
	t.out.WriteByte('\n')
	return nil
}

// BlockLines applies the live allowlist to offline files and direct cache writes.
func BlockLines(data []byte) ([]byte, error) {
	var table blockTable
	for row := range bytes.Lines(data) {
		if err := table.line(bytes.TrimRight(row, "\r\n")); err != nil {
			return nil, err
		}
	}
	return table.out.Bytes(), nil
}

// RunBlocks keeps the normal zdb timeout and SSH cancellation, but sends
// diagnostics and merged PTY output through the inspection sink, not Run.
func RunBlocks(ctx context.Context, r Runner, a []string) (Result, error) {
	if !isZDB(a) {
		return Result{}, errDenied
	}
	var table blockTable
	sink := &inspectionSink{visit: table.line, lineLimit: inspectionLine, remaining: new(4 << 20)}
	sink.progress, _ = ctx.Value(blockProgressKey{}).(*BlockProgress)
	var res Result
	var err error
	switch b := r.(type) {
	case Local:
		if err := checkBuffered(a, b.Sudo); err != nil {
			return Result{}, err
		}
		res, err = b.execute(ctx, commandTimeout(b.Timeout, b.ZDBTimeout, a), a, sink)
	case *Local:
		return RunBlocks(ctx, *b, a)
	case *SSH:
		if err := checkBuffered(a, b.sudo); err != nil {
			return Result{}, err
		}
		if a[0] == "sudo" {
			sink.progress = nil // Remote stderr is discarded before the PTY merge.
			res, err = b.sudoBlocks(ctx, a, sink)
		} else {
			res, err = b.run(ctx, a, sink)
		}
	case *Record, *Replay:
		return r.Run(ctx, a)
	default:
		return Result{}, errDenied
	}
	var orphan *OrphanError
	if errors.As(err, &orphan) {
		return Result{}, orphan // the child still owns the sink
	}
	clear(sink.buf[:sink.used])
	if sink.failure != nil {
		return Result{}, sink.failure
	}
	if err == nil && a[0] == "sudo" && res.Exit == 1 {
		// SSH discards stderr before the PTY merge, so it can only give
		// a conditional hint. Never claim a policy refusal from status alone.
		if sink.pty.sudoRefused() {
			return res, errors.New("sudo requires a password or terminal; check NOPASSWD and TTY policy for zdb")
		}
		if _, remote := r.(*SSH); remote {
			return res, errors.New("sudo -n zdb exited 1; check NOPASSWD and TTY policy if sudo requires a password or terminal")
		}
	}
	if err == nil && res.Exit == 0 {
		res.Stdout = table.out.Bytes()
	}
	return res, err
}

// zdb redraws progress on stderr once a second without a newline. On a
// cancellation PTY that would become a single unbounded stdout line. Drop
// stderr after the TTY guard, before the streams merge.
func (s *SSH) sudoBlocks(ctx context.Context, a []string, sink *inspectionSink) (Result, error) {
	if s.dir == "" {
		return Result{}, fmt.Errorf("%w: closed session", ErrTransport)
	}
	release, err := acquireSlot(ctx, s.slots)
	if err != nil {
		return Result{Exit: -1}, fmt.Errorf("%w: %w", ErrTransport, err)
	}
	defer release()
	command := remote(append([]string{"/bin/sh", "-c", requireTTY + " 2>/dev/null", "run-zdb"}, a...))
	args := append(s.dedicated(), "-tt", "--", s.host, command)
	res, err := execute(ctx, commandTimeout(s.timeout, s.zdbTimeout, a), args, false, sink)
	if err == nil && sink.pty.refused(res.Exit) {
		return res, fmt.Errorf("%w: %w", ErrTransport, ErrNoPTY)
	}
	return sshResult(res, err, nil, true)
}

func (r *Record) Unwrap() Runner { return r.next }

func (r *Record) Run(ctx context.Context, a []string) (Result, error) {
	if err := checkBuffered(a, r.sudo); err != nil {
		return Result{}, err
	}
	e := entry{Argv: append([]string(nil), a...), Timestamp: time.Now().UTC()}
	var res Result
	var err error
	if isZDB(a) {
		res, err = RunBlocks(ctx, r.next, a)
	} else {
		res, err = r.next.Run(ctx, a)
	}
	if err != nil {
		e.Error = err.Error()
		e.Canceled = errors.Is(err, context.Canceled)
		e.Transport = errors.Is(err, ErrTransport) && !e.Canceled
	}
	if !res.StartedAt.IsZero() {
		e.Timestamp = res.StartedAt
	}
	e.Exit, e.Duration = res.Exit, res.Duration
	if saveErr := r.save(e, res); saveErr != nil {
		return res, fmt.Errorf("%w: %w", ErrRecord, saveErr)
	}
	return res, err
}

func (r *Record) save(e entry, res Result) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.saveLocked(e, res, false)
}

func (r *Record) saveLocked(e entry, res Result, streamed bool) error {
	if r.log == nil {
		return ErrRecord
	}
	prefix := fmt.Sprintf("%04d", r.count)
	e.Stdout, e.Stderr = prefix+".stdout", prefix+".stderr"
	if !streamed {
		if err := create(filepath.Join(r.dir, e.Stdout), res.Stdout); err != nil {
			return err
		}
	}
	if err := create(filepath.Join(r.dir, e.Stderr), res.Stderr); err != nil {
		return err
	}
	// Append one JSON line in O(1) I/O per command; Close atomically renames
	// the complete manifest.json array.
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if _, err = r.log.WriteAt(line, r.offset); err != nil {
		_ = r.log.Truncate(r.offset)
		return err
	}
	r.offset += int64(len(line))
	r.count++
	return nil
}

var ErrNotRecorded = errors.New("not recorded")

type Replay struct {
	root    *os.Root
	sudo    bool
	entries map[string]entry
}

func NewReplay(dir string, sudo bool) (*Replay, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	r := &Replay{root, sudo, make(map[string]entry)}
	if err := r.load(); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

func (r *Replay) Close() { _ = r.root.Close() }

// PlacementCache reads an optional, complete placement result bundled with
// a replay. Never consult the user's cache or run an inspection for a replay.
func (r *Replay) PlacementCache(guid string, limit int64) ([]byte, error) {
	if _, err := strconv.ParseUint(guid, 10, 64); err != nil {
		return nil, ErrEvidenceMode
	}
	name := "placement-" + guid + ".json"
	info, err := r.root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, ErrEvidenceMode
	}
	f, err := r.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if actual, err := f.Stat(); err != nil || !os.SameFile(info, actual) {
		return nil, ErrEvidenceMode
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, errOutputLimit
	}
	return data, err
}

// Has reports whether an exact argv exists in this recording.
func (r *Replay) Has(a []string) bool {
	_, ok := r.entries[strings.Join(a, "\x00")]
	return ok
}

func (r *Replay) readManifest() ([]entry, error) {
	data, err := r.root.ReadFile("manifest.json")
	if err != nil {
		return nil, err
	}
	var entries []entry
	if err = json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	return entries, nil
}

func (r *Replay) load() error {
	entries, err := r.readManifest()
	if err != nil {
		return err
	}
	// If manifest.json is still empty, load any entries from an active or
	// interrupted append-only manifest.jsonl journal. If the journal vanished
	// concurrently with Record.Close publishing manifest.json, re-read it.
	if len(entries) == 0 {
		if logData, lErr := r.root.ReadFile("manifest.jsonl"); lErr == nil {
			if entries, err = parseManifestLines(logData); err != nil {
				return fmt.Errorf("manifest.jsonl: %w", err)
			}
		} else if !errors.Is(lErr, os.ErrNotExist) {
			return lErr
		} else if entries, err = r.readManifest(); err != nil {
			return err
		}
	}
	for _, e := range entries {
		if err = checkBuffered(e.Argv, r.sudo); err != nil && checkFind(e.Argv) != nil {
			return fmt.Errorf("manifest: %w", err)
		}
		r.entries[strings.Join(e.Argv, "\x00")] = e
	}
	return nil
}

// v0.4.0 recorded SSH sudo progress on the same PTY as the table.
// Discard a redraw before charging the line and capture budgets. A CR
// at a read boundary may still be the first half of a CRLF.
func splitBlockLine(data []byte, eof bool) (int, []byte, error) {
	i := bytes.IndexAny(data, "\r\n")
	if i < 0 || data[i] == '\n' {
		return bufio.ScanLines(data, eof)
	}
	if i+1 == len(data) {
		if !eof {
			return 0, nil, nil
		}
		return i + 1, data[:i], nil
	}
	if data[i+1] == '\n' {
		return i + 2, data[:i], nil
	}
	return i + 1, data[:i+1], nil
}

func replayBlocks(ctx context.Context, f io.Reader) ([]byte, error) {
	// Bound even discarded input. Do not treat a truncated file as EOF.
	raw := &io.LimitedReader{R: f, N: 64<<20 + 1}
	scan := bufio.NewScanner(raw)
	buf := make([]byte, inspectionLine+2)
	defer clear(buf)
	scan.Buffer(buf, len(buf))
	scan.Split(splitBlockLine)
	var table blockTable
	remaining := 4 << 20
	for scan.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if bytes.HasSuffix(scan.Bytes(), []byte("\r")) {
			continue // overwritten progress
		}
		remaining -= len(scan.Bytes()) + 1
		if remaining < 0 || len(scan.Bytes()) > inspectionLine {
			return nil, errOutputLimit
		}
		if err := table.line(scan.Bytes()); err != nil {
			return nil, err
		}
	}
	if raw.N == 0 || scan.Err() != nil {
		return nil, errShape
	}
	return table.out.Bytes(), nil
}

func (r *Replay) Run(ctx context.Context, a []string) (Result, error) {
	if err := checkBuffered(a, r.sudo); err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	e, ok := r.entries[strings.Join(a, "\x00")]
	if !ok {
		return Result{}, fmt.Errorf("%w: %q", ErrNotRecorded, a)
	}
	var err error
	res := Result{Exit: e.Exit, Duration: e.Duration}
	if isZDB(a) {
		res.StartedAt = e.Timestamp
		if e.Canceled {
			return res, context.Canceled
		}
		if e.Transport {
			return res, ErrTransport
		}
		if e.Error != "" {
			return Result{}, errors.New("recorded zdb command failed")
		}
		f, err := r.root.Open(e.Stdout)
		if err != nil {
			return Result{}, err
		}
		defer f.Close()
		res.Stdout, err = replayBlocks(ctx, f)
		return res, err
	}
	if res.Stdout, err = r.root.ReadFile(e.Stdout); err != nil {
		return Result{}, err
	}
	if res.Stderr, err = r.root.ReadFile(e.Stderr); err != nil {
		return Result{}, err
	}
	return res, e.failure()
}

func (e entry) failure() error {
	if e.Canceled {
		return context.Canceled
	}
	if e.Transport {
		return fmt.Errorf("%w: %s", ErrTransport, strings.TrimPrefix(e.Error, ErrTransport.Error()+": "))
	}
	if e.Error != "" {
		return errors.New(e.Error)
	}
	return nil
}

func (r *Record) stream(ctx context.Context, a []string, dst io.Writer) (Result, error) {
	backend, ok := r.next.(streaming)
	if !ok {
		return Result{}, ErrRecord
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	f, err := os.OpenFile(filepath.Join(r.dir, fmt.Sprintf("%04d.stdout", r.count)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %w", ErrRecord, err)
	}
	e := entry{Argv: a, Timestamp: time.Now().UTC()}
	res, err := backend.stream(ctx, a, io.MultiWriter(dst, f))
	err = errors.Join(err, f.Close())
	if err != nil {
		e.Error = err.Error()
		e.Canceled = errors.Is(err, context.Canceled)
		e.Transport = errors.Is(err, ErrTransport) && !e.Canceled
	}
	e.StderrLines = res.StderrLines
	e.Duration, e.Exit = res.Duration, res.Exit
	if saveErr := r.saveLocked(e, res, true); saveErr != nil {
		return res, fmt.Errorf("%w: %w", ErrRecord, saveErr)
	}
	return res, err
}

func (r *Replay) stream(ctx context.Context, a []string, dst io.Writer) (Result, error) {
	e, ok := r.entries[strings.Join(a, "\x00")]
	if !ok {
		return Result{}, ErrNotRecorded
	}
	if err := e.failure(); err != nil {
		return Result{Exit: e.Exit, Duration: e.Duration}, err
	}
	f, err := r.root.Open(e.Stdout)
	if err != nil {
		return Result{}, err
	}
	defer f.Close()
	res := Result{Duration: e.Duration, Exit: e.Exit, StderrLines: e.StderrLines}
	if res.Stderr, err = r.root.ReadFile(e.Stderr); err != nil {
		return res, err
	}
	_, err = io.Copy(dst, f)
	return res, errors.Join(err, ctx.Err())
}
