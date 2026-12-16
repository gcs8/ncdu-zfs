package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"
)

// A process that exits nonzero returns its status in Exit. Errors mean
// rejection, cancellation, transport or recording failure.
type Runner interface {
	Run(context.Context, []string) (Result, error)
}

type Result struct {
	Stdout, Stderr []byte
	Exit           int
	StderrLines    int
	StartedAt      time.Time
	Duration       time.Duration
}

// MaxConcurrency caps simultaneous commands per process, keyed by the literal
// --ssh destination string (the CLI creates one SSH runner per process).
const MaxConcurrency = 3

var (
	localSlots = make(chan struct{}, MaxConcurrency)
	sshSlotsMu sync.Mutex
	sshSlots   = map[string]chan struct{}{}
)

func hostSlots(host string) chan struct{} {
	sshSlotsMu.Lock()
	defer sshSlotsMu.Unlock()
	if s := sshSlots[host]; s != nil {
		return s
	}
	s := make(chan struct{}, MaxConcurrency)
	sshSlots[host] = s
	return s
}

func acquireSlot(ctx context.Context, slots chan struct{}) (func(), error) {
	if slots == nil {
		return func() {}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case slots <- struct{}{}:
	}
	if err := ctx.Err(); err != nil {
		<-slots
		return nil, err
	}
	return func() { <-slots }, nil
}

type Local struct {
	ZDBOutputLimit                   int
	Timeout, ZDBTimeout, ScanTimeout time.Duration
	Sudo                             bool
}

func (l Local) execute(ctx context.Context, timeout time.Duration, a []string, dst io.Writer) (Result, error) {
	release, err := acquireSlot(ctx, localSlots)
	if err != nil {
		return Result{Exit: -1}, err
	}
	defer release()
	return execute(ctx, timeout, a, false, dst)
}

func (l Local) Run(ctx context.Context, a []string) (Result, error) {
	if err := checkBuffered(a, l.Sudo); err != nil {
		return Result{}, err
	}
	return l.execute(ctx, commandTimeout(l.Timeout, l.ZDBTimeout, a), a, nil)
}

var ErrTransport = errors.New("SSH transport error")

var destination = regexp.MustCompile(`^([a-zA-Z0-9_][a-zA-Z0-9_.-]*@)?[a-zA-Z0-9_:][a-zA-Z0-9_.:%-]*$`)

type SSH struct {
	ZDBOutputLimit                   int
	host, dir                        string
	timeout, zdbTimeout, scanTimeout time.Duration
	sudo                             bool
	controlMu                        chan struct{}
	slots                            chan struct{}
}

// NewSSH scopes a private multiplexed connection to this invocation.
func NewSSH(host string, timeout, zdbTimeout, scanTimeout time.Duration, sudo bool) (*SSH, error) {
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
	tok := make(chan struct{}, 1)
	tok <- struct{}{}
	return &SSH{
		host: host, dir: dir, timeout: timeout, zdbTimeout: zdbTimeout, scanTimeout: scanTimeout, sudo: sudo,
		controlMu: tok, slots: hostSlots(host),
	}, nil
}

// acquireMaster serializes only the first multiplexed command while the
// ControlMaster socket does not yet exist, avoiding concurrent bind races.
func (s *SSH) acquireMaster(ctx context.Context) (func(), error) {
	if s.controlMu == nil {
		return func() {}, nil
	}
	sock := filepath.Join(s.dir, "c")
	if _, err := os.Stat(sock); err == nil {
		return func() {}, nil
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.controlMu:
	}
	if _, err := os.Stat(sock); err == nil {
		s.controlMu <- struct{}{}
		return func() {}, nil
	}
	return func() { s.controlMu <- struct{}{} }, nil
}

func (s *SSH) args() []string {
	seconds := max(1, min(10, int(commandTimeout(s.timeout, 0, nil)/time.Second)))
	return []string{"ssh", "-o", "BatchMode=yes", "-o", "ClearAllForwardings=yes", "-o", fmt.Sprintf("ConnectTimeout=%d", seconds)}
}

func (s *SSH) control() string {
	return strings.ReplaceAll(filepath.Join(s.dir, "c"), "%", "%%")
}

