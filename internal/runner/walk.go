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
	"unicode"
	"unicode/utf8"
)

// FreeBSD find lacks -printf. Keep file names out of both the shell source
// and stat's line-oriented output. Each batch is count, stat rows, NUL paths.
const statBatch = `printf '%s\n' "$#" && /usr/bin/stat -f '%d %i %l %Op %z %b' "$@" && printf '%s\0' "$@"`

func Find(system, root string) ([]string, error) {
	if !path.IsAbs(root) || root == "/" || path.Clean(root) != root || strings.Contains(root+"/", "/.zfs/") ||
		!utf8.ValidString(root) || strings.IndexFunc(root, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return nil, errDenied
	}
	switch strings.Split(root, "/")[1] {
	case "dev", "proc", "sys":
		return nil, errDenied
	}
	a := []string{"find", root, "-xdev", "-name", ".zfs", "-prune", "-o"}
	switch system {
	case "Linux":
		return append(a, "-printf", `%D %i %n %y %s %b %p\0`), nil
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
// close the pipe, cancel the producer and join it before returning.
func Walk(ctx context.Context, r Runner, a []string, parse func(io.Reader) error) error {
	a = slices.Clone(a)
	if err := checkFind(a); err != nil {
		return err
	}
	backend, ok := r.(streaming)
	if !ok {
		return errors.New("runner does not support streaming")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	rd, wr := io.Pipe()
	done := make(chan error, 1)
	go func() {
		res, err := backend.stream(ctx, a, wr)
		if err == nil && (res.Exit != 0 || len(res.Stderr) > 0) {
			err = fmt.Errorf("find exit %d: %q", res.Exit, bytes.TrimSpace(res.Stderr))
		}
		wr.CloseWithError(err)
		done <- err
	}()
	err := parse(rd)
	rd.Close()
	cancel()
	runErr := <-done
	if err != nil {
		return err
	}
	return runErr
}

// Continue draining diagnostics even on a tree with millions of errors.
type limitedDiagnostic struct{ b *bytes.Buffer }

func (w limitedDiagnostic) Write(p []byte) (int, error) {
	w.b.Write(p[:min(len(p), 4096-w.b.Len())])
	return len(p), nil
}

func (l Local) stream(ctx context.Context, a []string, dst io.Writer) (Result, error) {
	return execute(ctx, commandTimeout(l.Timeout, 0, a), a, false, dst)
}

func (s *SSH) stream(ctx context.Context, a []string, dst io.Writer) (Result, error) {
	if s.dir == "" {
		return Result{}, ErrTransport
	}
	args := append(s.dedicated(), "-T", "--", s.host, watched(a))
	return execute(ctx, commandTimeout(s.timeout, 0, a), args, true, dst)
}
