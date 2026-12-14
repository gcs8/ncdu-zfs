package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// FreeBSD find lacks -printf. Keep file names out of both the shell source
// and stat's line-oriented output. Each batch is count, stat rows, NUL paths.
// Do not publish a count until stat succeeds. A missing file invalidates
// the positional correspondence for the whole batch. Retry those names
// individually, keeping the original diagnostics and nonzero status.
const statBatch = `fmt='%d %i %l %Op %z %b %c'; ` +
	`if rows=$(/usr/bin/stat -f "$fmt" -- "$@"); then ` +
	`printf '%s\n%s\n' "$#" "$rows" && printf '%s\0' "$@"; ` +
	`else for file do if row=$(/usr/bin/stat -f "$fmt" -- "$file" 2>/dev/null); then ` +
	`printf '1\n%s\n%s\0' "$row" "$file" || exit 1; fi; done; exit 1; fi`

// -path takes a pattern, but only the literal root control directory is special.
var literalPath = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

func Find(system, root string) ([]string, error) {
	if !path.IsAbs(root) || root == "/" || path.Clean(root) != root || strings.Contains(root+"/", "/.zfs/") ||
		!utf8.ValidString(root) || strings.IndexFunc(root, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return nil, errDenied
	}
	switch strings.Split(root, "/")[1] {
	case "dev", "proc", "sys":
		return nil, errDenied
	}
	a := []string{"find", root, "-xdev", "-path", literalPath.Replace(root) + "/.zfs", "-prune", "-o"}
	switch system {
	case "Linux":
		return append(a, "-printf", `%D %i %n %y %s %b %C@ %p\0`), nil
	case "FreeBSD":
		return append(a, "-exec", "/bin/sh", "-c", statBatch, "stat", "{}", "+"), nil
	}
	return nil, fmt.Errorf("unsupported find platform %q", system)
}

func checkFind(a []string) error {
	if len(a) >= 2 {
		for _, system := range []string{"Linux", "FreeBSD"} {
			if want, err := Find(system, a[1]); err == nil && slices.Equal(a, want) {
				return nil
			}
		}
	}
	return errDenied
}

type streaming interface {
	stream(context.Context, []string, io.Writer) (Result, error)
}

// Walk is the only execution path for find. A parser stopping early must
// cancel the producer before closing the pipe, then join it.
func Walk(parentCtx context.Context, r Runner, a []string, parse func(io.Reader) error) (Result, error) {
	a = slices.Clone(a)
	if err := checkFind(a); err != nil {
		return Result{}, err
	}
	backend, ok := r.(streaming)
	if !ok {
		return Result{}, errors.New("runner does not support streaming")
	}
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()
	rd, wr := io.Pipe()
	done := make(chan struct{})
	var res Result
	var runErr error
	go func() {
		defer close(done)
		res, runErr = backend.stream(ctx, a, wr)
		wr.Close()
	}()
	err := parse(rd)
	cancel()
	rd.Close()
	<-done
	// Caller cancellation can leave the parser mid-record.
	if parentCtx.Err() != nil && runErr != nil {
		return res, runErr
	}
	if err != nil && errors.Is(runErr, context.Canceled) {
		return res, err
	}
	// An unreadable subtree is useful only if the rest of the walk parsed.
	if runErr == nil && (res.Exit < 0 || res.Exit > 1 || err != nil && (res.Exit != 0 || len(res.Stderr) > 0)) {
		runErr = fmt.Errorf("find exit %d: %q", res.Exit, bytes.TrimSpace(res.Stderr))
	}
	return res, errors.Join(err, runErr)
}

// Count all diagnostic lines, including an unterminated final line. Keep
// draining after the sample fills so a noisy child cannot block on stderr.
type limitedDiagnostic struct {
	sample  bytes.Buffer
	lines   int
	partial bool
}

func (w *limitedDiagnostic) Write(p []byte) (int, error) {
	w.sample.Write(p[:min(len(p), 4096-w.sample.Len())])
	w.lines += bytes.Count(p, []byte{'\n'})
	if len(p) > 0 {
		w.partial = p[len(p)-1] != '\n'
	}
	return len(p), nil
}

const DefaultScanTimeout = 30 * time.Minute

func walkTimeout(d time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return DefaultScanTimeout
}

func (l Local) stream(ctx context.Context, a []string, dst io.Writer) (Result, error) {
	return l.execute(ctx, walkTimeout(l.ScanTimeout), a, dst)
}

// FreeBSD sh and bash can create a job group without a tty. Noninteractive
// dash cannot, so use util-linux setsid there. Never signal the login group.
// STOP closes the fork window if EOF beats setsid; fall back to the child
// PID only if its private group does not exist yet.
const watchFind = `exec 3<&0; set -m 2>/dev/null; ` +
	`case $- in *m*) "$@" </dev/null 3<&- & ;; *) setsid "$@" </dev/null 3<&- & ;; esac; pid=$!; set +m; ` +
	`(IFS= read -r line; kill -STOP "$pid"; kill -KILL -"$pid" || kill -KILL "$pid") <&3 >/dev/null 2>&1 & wd=$!; ` + waitWatched

func (s *SSH) stream(ctx context.Context, a []string, dst io.Writer) (Result, error) {
	if s.dir == "" {
		return Result{}, ErrTransport
	}
	releaseSlot, err := acquireSlot(ctx, s.slots)
	if err != nil {
		return Result{Exit: -1}, fmt.Errorf("%w: %w", ErrTransport, err)
	}
	defer releaseSlot()
	args := append(s.dedicated(), "-T", "--", s.host, watched(a, watchFind))
	res, err := execute(ctx, walkTimeout(s.scanTimeout), args, true, dst)
	return sshResult(res, err, ErrFindStdin, false)
}
