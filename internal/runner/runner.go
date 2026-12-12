package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// A process that exits nonzero returns its status in Exit. Errors mean
// rejection, cancellation, transport or recording failure.
type Runner interface {
	Run(context.Context, []string) (Result, error)
}

type Result struct {
	Stdout, Stderr []byte
	Exit           int
	Duration       time.Duration
}

type Local struct {
	Timeout time.Duration
	Sudo    bool
}

func (l Local) Run(ctx context.Context, a []string) (Result, error) {
	if err := check(a, l.Sudo); err != nil {
		return Result{}, err
	}
	return execute(ctx, l.Timeout, a)
}

type SSH struct {
	Host    string
	Timeout time.Duration
	Sudo    bool
}

var destination = regexp.MustCompile(`^([a-zA-Z0-9_][a-zA-Z0-9_.-]*@)?[a-zA-Z0-9_:][a-zA-Z0-9_.:%-]*$`)

func (s SSH) Run(ctx context.Context, a []string) (Result, error) {
	if err := check(a, s.Sudo); err != nil {
		return Result{}, err
	}
	if !destination.MatchString(s.Host) {
		return Result{}, fmt.Errorf("invalid SSH destination %q", s.Host)
	}
	return execute(ctx, s.Timeout, []string{"ssh", "-o", "BatchMode=yes", "--", s.Host, remote(a)})
}

func remote(a []string) string {
	var b strings.Builder
	b.WriteString("LC_ALL=C exec")
	for _, arg := range a {
		b.WriteString(" '")
		b.WriteString(strings.ReplaceAll(arg, "'", `'\''`))
		b.WriteByte('\'')
	}
	return b.String()
}

func execute(ctx context.Context, timeout time.Duration, a []string) (Result, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, a[0], a[1:]...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.WaitDelay = time.Second
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	start := time.Now()
	err := cmd.Run()
	r := Result{out.Bytes(), stderr.Bytes(), cmd.ProcessState.ExitCode(), time.Since(start)}
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && r.Exit >= 0 {
		err = nil
	}
	return r, err
}
