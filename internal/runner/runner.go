package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

var ErrTransport = errors.New("SSH transport error")

var destination = regexp.MustCompile(`^([a-zA-Z0-9_][a-zA-Z0-9_.-]*@)?[a-zA-Z0-9_:][a-zA-Z0-9_.:%-]*$`)

type SSH struct {
	host, dir string
	timeout   time.Duration
	sudo      bool
}

// NewSSH scopes a private multiplexed connection to this invocation.
func NewSSH(host string, timeout time.Duration, sudo bool) (*SSH, error) {
	if !destination.MatchString(host) {
		return nil, fmt.Errorf("invalid SSH destination %q", host)
	}
	base := os.TempDir()
	// MkdirTemp adds up to ten digits. Leave room for OpenSSH's suffix
	// and avoid tilde and percent expansion in the control socket path.
	if strings.HasPrefix(base, "~") || strings.Contains(base, "%") || len(filepath.Join(base, "nz-0000000000", "c")) > 80 {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, "nz-")
	if err != nil {
		return nil, fmt.Errorf("SSH control directory: %w", err)
	}
	return &SSH{host: host, dir: dir, timeout: commandTimeout(timeout), sudo: sudo}, nil
}

func (s *SSH) args() []string {
	seconds := max(1, min(10, int(s.timeout/time.Second)))
	return []string{"ssh", "-T", "-o", "BatchMode=yes", "-o", "ClearAllForwardings=yes",
		"-o", fmt.Sprintf("ConnectTimeout=%d", seconds), "-S", strings.ReplaceAll(filepath.Join(s.dir, "c"), "%", "%%")}
}

func (s *SSH) Close() {
	if s.dir == "" {
		return
	}
	// Cleanup must also run after an interrupt. ControlPersist bounds orphan lifetime.
	_, _ = execute(context.Background(), 3*time.Second, append(s.args(), "-O", "exit", "--", s.host))
	_ = os.RemoveAll(s.dir)
	s.dir = ""
}

func (s *SSH) Run(ctx context.Context, a []string) (Result, error) {
	if err := check(a, s.sudo); err != nil {
		return Result{}, err
	}
	if s.dir == "" {
		return Result{}, fmt.Errorf("%w: closed session", ErrTransport)
	}
	args := append(s.args(), "-o", "ControlMaster=auto", "-o", "ControlPersist=60s", "--", s.host, remote(a))
	r, err := execute(ctx, s.timeout, args)
	if err != nil {
		return r, fmt.Errorf("%w: %w", ErrTransport, err)
	}
	if r.Exit == 255 {
		return r, fmt.Errorf("%w: %q", ErrTransport, bytes.TrimSpace(r.Stderr))
	}
	return r, nil
}

// Quote encodes one argument for the remote shell or a copyable command.
func Quote(arg string) string { return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'" }

func remote(a []string) string {
	var b strings.Builder
	b.WriteString("exec env LC_ALL=C")
	for _, arg := range a {
		b.WriteByte(' ')
		b.WriteString(Quote(arg))
	}
	return b.String()
}

func commandTimeout(timeout time.Duration) time.Duration {
	if timeout <= 0 {
		return 30 * time.Second
	}
	return timeout
}

func execute(ctx context.Context, timeout time.Duration, a []string) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout(timeout))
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
