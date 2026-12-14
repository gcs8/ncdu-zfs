package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	file   *os.File
	offset int64
}

func NewRecord(dir string, next Runner, sudo bool) (*Record, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "manifest.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	if _, err := f.Write([]byte("[]\n")); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &Record{dir: dir, next: next, sudo: sudo, file: f, offset: 1}, nil
}

// Close releases the open manifest handle.
func (r *Record) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file != nil {
		_ = r.file.Close()
		r.file = nil
	}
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

func (r *Record) Unwrap() Runner { return r.next }

func (r *Record) Run(ctx context.Context, a []string) (Result, error) {
	if err := checkBuffered(a, r.sudo); err != nil {
		return Result{}, err
	}
	e := entry{Argv: append([]string(nil), a...), Timestamp: time.Now().UTC()}
	res, err := r.next.Run(ctx, a)
	if err != nil {
		e.Error = err.Error()
		e.Canceled = errors.Is(err, context.Canceled)
		e.Transport = errors.Is(err, ErrTransport) && !e.Canceled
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
	if r.file == nil {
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
	// Append only the new entry in place over the closing bracket so
	// manifest.json stays a valid JSON array in O(1) I/O per command.
	data, err := json.MarshalIndent(e, "  ", "  ")
	if err != nil {
		return err
	}
	delta := make([]byte, 0, len(data)+7)
	if r.count > 0 {
		delta = append(delta, ',')
	}
	delta = append(delta, "\n  "...)
	delta = append(delta, data...)
	delta = append(delta, "\n]\n"...)
	if _, err = r.file.WriteAt(delta, r.offset); err != nil {
		tail := []byte("\n]\n")
		if r.count == 0 {
			tail = []byte("]\n")
		}
		_, _ = r.file.WriteAt(tail, r.offset)
		_ = r.file.Truncate(r.offset + int64(len(tail)))
		return err
	}
	r.offset += int64(len(delta) - 3)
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

// Has reports whether an exact argv exists in this recording.
func (r *Replay) Has(a []string) bool {
	_, ok := r.entries[strings.Join(a, "\x00")]
	return ok
}

func (r *Replay) load() error {
	data, err := r.root.ReadFile("manifest.json")
	if err != nil {
		return err
	}
	var entries []entry
	if err = json.Unmarshal(data, &entries); err != nil {
		return fmt.Errorf("manifest: %w", err)
	}
	for _, e := range entries {
		if err = checkBuffered(e.Argv, r.sudo); err != nil && checkFind(e.Argv) != nil {
			return fmt.Errorf("manifest: %w", err)
		}
		r.entries[strings.Join(e.Argv, "\x00")] = e
	}
	return nil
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
