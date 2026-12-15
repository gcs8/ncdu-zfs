package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

// Permanent storage-safety boundary. No ZFS installation needed.
func TestAllowlist(t *testing.T) {
	for _, cmd := range []string{
		"uname -s",
		"zfs destroy -nvp tank@a%b",
		"zfs destroy -vpn tank@x",
		"zfs destroy -n tank/-opt@s",
		"zfs destroy -n tank@-opt",
		"zfs diff tank@a",
		"zfs diff -FHt tank@a tank",
		"zfs holds tank@x",
		"zpool iostat -v tank",
		"zdb -U /etc/zfs/zpool.cache -P -Lbbbs tank",
		"test -s /etc/zfs/zpool.cache",
		"zdb -U /data/zfs/zpool.cache -P -Lbbbs Dev-Pool",
		"zpool get -H -o value cachefile tank",
		"zpool get -Hp -o value ashift tank",
		"zfs get -Hp -o value -t filesystem -r copies tank",
		"cat /proc/spl/kstat/zfs/arcstats",
		"sysctl -q kstat.zfs.misc.arcstats",
	} {
		if err := Check(strings.Fields(cmd)); err != nil {
			t.Errorf("%s: %v", cmd, err)
		}
	}
	for _, cmd := range []string{
		"",
		"zfs",
		"zfs version extra",
		"uname -a", "find /tank -delete", "find /tank -xdev -exec rm {} +",
		"zfs diff -F",
		"zfs diff -o file tank@a",
		"zfs diff tank@a tank@b tank@c",
		"zfs diff tank@a -t",
		"zfs snapshot tank@s",
		"zfs set readonly=off tank",
		"zfs destroy -r tank@x",
		"zfs destroy -vp tank@x",
		"zfs destroy tank@x -n",
		"zfs destroy --n tank@x",
		"zfs destroy -n tank@a tank@b",
		"zfs destroy -n tank",
		"zpool scrub tank",
		"zpool iostat 1",
		"zpool iostat Inf",
		"zpool iostat tank 0.5 2",
		"zpool status -vc script",
		"zpool list -c script",
		"cat /etc/shadow",
		"cat /proc/spl/kstat/zfs/../../keys",
		"sysctl -q kstat.zfs.misc.arcstats=0",
		"zdb -F",
		"zdb -U /data/cache -dd tank/fs", "zdb -P -Lbbbs tank", "zdb -C tank", "zdb -dd tank/fs", "zdb -U /cache -U /other -C tank",
		"test -s relative", "test -s /dev/zero", "test -s /proc/1/status", "test -s /etc/../cache", "test -s /cache extra", "test -w /cache",
		"zdb -U relative/path -b tank",
		"zdb -U / -b tank",
		"zdb -U /dev/zero -b tank",
		"zdb -U /proc/self/fd/0 -b tank",
		"zdb -U /data/../cache -b tank",
		"zdb -U -P -b tank",
		"zdb -U /data/cache -F tank",
		"zdb -U /data/cache tank",
		"zdb -bRX tank",
		"sudo -n zfs diff tank@x",
	} {
		if Check(strings.Fields(cmd)) == nil {
			t.Errorf("allowed %s", cmd)
		}
	}
	for _, argv := range [][]string{
		{"zpool", "list", "lab  pool"},
		{"zfs", "diff", "lab  pool/new@-snap", "lab  pool/new"},
		{"zfs", "destroy", "-nvp", "tank/-new@-first% last"},
		{"zfs", "destroy", "-nvp", "lab  pool/ lead@one%two"},
		{"zfs", "diff", "lab pool/My Data@snap one", "lab pool/My Data"},
		{"zfs", "destroy", "-nvp", "lab pool/My Data@snap one%snap two"},
	} {
		if err := Check(argv); err != nil {
			t.Errorf("%q: %v", argv, err)
		}
	}
	for _, argv := range [][]string{
		{"zpool", "list", "-lab pool"},
		{"zpool", "status", "lab pool "},
		{"zpool", "list", "-c script"},
		{"zfs", "destroy", "-nvp", "-lab pool/My Data@snap one"},
		{"zfs", "destroy", "-nvp", "-r/-new@-snap"},
		{"zfs", "destroy", "-nvp", "tank/-new@s", "-r"},
		{"zfs", "destroy", "-r", "tank/-new@-snap"},
		{"zfs", "diff", "tank/-new@a", "-o"},
		{"zdb", "-b", "-R/ lead"},
	} {
		if Check(argv) == nil {
			t.Errorf("allowed %q", argv)
		}
	}
	for _, name := range []string{"-r", "-o/ lead", " -dash", "lab  pool//new", "tank/", "tank/-new@x"} {
		if ValidDataset(name) {
			t.Errorf("accepted dataset %q", name)
		}
	}
	for _, sep := range []string{"\x00", "\r", "\n"} {
		if Check([]string{"zfs", "get", "tank" + sep + "other"}) == nil ||
			Check([]string{"zdb", "-U", "/data/" + sep + "cache", "-b", "tank"}) == nil {
			t.Errorf("accepted %q", sep)
		}
	}
	if check([]string{"sudo", "-n", "zdb", "-U", "/etc/zfs/zpool.cache", "-P", "-Lbbbs", "tank"}, true) != nil ||
		check([]string{"sudo", "-n", "zdb", "-U", "/etc/zfs/zpool.cache", "-D", "tank"}, true) == nil ||
		check([]string{"sudo", "-n", "zdb", "-D", "tank"}, true) == nil ||
		check([]string{"sudo", "-n", "zfs", "get", "all"}, true) == nil {
		t.Fatal("sudo scope")
	}
	if got := remote([]string{"zfs", "get", "a'; echo x"}); got != `exec env -i PATH="$PATH":/usr/sbin:/sbin:/usr/local/sbin LC_ALL=C 'zfs' 'get' 'a'\''; echo x'` {
		t.Errorf("unsafe quoting: %q", got)
	}
}