func (s *SSH) Close() {
	if s.dir == "" {
		return
	}
	// Cleanup must also run after an interrupt. ControlPersist bounds orphan lifetime.
	_, _ = execute(context.Background(), 3*time.Second, append(s.args(), "-S", s.control(), "-O", "exit", "--", s.host), false, nil)
	_ = os.RemoveAll(s.dir)
	s.dir = ""
}

func (s *SSH) Run(ctx context.Context, a []string) (Result, error) {
	if err := checkBuffered(a, s.sudo); err != nil {
		return Result{}, err
	}
	return s.run(ctx, a, nil)
}

func (s *SSH) run(ctx context.Context, a []string, dst io.Writer) (Result, error) {
	if s.dir == "" {
		return Result{}, fmt.Errorf("%w: closed session", ErrTransport)
	}
	releaseSlot, err := acquireSlot(ctx, s.slots)
	if err != nil {
		return Result{Exit: -1}, fmt.Errorf("%w: %w", ErrTransport, err)
	}
	defer releaseSlot()
	args := s.args()
	command := remote(a)
	// Long-running zdb and command history need a watchdog or a cancellation PTY.
	// sudo -n test is a short, non-interactive stat; use ordinary -T SSH
	// so its diagnostics stay separate from stdout.
	longRead := isZDB(a) || isCommandHistory(a)
	watchDedicated := longRead && a[0] != "sudo"
	privileged := longRead && !watchDedicated
	isSudoTest := len(a) > 2 && a[0] == "sudo" && a[2] == "test"
	watchMux := !longRead && !isSudoTest && dst == nil
	watch := watchDedicated || watchMux
	if watchDedicated || privileged {
		args = s.dedicated()
		if watchDedicated {
			args = append(args, "-T")
			command = watched(a, watchCommand)
		} else {
			args = append(args, "-tt")
			command = remote(append([]string{"/bin/sh", "-c", requireTTY, "run-zdb"}, a...))
		}
	} else {
		release, err := s.acquireMaster(ctx)
		if err != nil {
			return Result{}, fmt.Errorf("%w: %w", ErrTransport, err)
		}
		defer release()
		args = append(args, "-T", "-S", s.control(), "-o", "ControlMaster=auto", "-o", "ControlPersist=60s")
		if watchMux {
			command = watched(a, watchCommand)
		}
	}
	args = append(args, "--", s.host, command)
	r, err := execute(ctx, commandTimeout(s.timeout, s.zdbTimeout, a), args, watch, dst)
	if sink, ok := dst.(*inspectionSink); ok && privileged && err == nil && sink.pty.refused(r.Exit) {
		return r, fmt.Errorf("%w: %w", ErrTransport, ErrNoPTY)
	}
	// An SSH failure (255) would otherwise quote raw stderr in the error.
	if isSudoTest && r.Exit == 255 {
		r.Stderr = []byte("cache check failed")
	}
	var stdinHint error
	if watchDedicated {
		stdinHint = ErrZDBStdin
		if isCommandHistory(a) {
			stdinHint = errors.New("remote history stopped; check SSH StdinNull or -n for closed stdin")
		}
	} else if watchMux {
		stdinHint = ErrRemoteStdin
	}
	return sshResult(r, err, stdinHint, privileged)
}

func sshResult(r Result, err error, stdinHint error, privileged bool) (Result, error) {
	if err != nil {
		return r, fmt.Errorf("%w: %w", ErrTransport, err)
	}
	// Cancellation and timeouts already returned above. An unsolicited
	// TERM or KILL can mean the watchdog received immediate EOF.
	if stdinHint != nil && (r.Exit == 143 || r.Exit == 137) {
		return r, fmt.Errorf("%w: %w (exit %d)", ErrTransport, stdinHint, r.Exit)
	}
	if privileged && (r.Exit == 97 && bytes.Contains(r.Stderr, []byte(ttyRefused)) ||
		r.Exit == 255 && bytes.Contains(r.Stderr, []byte(ptyAllocationFailed))) {
		return r, fmt.Errorf("%w: %w", ErrTransport, ErrNoPTY)
	}
	if r.Exit == 255 {
		return r, fmt.Errorf("%w: %q", ErrTransport, bytes.TrimSpace(r.Stderr))
	}
	if privileged && r.Exit != 0 && len(r.Stdout) > 0 {
		// A PTY merges remote diagnostics and stdout. Bound the failure detail.
		r.Stderr = bytes.Clone(r.Stdout[max(0, len(r.Stdout)-4096):])
	}
	return r, nil
}

