package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type entry struct {
	Argv      []string      `json:"argv"`
	Timestamp time.Time     `json:"timestamp"`
	Duration  time.Duration `json:"duration_ns"`
	Exit      int           `json:"exit"`
	Stdout    string        `json:"stdout"`
	Stderr    string        `json:"stderr"`
	Error     string        `json:"error,omitempty"`
	Transport bool          `json:"transport,omitempty"`
}

// ErrRecord is fatal even when the command being recorded is optional.
var ErrRecord = errors.New("recording failed")

type Record struct {
	dir     string
	next    Runner
	sudo    bool
	mu      sync.Mutex
	entries []entry
}

func NewRecord(dir string, next Runner, sudo bool) (*Record, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := create(filepath.Join(dir, "manifest.json"), []byte("[]\n")); err != nil {
		return nil, err
	}
	return &Record{dir: dir, next: next, sudo: sudo}, nil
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

func (r *Record) Run(ctx context.Context, a []string) (Result, error) {
	if err := check(a, r.sudo); err != nil {
		return Result{}, err
	}
	e := entry{Argv: append([]string(nil), a...), Timestamp: time.Now().UTC()}
	res, err := r.next.Run(ctx, a)
	if err != nil {
		e.Error = err.Error()
		e.Transport = errors.Is(err, ErrTransport)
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
	prefix := fmt.Sprintf("%04d", len(r.entries))
	e.Stdout, e.Stderr = prefix+".stdout", prefix+".stderr"
	if err := create(filepath.Join(r.dir, e.Stdout), res.Stdout); err != nil {
		return err
	}
	if err := create(filepath.Join(r.dir, e.Stderr), res.Stderr); err != nil {
		return err
	}
	r.entries = append(r.entries, e)
	data, err := json.MarshalIndent(r.entries, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(r.dir, "manifest.tmp")
	if err = create(tmp, append(data, '\n')); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(r.dir, "manifest.json"))
}

var ErrNotRecorded = errors.New("not recorded")

type Replay struct {
	dir     string
	sudo    bool
	entries map[string]entry
}

func NewReplay(dir string, sudo bool) (*Replay, error) {
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var entries []entry
	if err = json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	r := &Replay{dir, sudo, make(map[string]entry)}
	for _, e := range entries {
		if err = check(e.Argv, sudo); err != nil {
			return nil, fmt.Errorf("manifest: %w", err)
		}
		r.entries[strings.Join(e.Argv, "\x00")] = e
	}
	return r, nil
}

func (r *Replay) Run(ctx context.Context, a []string) (Result, error) {
	if err := check(a, r.sudo); err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	e, ok := r.entries[strings.Join(a, "\x00")]
	if !ok {
		return Result{}, fmt.Errorf("%w: %q", ErrNotRecorded, a)
	}
	root, err := os.OpenRoot(r.dir)
	if err != nil {
		return Result{}, err
	}
	defer root.Close()
	res := Result{Exit: e.Exit, Duration: e.Duration}
	if res.Stdout, err = root.ReadFile(e.Stdout); err != nil {
		return Result{}, err
	}
	if res.Stderr, err = root.ReadFile(e.Stderr); err != nil {
		return Result{}, err
	}
	if e.Transport {
		return res, fmt.Errorf("%w: %s", ErrTransport, strings.TrimPrefix(e.Error, ErrTransport.Error()+": "))
	}
	if e.Error != "" {
		return res, errors.New(e.Error)
	}
	return res, nil
}