func TestSudoCacheAllowlist(t *testing.T) {
	for _, flag := range []string{"-f", "-s"} {
		a := []string{"sudo", "-n", "test", flag, "/data/zfs/zpool.cache"}
		if check(a, true) != nil || Check(a) == nil {
			t.Errorf("sudo scope: %q", a)
		}
		a[4] = "/etc/zfs/zpool.cache"
		if err := check(a, true); err != nil {
			t.Errorf("default cache: %v", err)
		}
	}
	for _, cmd := range []string{
		"sudo test -f /data/zfs/zpool.cache", "sudo -n test -d /data/zfs/zpool.cache",
		"sudo -n test -f /etc/shadow", "sudo -n test -f /etc", "sudo -n test -s /etc", "sudo -n test -f /etc/zfs", "sudo -n test -s relative",
		"sudo -n test -f /proc/zpool.cache", "sudo -n test -s /dev/zero",
		"sudo -n test -f /data/../zpool.cache", "sudo -n test -s /cache extra",
		"sudo -n test -f", "sudo -n cat /data/zfs/zpool.cache",
	} {
		if check(strings.Fields(cmd), true) == nil {
			t.Errorf("allowed %s", cmd)
		}
	}
}

func TestRecording(t *testing.T) {
	dir := t.TempDir()
	rec, err := NewRecord(dir, Local{}, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	ctx := t.Context()
	if _, err = rec.Run(ctx, []string{"echo", "blocked"}); err == nil {
		t.Fatal("executed outside allowlist")
	}
	// Exercise real exec and exit status capture without touching ZFS.
	t.Setenv("PATH", dir)
	t.Setenv("LC_ALL", "POSIX")
	script := []byte("#!/bin/sh\nprintf %s \"$LC_ALL\"\nprintf warning >&2\nexit 5\n")
	if err := os.WriteFile(filepath.Join(dir, "zfs"), script, 0700); err != nil {
		t.Fatal(err)
	}
	argv := []string{"zfs", "version"}
	if _, err = rec.Run(ctx, argv); err != nil {
		t.Fatal(err)
	}
	// An open reader of manifest.json must never see partial JSON across appends or Close.
	mf, err := os.Open(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer mf.Close()
	var head [1]byte
	if _, err := mf.Read(head[:]); err != nil {
		t.Fatal(err)
	}
	// Saving another command must preserve a complete, replayable array.
	second := []string{"zfs", "list"}
	if _, err = rec.Run(ctx, second); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "zdb"), []byte("#!/bin/sh\necho 'bp count: 1'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	blocks := strings.Fields("zdb -U /etc/zfs/zpool.cache -P -Lbbbs tank")
	live, err := rec.Run(ctx, blocks)
	if err != nil || live.StartedAt.IsZero() {
		t.Fatalf("live traversal: %+v %v", live, err)
	}
	replay, err := NewReplay(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.Close()
	if got, err := replay.Run(ctx, blocks); err != nil || !got.StartedAt.Equal(live.StartedAt) || got.Duration != live.Duration {
		t.Fatalf("traversal timing changed: live %+v, replay %+v, err %v", live, got, err)
	}
	if got, err := replay.Run(ctx, argv); err != nil ||
		got.Exit != 5 ||
		string(got.Stdout) != "C" ||
		string(got.Stderr) != "warning" {
		t.Fatalf("lost command result: %+v %v", got, err)
	}
	if got, err := replay.Run(ctx, second); err != nil || got.Exit != 5 {
		t.Fatalf("second result: %+v %v", got, err)
	}
	if _, err = replay.Run(ctx, []string{"zpool", "version"}); err == nil {
		t.Fatal("replay miss succeeded")
	}
	if err := rec.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	rest, err := io.ReadAll(mf)
	if err != nil || !json.Valid(append(head[:], rest...)) {
		t.Fatalf("open manifest reader saw invalid JSON: %v %q", err, append(head[:], rest...))
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal not cleaned up after Close: %v", err)
	}
	closed, err := NewReplay(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer closed.Close()
	if got, err := closed.Run(ctx, second); err != nil || got.Exit != 5 {
		t.Fatalf("post-Close replay: %+v %v", got, err)
	}
	// Concurrent NewReplay across Record.Close must never observe zero entries.
	okRunner := recordStub{}
	for iter := range 60 {
		cdir := filepath.Join(t.TempDir(), "c")
		crec, err := NewRecord(cdir, okRunner, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := crec.Run(ctx, []string{"zfs", "version"}); err != nil {
			t.Fatal(err)
		}
		stop := make(chan struct{})
		var rwg sync.WaitGroup
		miss := make(chan error, 5)
		for range 4 {
			rwg.Add(1)
			go func() {
				defer rwg.Done()
				for {
					rp, err := NewReplay(cdir, false)
					if err != nil {
						select {
						case miss <- err:
						default:
						}
						return
					}
					has := rp.Has([]string{"zfs", "version"})
					rp.Close()
					if !has {
						select {
						case miss <- errors.New("concurrent NewReplay observed zero entries"):
						default:
						}
						return
					}
					select {
					case <-stop:
						return
					default:
					}
				}
			}()
		}
		if err := crec.Close(); err != nil {
			close(stop)
			rwg.Wait()
			t.Fatalf("iter %d close: %v", iter, err)
		}
		close(stop)
		rwg.Wait()
		select {
		case err := <-miss:
			t.Fatalf("iter %d: %v", iter, err)
		default:
		}
	}
	// Finalization error must be returned by Close while retaining the recoverable journal.
	fdir := filepath.Join(t.TempDir(), "fail")
	frec, err := NewRecord(fdir, okRunner, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := frec.Run(ctx, []string{"zfs", "version"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fdir, "manifest.tmp"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := frec.Close(); !errors.Is(err, ErrRecord) {
		t.Fatalf("Close did not surface finalization error: %v", err)
	}
	recovered, err := NewReplay(fdir, false)
	if err != nil {
		t.Fatalf("journal recovery after Close failure: %v", err)
	}
	defer recovered.Close()
	if !recovered.Has([]string{"zfs", "version"}) {
		t.Fatal("lost recorded entry after Close failure")
	}
}

type recordStub struct{}

func (recordStub) Run(context.Context, []string) (Result, error) {
	return Result{Stdout: []byte("ok\n")}, nil
}

func TestBlockRedraw(t *testing.T) {
	const line = "  12G completed ( 123MB/s) estimated time remaining: 1hr 02min 03sec        "
	var p BlockProgress
	r := blockRedraw{progress: &p}
	for _, bad := range []string{
		line + "\r", "\n" + line + "\r", "\r" + line + "PRIVATE\n", "\r" + line[1:] + "\r",
		"\r" + strings.Replace(line, " 123", "123", 1) + "\n",
		"\r" + strings.Replace(line, "02min", "62min", 1) + "\r",
		"\r" + strings.Repeat("x", 4128) + line + "\n",
	} {
		_, _ = r.Write([]byte(bad))
		if p.Status() != "" {
			t.Fatal("accepted malformed progress", p.Status())
		}
	}
	for _, b := range []byte("\r" + line + "\r") {
		_, _ = r.Write([]byte{b})
	}
	if p.Status() != "zdb: 12G done, 123 MB/s, est. 1h02m03s left" {
		t.Fatal(p.Status())
	}
}

func TestLegacyBlockReplay(t *testing.T) {
	dir := t.TempDir()
	a := []string{"sudo", "-n", "zdb", "-U", "/data/cache", "-P", "-Lbbbs", "tank"}
	e := entry{Argv: a, Stdout: "out", Stderr: "err", Timestamp: time.Unix(42, 0).UTC(), Duration: time.Minute}
	bad := e
	bad.Argv = append(slices.Clone(a[:len(a)-1]), "other")
	bad.Error = "PRIVATE_failure"
	manifest, err := json.Marshal([]entry{e, bad})
	if err != nil {
		t.Fatal(err)
	}
	// v0.4.0 saved merged PTY progress. The last line lacks a newline.
	progress := strings.Repeat("PRIVATE_progress completed, estimated time remaining\r", 90000)
	for name, data := range map[string]string{
		"manifest.json": string(manifest), "err": "PRIVATE_stderr",
		"out": progress + "bp count: 1 PRIVATE_tail\r\nPRIVATE_device\r\nbp physical: 512",
	} {
		if err := create(filepath.Join(dir, name), []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	r, err := NewReplay(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	res, err := r.Run(t.Context(), a)
	if err != nil || string(res.Stdout) != "bp count: 1\nbp physical: 512\n" || len(res.Stderr) != 0 {
		t.Error("lost counters or retained private PTY data", err)
	}
	if !res.StartedAt.Equal(e.Timestamp) || res.Duration != e.Duration {
		t.Error("lost recorded traversal timing")
	}
	if res, err := r.Run(t.Context(), bad.Argv); err == nil || strings.Contains(err.Error(), "PRIVATE") || len(res.Stdout)+len(res.Stderr) != 0 {
		t.Error("did not redact failed recording")
	}
}

func TestRemoteZDB(t *testing.T) {
	dir := t.TempDir()
	script := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	// Exercise the real remote shell string, but simulate a server that never
	// allocates a terminal. Nothing outside the temporary PATH can run as sudo.
	script("ssh", `export SPA_CONFIG_PATH=remote ZDB_DDT_UNIQUE_AGE_HIST=yes ZDB_FUTURE=remote
 for arg do :; done; exec /bin/sh -c "$arg"`)
	script("sudo", `echo unexpected; exit 9`)
	script("zdb", `test -z "${SPA_CONFIG_PATH+x}${ZDB_DDT_UNIQUE_AGE_HIST+x}${ZDB_FUTURE+x}" || exit 8
 printf '%s\n' "$@"; echo diagnostic >&2; exit 7`)
	t.Setenv("SPA_CONFIG_PATH", "local")
	t.Setenv("ZDB_DDT_UNIQUE_AGE_HIST", "yes")
	t.Setenv("ZDB_FUTURE", "local")
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	s, err := NewSSH("test", 0, 0, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(s.dir)
	a := []string{"zdb", "-U", "/data/a' ; echo BAD; $(echo unsafe)", "-P", "-Lbbbs", "lab pool"}
	if r, err := (Local{}).Run(t.Context(), a); err != nil || r.Exit != 7 {
		t.Errorf("local zdb inherited overrides: %d %v", r.Exit, err)
	}
	r, err := s.Run(t.Context(), a)
	if err != nil || r.Exit != 7 || string(r.Stdout) != strings.Join(a[1:], "\n")+"\n" || string(r.Stderr) != "diagnostic\n" {
		t.Errorf("separate streams, status or quoting lost: %+v %v", r, err)
	}
	r, err = s.Run(t.Context(), append([]string{"sudo", "-n"}, a...))
	if err == nil || !strings.Contains(err.Error(), "PTY refused") || r.Exit != 97 || len(r.Stdout) != 0 {
		t.Errorf("sudo without terminal: %+v %v", r, err)
	}
	if _, err := RunBlocks(t.Context(), s, append([]string{"sudo", "-n"}, a...)); !errors.Is(err, ErrNoPTY) {
		t.Error("missing block traversal PTY guard", err)
	}
	for _, status := range []string{"143", "137"} {
		script("ssh", "exit "+status)
		if _, err := s.Run(t.Context(), a); err == nil || !strings.Contains(err.Error(), "StdinNull") {
			t.Errorf("missing stdin hint on exit %s: %v", status, err)
		}
	}
	sudo := append([]string{"sudo", "-n"}, a...)
	// Give the actual remote shell a terminal on stdin and merge its streams.
	// A diagnostic resembling a valid counter must not enter the table.
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	script("ssh", `printf '\r1.23T completed (1234MB/s) estimated time remaining: 0hr 00min 01sec        \r' >&2
 for arg do :; done; exec /bin/sh -c "$arg" <`+Quote(slave.Name())+` 2>&1`)
	script("sudo", `echo 'bp count: 1'; echo 'bp count: 2' >&2`)
	var progress BlockProgress
	if res, err := RunBlocks(WithBlockProgress(t.Context(), &progress), s, sudo); err != nil || res.Exit != 0 || string(res.Stdout) != "bp count: 1\n" {
		t.Error("sudo block output lost or merged stderr", err)
	}
	if progress.Status() != "" {
		t.Error("mistook SSH client output for remote sudo progress")
	}
	for _, refusal := range []string{"a password is required", "a terminal is required"} {
		script("sudo", `echo 'sudo: `+refusal+` PRIVATE' >&2; exit 1`)
		for _, backend := range []Runner{Local{Sudo: true}, s} {
			res, err := RunBlocks(t.Context(), backend, sudo)
			if err == nil || !strings.Contains(err.Error(), "NOPASSWD") || strings.Contains(err.Error(), "PRIVATE") || len(res.Stderr) != 0 {
				t.Errorf("%T: expected safe sudo hint", backend)
			}
		}
	}
	script("ssh", `echo partial; echo disconnected >&2; exit 255`)
	if _, err := s.Run(t.Context(), sudo); err == nil || !strings.Contains(err.Error(), "disconnected") {
		t.Errorf("lost SSH diagnostic: %v", err)
	}
	script("ssh", `echo other >&2; exit 97`)
	if r, err := s.Run(t.Context(), sudo); err != nil || r.Exit != 97 {
		t.Errorf("misclassified exit 97: %v", err)
	}
	for _, bad := range [][]string{{"zdb", "-F", "tank"}, {"sh", "-c", "zdb"}, {"sudo", "-n", "zdb", "-b", "tank;exit"}} {
		if _, err := s.Run(t.Context(), bad); err != errDenied {
			t.Fatal("allowed", bad)
		}
	}
}

func TestWalkAllowlist(t *testing.T) {
	for _, osName := range []string{"Linux", "FreeBSD"} {
		a, err := Find(osName, "/tank/my data")
		if err != nil || Check(a) != nil {
			t.Fatal(a, err)
		}
		for i := range a {
			b := append([]string(nil), a...)
			b[i] = "-delete"
			if Check(b) == nil {
				t.Fatal("accepted", b)
			}
		}
		for _, root := range []string{"/", "/proc/self", "/tank/../etc", "/data/.zfs/snapshot/s", "-exec", "/data\n/other"} {
			a[1] = root
			if Check(a) == nil {
				t.Fatal("unsafe root", root)
			}
		}
	}
}

func TestWalkCancel(t *testing.T) {
	// A buffered implementation cannot reach the callback while find is
	// still running. Cancel after the first byte, with the producer blocked.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "find"), []byte("#!/bin/sh\nprintf x; exec /bin/sleep 15\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	args, err := Find("Linux", "/tank")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err = Walk(ctx, Local{ScanTimeout: 3 * time.Second}, args, func(r io.Reader) error {
		if _, err := io.ReadFull(r, make([]byte, 1)); err != nil {
			return err
		}
		cancel()
		// The scanner expects a terminator after the first byte.
		_, err := io.ReadFull(r, make([]byte, 1))
		if err == io.EOF {
			return io.ErrUnexpectedEOF
		}
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("blocked scan: %v", err)
	}
}

// Simulate find reporting SIGPIPE if a parser stops reading before cancel.
type pipeProducer struct{ Runner }

func (pipeProducer) stream(ctx context.Context, _ []string, w io.Writer) (Result, error) {
	if _, err := w.Write([]byte("xy")); err != nil && ctx.Err() == nil {
		return Result{Exit: 141}, nil
	}
	return Result{}, ctx.Err()
}

func TestWalkParserStop(t *testing.T) {
	args, err := Find("Linux", "/tank")
	if err != nil {
		t.Fatal(err)
	}
	limit := errors.New("entry limit")
	_, err = Walk(t.Context(), pipeProducer{}, args, func(r io.Reader) error {
		if _, err := io.ReadFull(r, make([]byte, 1)); err != nil {
			return err
		}
		return limit
	})
	if err != limit {
		t.Fatalf("parser error obscured: %v", err)
	}
}

func TestWalkDiagnostics(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	ssh, err := NewSSH("test", 0, 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(ssh.dir)
	parse := func(r io.Reader) error { _, err := io.Copy(io.Discard, r); return err }
	args, err := Find("Linux", "/tank")
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"0", "1", "137", "143", "255"} {
		script := "#!/bin/sh\ni=0; while [ $i -lt 900 ]; do echo denied >&2; i=$((i+1)); done; printf tail >&2; exit " + status + "\n"
		if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		store := t.TempDir()
		rec, err := NewRecord(store, ssh, false)
		if err != nil {
			t.Fatal(err)
		}
		defer rec.Close()
		check := func(r Runner) {
			t.Helper()
			res, err := Walk(t.Context(), r, args, parse)
			switch status {
			case "0", "1":
				if err != nil || len(res.Stderr) != 4096 || res.StderrLines != 901 {
					t.Fatalf("lost diagnostics: %d %d %v", len(res.Stderr), res.StderrLines, err)
				}
			default:
				if !errors.Is(err, ErrTransport) || status != "255" && !strings.Contains(err.Error(), "StdinNull") {
					t.Fatalf("transport %s: %v", status, err)
				}
			}
		}
		check(rec)
		replay, err := NewReplay(store, false)
		if err != nil {
			t.Fatal(err)
		}
		check(replay)
		replay.Close()
	}
}
func TestMeterAllowlist(t *testing.T) {
	for _, a := range [][]string{
		{"cat", "/proc/spl/kstat/zfs/lab pool/txgs"}, {"cat", "/proc/spl/kstat/zfs/lab pool/iostats"},
		{"sysctl", "-q", "kstat.zfs.lab pool.txgs"}, {"sysctl", "-q", "kstat.zfs.Dev-Pool.misc.iostats"},
		{"zpool", "status", "-t", "lab pool"},
	} {
		if err := Check(a); err != nil {
			t.Errorf("rejected %q: %v", a, err)
		}
	}
	for _, flag := range []string{"-Hpvy", "-Hpvly", "-Hpvqy", "-Hpvwy", "-Hpvry"} {
		a := []string{"zpool", "iostat", flag, "lab pool", "1", "1"}
		if err := Check(a); err != nil {
			t.Errorf("rejected %q: %v", a, err)
		}
		for _, bad := range [][]string{a[:5], append(a, "1"), {"zpool", "iostat", flag, "tank", "1", "0"}, {"zpool", "iostat", flag, "tank", "2", "1"}, {"zpool", "iostat", flag, "-c", "1", "1"}} {
			if Check(bad) == nil {
				t.Errorf("allowed %q", bad)
			}
		}
	}
	for _, bad := range [][]string{
		{"cat", "/proc/spl/kstat/zfs/tank/other"}, {"cat", "/proc/spl/kstat/zfs/tank/sub/txgs"}, {"cat", "/proc/spl/kstat/zfs/../txgs"}, {"cat", "/proc/spl/kstat/zfs/tank;id/iostats"},
		{"sysctl", "-q", "kstat.zfs.x.y.txgs"}, {"sysctl", "-q", "kstat.zfs.tank.txgs=1"}, {"sysctl", "-q", "kstat.zfs.tank.misc.iostats.extra"},
		{"zpool", "iostat", "-Hpvcy", "tank", "1", "1"}, {"zpool", "iostat", "-Hpvy", "tank/v", "1", "1"}, {"zpool", "iostat", "-Hpvy", "lab pool", "1 1"}, {"zpool", "status", "-t", "tank", "other"},
	} {
		if Check(bad) == nil {
			t.Errorf("allowed %q", bad)
		}
	}
}

func TestRemoteMeterDeadline(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	// A stalled SSH client never reacts to stdin EOF.
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	s, err := NewSSH("lab", 0, 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(s.dir)
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = Poll(ctx, s, []string{"zpool", "iostat", "-Hpvy", "tank", "1", "1"})
	if elapsed := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || elapsed >= time.Second || len(s.slots) != 0 {
		t.Fatalf("poll returned after %v with %v, %d slots held", elapsed, err, len(s.slots))
	}
}

func TestRemoteMeter(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	// Capture the actual client options and command, including SSH quoting.
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	s, err := NewSSH("lab", 0, 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for range 2 {
		got, err := Poll(t.Context(), s, []string{"zpool", "iostat", "-Hpvly", "lab pool", "1", "1"})
		text := string(got.Stdout)
		if err != nil || !strings.Contains(text, "-S\n"+s.control()+"\n-o\nControlMaster=auto\n") ||
			!strings.Contains(text, `exec env -i PATH="$PATH":/usr/sbin:/sbin:/usr/local/sbin LC_ALL=C '/bin/sh' '-c' `+Quote(watchCommand)+` 'watch-zpool' 'zpool' 'iostat' '-Hpvly' 'lab pool' '1' '1'`) {
			t.Fatal(text, err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "cat"), []byte("#!/bin/sh\nexec dd if=/dev/zero bs=65536 count=34\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := Poll(t.Context(), Local{}, []string{"cat", "/proc/spl/kstat/zfs/arcstats"}); !errors.Is(err, errPollLimit) {
		t.Fatalf("unbounded poll: %v", err)
	}
}

// No inspection may reach buffered Run, even if prefixed with sudo.
func TestInspectionCannotBuffer(t *testing.T) {
	for _, suffix := range []string{"-C tank", "-u tank", "-l /dev/sda1", "-lu /dev/sda1", "-dddd tank", "-dddd tank 1", "-dddd tank 51 52 64", "-P tank", "-CC tank"} {
		a := append([]string{"zdb", "-U", "/etc/zfs/zpool.cache", "-P"}, strings.Fields(suffix)...)
		if Check(a) == nil || check(append([]string{"sudo", "-n"}, a...), true) == nil {
			t.Errorf("unsafe buffered inspection %q", suffix)
		}
	}
}

// Non-root logins on TrueNAS SCALE have no sbin directories in PATH.
// The remote wrapper keeps the login PATH first (as one word, even with
// spaces) and appends the system sbin directories, in whatever login shell
// runs it. csh/tcsh reject "$PATH:/..." as a bad modifier and fish rejects
// ${PATH}; the form below was verified under csh, tcsh, sh, zsh, bash and
// mksh on FreeBSD 13 (TrueNAS CORE).
func TestRemoteSearchPath(t *testing.T) {
	if !strings.HasPrefix(remote([]string{"x"}), `exec env -i PATH="$PATH":`+sbinPath+" ") {
		t.Fatal("PATH form must close the quote before the colon")
	}
	login := filepath.Join(t.TempDir(), "with space") + ":/usr/bin:/bin" // private, never world-writable
	want := login + ":" + sbinPath
	script := remote([]string{"/bin/sh", "-c", `printf %s "$PATH"`})
	ran := 0
	for _, shell := range []string{"/bin/sh", "bash", "zsh", "ksh", "mksh", "csh", "tcsh"} {
		path, err := exec.LookPath(shell)
		if err != nil {
			t.Logf("%s not installed", shell)
			continue
		}
		args := []string{"-c", script}
		switch shell {
		case "zsh", "csh", "tcsh":
			args = append([]string{"-f"}, args...) // skip user rc files
		}
		cmd := exec.Command(path, args...)
		cmd.Env = []string{"PATH=" + login, "HOME=" + t.TempDir()}
		out, err := cmd.Output()
		if err != nil || string(out) != want {
			t.Errorf("%s: PATH %q, %v; want %q", shell, out, err, want)
		}
		ran++
	}
	if ran == 0 {
		t.Fatal("no shell ran")
	}
}

// The short privileged cache probe uses the ordinary multiplexed non-PTY
// session, never the zdb PTY watchdog, and an SSH failure never quotes raw
// remote stderr.
func TestRemoteSudoTest(t *testing.T) {
	dir := t.TempDir()
	script := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	args := filepath.Join(dir, "ssh-args")
	script("ssh", `printf '%s\n' "$@" > "`+args+`"; for arg do :; done; exec /bin/sh -c "$arg"`)
	script("sudo", `test "$1" = -n || exit 9; shift; exec "$@"`)
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	s, err := NewSSH("test", 0, 0, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(s.dir)
	probe := []string{"sudo", "-n", "test", "-f", filepath.Join(dir, "missing.cache")}
	r, err := s.Run(t.Context(), probe)
	if err != nil || r.Exit != 1 {
		t.Fatalf("sudo test probe: %+v %v", r, err)
	}
	raw, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Split(string(raw), "\n"); !slices.Contains(got, "-T") || slices.Contains(got, "-tt") {
		t.Errorf("cache probe must not allocate a PTY: %q", got)
	}
	script("ssh", `echo "remote secret detail" >&2; exit 255`)
	r, err = s.Run(t.Context(), probe)
	if strings.Contains(string(r.Stderr), "secret") || err != nil && strings.Contains(err.Error(), "secret") {
		t.Errorf("SSH failure leaked stderr: %+v %v", r, err)
	}
}

func TestRemoteMultiplexWatchCancel(t *testing.T) {
	testRemoteWatchCancel(t, "zfs", func(ctx context.Context, s *SSH) (Result, error) {
		return s.Run(ctx, []string{"zfs", "version"})
	})
}

func TestRemoteMeterWatchCancel(t *testing.T) {
	testRemoteWatchCancel(t, "zpool", func(ctx context.Context, s *SSH) (Result, error) {
		return Poll(ctx, s, []string{"zpool", "iostat", "-Hpvy", "lab pool", "1", "1"})
	})
}

func testRemoteWatchCancel(t *testing.T, name string, run func(context.Context, *SSH) (Result, error)) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, body string) {
		must(os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700))
	}
	// Forward stdin like sshd into a separate child PID so WaitDelay killing
	// fake ssh cannot reap the child if the remote EOF watchdog is removed.
	// Linux bsd-csh also passes copies of stdout and stderr to the wrapper.
	write("ssh", `for arg do :; done; exec 3<&0; /bin/sh -c "$arg" <&3 4>&1 5>&2 & wait $!`)
	write(name, `echo $$ > "`+pidFile+`.tmp" && mv "`+pidFile+`.tmp" "`+pidFile+`"; exec /bin/sleep 30`)
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	s, err := NewSSH("test", 5*time.Second, 0, 0, false)
	must(err)
	defer os.RemoveAll(s.dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := run(ctx, s); done <- err }()
	var pid int
	for ctx.Err() == nil {
		select {
		case err := <-done:
			t.Fatalf("ssh exited before ready: %v", err)
		default:
		}
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, err = strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 {
				break
			}
		}
	}
	if pid <= 0 {
		t.Fatal("no remote child PID")
	}
	start := time.Now()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("cancel error: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= time.Second || len(s.slots) != 0 {
		t.Errorf("cancel took %v, %d host slots still held", elapsed, len(s.slots))
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("remote child pid %d survived cancel: %v", pid, err)
	}
	write("ssh", `exit 143`)
	if _, err := run(t.Context(), s); !errors.Is(err, ErrRemoteStdin) {
		t.Fatalf("missing stdin hint: %v", err)
	}
}

func TestHostConcurrencyCap(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, body string) {
		must(os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700))
	}
	write("ssh", `for arg do :; done; exec 4<&0; /bin/sh -c "$arg" <&4 4<&- & wait $!`)
	t.Setenv("PATH", dir+":/usr/bin:/bin")

	checkCap := func(label string, runners []Runner) {
		t.Helper()
		sub := t.TempDir()
		startedPath := filepath.Join(sub, "started")
		gatePath := filepath.Join(sub, "gate")
		openPath := filepath.Join(sub, "open")
		must(syscall.Mkfifo(startedPath, 0600))
		must(syscall.Mkfifo(gatePath, 0600))
		write("zfs", `echo "$$" > "`+startedPath+`"; [ -e "`+openPath+`" ] || read _ < "`+gatePath+`"; echo ok`)

		startedFile, err := os.OpenFile(startedPath, os.O_RDWR, 0)
		must(err)
		defer startedFile.Close()
		gateFile, err := os.OpenFile(gatePath, os.O_RDWR, 0)
		must(err)
		released := false
		release := func() {
			if !released {
				released = true
				_ = os.WriteFile(openPath, nil, 0600)
				_ = gateFile.Close()
			}
		}
		defer release()

		started := make(chan string, 16)
		go func() {
			sc := bufio.NewScanner(startedFile)
			for sc.Scan() {
				started <- sc.Text()
			}
		}()

		const total = 5
		var wg sync.WaitGroup
		errs := make(chan error, total)
		for i := range total {
			wg.Add(1)
			r := runners[i%len(runners)]
			go func() {
				defer wg.Done()
				res, err := r.Run(t.Context(), []string{"zfs", "version"})
				if err != nil {
					errs <- err
					return
				}
				if strings.TrimSpace(string(res.Stdout)) != "ok" {
					errs <- errors.New("unexpected stdout: " + string(res.Stdout))
				}
			}()
		}
		for range MaxConcurrency {
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				release()
				wg.Wait()
				t.Fatalf("%s: timed out waiting for %d concurrent starts", label, MaxConcurrency)
			}
		}
		// While 3 slots are held, a 4th command must not start and a canceled waiter must return promptly.
		wctx, wcancel := context.WithCancel(t.Context())
		werr := make(chan error, 1)
		go func() { _, err := runners[0].Run(wctx, []string{"zfs", "version"}); werr <- err }()
		select {
		case pid := <-started:
			wcancel()
			release()
			wg.Wait()
			t.Fatalf("%s: exceeded concurrency cap %d (4th pid %s started)", label, MaxConcurrency, pid)
		case <-time.After(150 * time.Millisecond):
		}
		wcancel()
		select {
		case err := <-werr:
			if !errors.Is(err, context.Canceled) {
				release()
				wg.Wait()
				t.Fatalf("%s: slot waiter cancel err=%v", label, err)
			}
		case <-time.After(500 * time.Millisecond):
			release()
			wg.Wait()
			t.Fatalf("%s: slot waiter ignored context cancellation", label)
		}
		release()
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("%s: command failed: %v", label, err)
		}
	}

	checkCap("Local", []Runner{Local{Timeout: 5 * time.Second}})

	// Two independent SSH runners for the same destination must share the host-wide cap of 3.
	s1, err := NewSSH("cap-host", 5*time.Second, 0, 0, false)
	must(err)
	defer os.RemoveAll(s1.dir)
	s2, err := NewSSH("cap-host", 5*time.Second, 0, 0, false)
	must(err)
	defer os.RemoveAll(s2.dir)
	// Pre-create warm ControlMaster placeholders so acquireMaster does not serialize commands.
	must(os.WriteFile(filepath.Join(s1.dir, "c"), nil, 0600))
	must(os.WriteFile(filepath.Join(s2.dir, "c"), nil, 0600))
	checkCap("SSH-shared-host", []Runner{s1, s2})

	// SSH.stream must share the same per-destination host cap.
	write("find", "exit 0")
	findArgs, err := Find("Linux", "/mnt/test")
	must(err)
	for range MaxConcurrency {
		s1.slots <- struct{}{}
	}
	wctx, wcancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	_, err = Walk(wctx, s2, findArgs, func(r io.Reader) error { _, err := io.Copy(io.Discard, r); return err })
	wcancel()
	for range MaxConcurrency {
		<-s1.slots
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("SSH.stream bypassed host cap: err=%v", err)
	}
	if _, err := Walk(t.Context(), s2, findArgs, func(r io.Reader) error { _, err := io.Copy(io.Discard, r); return err }); err != nil {
		t.Fatalf("SSH.stream failed after slot release: %v", err)
	}
}

func TestRecordReplayCanceled(t *testing.T) {
	dir := t.TempDir()
	s, err := NewSSH("cancel-host", 5*time.Second, 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(s.dir)
	recDir := filepath.Join(dir, "rec")
	rec, err := NewRecord(recDir, s, false)
	if err != nil {
		t.Fatal(err)
	}
	cctx, ccancel := context.WithCancel(t.Context())
	ccancel()
	if _, err := rec.Run(cctx, []string{"zfs", "version"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled record: %v", err)
	}
	rp, err := NewReplay(recDir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rp.Close()
	if _, err := rp.Run(t.Context(), []string{"zfs", "version"}); !errors.Is(err, context.Canceled) || errors.Is(err, ErrTransport) {
		t.Fatalf("replayed cancel: %v", err)
	}
}