func (s *SSH) dedicated() []string {
	return append(s.args(), "-S", "none", "-o", "ControlMaster=no", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3")
}

func watched(a []string, script string) string {
	return remote(append([]string{"/bin/sh", "-c", script, "watch-" + a[0]}, a...))
}

// Quote encodes one argument for the remote shell or a copyable command.
func Quote(arg string) string { return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'" }

const sbinPath = "/usr/sbin:/sbin:/usr/local/sbin"

func remote(a []string) string {
	var b strings.Builder
	// Clear even unknown ZDB_* overrides on the inspected host. Keep
	// its search path (including /usr/local/sbin on FreeBSD), then append
	// the system sbin directories: non-root logins (TrueNAS SCALE) often
	// lack them. The login shell may be csh (reads "$PATH:/" as a variable
	// modifier) or fish (rejects ${PATH}), so close the quote before the
	// colon; the unquoted suffix has no space, glob, $, ! or ~. A working
	// login always has a nonempty PATH (env itself is found through it).
	b.WriteString(`exec env -i PATH="$PATH":` + sbinPath + ` LC_ALL=C`)
	for _, arg := range a {
		b.WriteByte(' ')
		b.WriteString(Quote(arg))
	}
	return b.String()
}

func isZDB(a []string) bool {
	return len(a) > 0 && (a[0] == "zdb" || len(a) > 2 && a[0] == "sudo" && a[2] == "zdb")
}

// The login shell may not be sh. Pass the fixed script as one argument to
// /bin/sh and the checked argv as positional parameters, never shell source.
// Save ssh stdin before backgrounding: POSIX sh can give async jobs /dev/null.
// Close spare descriptors too: bsd-csh leaves stdout and stderr copies
// on 4 and 5, which would keep SSH open for the watchdog sleep.
const watchCommand = `exec 3<&0; "$@" </dev/null 3<&- & pid=$!; ` +
	`(IFS= read -r line; kill -TERM "$pid" && sleep 2 && kill -KILL "$pid") ` +
	`<&3 3<&- >/dev/null 2>&1 4>&- 5>&- 6>&- 7>&- 8>&- 9>&- & wd=$!; ` +
	waitWatched
const waitWatched = `wait "$pid" 2>/dev/null; rc=$?; kill "$wd" 2>/dev/null; wait "$wd" 2>/dev/null; exit "$rc"`

const ptyAllocationFailed = "PTY allocation request failed"
const ttyRefused = "PTY refused by remote sshd; refusing un-cancellable read"

var ErrNoPTY = errors.New(ttyRefused)
var ErrFindStdin = errors.New("remote find stopped; check SSH StdinNull or -n for closed stdin")
var ErrZDBStdin = errors.New("remote zdb stopped; check SSH StdinNull or -n for closed stdin")
var ErrRemoteStdin = errors.New("remote command stopped; check SSH StdinNull or -n for closed stdin")

const requireTTY = `test -t 0 || { echo '` + ttyRefused + `' >&2; exit 97; }; exec "$@"`

func commandTimeout(timeout, zdbTimeout time.Duration, a []string) time.Duration {
	if isZDB(a) {
		if zdbTimeout > 0 {
			return zdbTimeout
		}
		return 12 * time.Hour
	}
	if timeout <= 0 {
		return 30 * time.Second
	}
	return timeout
}

// Poll propagates a strict budget through ordinary Local, SSH and Record
// execution. Only the live feeds use it, never full inventory or zdb.
type pollKey struct{}

const pollBytes = 2 << 20

var errPollLimit = errors.New("meter output exceeds 2 MiB")

func Poll(ctx context.Context, r Runner, argv []string) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return r.Run(context.WithValue(ctx, pollKey{}, true), argv)
}

type pollWriter struct {
	out    *bytes.Buffer
	used   *atomic.Int64
	cancel context.CancelFunc
}

func (w pollWriter) Write(p []byte) (int, error) {
	if w.used.Add(int64(len(p))) > pollBytes {
		w.cancel()
		return 0, errPollLimit
	}
	return w.out.Write(p)
}

func execute(ctx context.Context, timeout time.Duration, a []string, watch bool, dst io.Writer) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, a[0], a[1:]...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool {
		return strings.HasPrefix(v, "SPA_CONFIG_PATH=") || strings.HasPrefix(v, "ZDB_")
	})
	cmd.Env = append(cmd.Env, "LC_ALL=C")
	cmd.WaitDelay = time.Second
	var out, stderr bytes.Buffer
	var diag limitedDiagnostic
	cmd.Stdout, cmd.Stderr = &out, &stderr
	var used atomic.Int64
	if ctx.Value(pollKey{}) == true {
		cmd.Stdout = pollWriter{&out, &used, cancel}
		cmd.Stderr = pollWriter{&stderr, &used, cancel}
	}
	if dst != nil {
		cmd.Stdout = dst
		cmd.Stderr = &diag
		if sink, ok := dst.(*inspectionSink); ok {
			// Decode only fixed refusal signatures and opt-in zdb redraws.
			// Never copy stderr or a merged PTY tail into a result.
			cmd.Stderr = &sink.pty
			if sink.progress != nil {
				cmd.Stderr = io.MultiWriter(&sink.pty, &blockRedraw{progress: sink.progress})
			}
			sink.cancel = cancel
		} else if !watch {
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		}
	}
	if watch {
		// Keep stdin open until cancel or process death. Allow the watchdog's
		// TERM/KILL sequence to finish before forcibly closing the SSH client.
		pipe, err := cmd.StdinPipe()
		if err != nil {
			return Result{}, err
		}
		defer pipe.Close()
		cmd.Cancel = pipe.Close
		cmd.WaitDelay = 3 * time.Second
		if ctx.Value(pollKey{}) == true {
			deadline, _ := ctx.Deadline()
			cmd.Cancel = func() error {
				// os/exec starts WaitDelay after Cancel returns. Fit the grace
				// period inside the poll budget; zero would disable the timer.
				cmd.WaitDelay = max(time.Nanosecond, min(cmd.WaitDelay, time.Until(deadline)))
				return pipe.Close()
			}
		}
	}
	start := time.Now()
	var err error
	if a[0] == "sudo" && (isZDB(a) || isCommandHistory(a)) {
		err = runSudo(ctx, cmd)
		var orphan *OrphanError
		if errors.As(err, &orphan) {
			return Result{Exit: -1, Duration: time.Since(start)}, err
		}
	} else if a[0] == "ssh" || dst != nil {
		err = runChild(cmd)
	} else {
		err = cmd.Run()
	}
	r := Result{Stdout: out.Bytes(), Stderr: stderr.Bytes(), Exit: cmd.ProcessState.ExitCode(), StartedAt: start.UTC(), Duration: time.Since(start)}
	if dst != nil {
		r.Stderr = diag.sample.Bytes()
		r.StderrLines = diag.lines
		if diag.partial {
			r.StderrLines++
		}
	}
	if used.Load() > pollBytes {
		return Result{Exit: -1, Duration: r.Duration}, errPollLimit
	}
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && r.Exit >= 0 {
		err = nil
	}
	return r, err
}

// OrphanError reports a sudo process that did not acknowledge a terminal hangup.
type OrphanError struct{ PID int }

func (e *OrphanError) Error() string {
	return fmt.Sprintf("inspection may still be running as root, pid %d", e.PID)
}

func runSudo(ctx context.Context, cmd *exec.Cmd) error {
	// Keep stdout/stderr as pipes. The slave is stdin and the controlling tty
	// of a new session. Closing its master works even when kill returns EPERM.
	cmd.Cancel = nil
	cmd.WaitDelay = 0 // Own the bounded wait; os/exec cannot kill setuid sudo.
	master, err := pty.Start(cmd)
	if err != nil {
		return err
	}
	defer master.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	master.Close()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		// Wait retains ownership of the buffers until the child is reaped.
		return &OrphanError{cmd.Process.Pid}
	}
}
