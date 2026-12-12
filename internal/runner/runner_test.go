package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Permanent storage-safety boundary. No ZFS installation needed.
func TestAllowlist(t *testing.T) {
	for _, cmd := range []string{
		"zfs destroy -nvp tank@a%b",
		"zfs destroy -vpn tank@x",
		"zfs diff tank@a",
		"zfs holds tank@x",
		"zpool iostat -v tank",
		"zdb -P -Lbbbs tank",
		"zdb -dd tank/fs",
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
		"zdb -bRX tank",
		"sudo -n zfs diff tank@x",
	} {
		if Check(strings.Fields(cmd)) == nil {
			t.Errorf("allowed %s", cmd)
		}
	}
	if check([]string{"sudo", "-n", "zdb", "-D", "tank"}, true) != nil ||
		check([]string{"sudo", "-n", "zfs", "get", "all"}, true) == nil {
		t.Fatal("sudo scope")
	}
	if got := remote([]string{"zfs", "get", "a'; echo x"}); got != `LC_ALL=C exec 'zfs' 'get' 'a'\''; echo x'` {
		t.Errorf("unsafe quoting: %q", got)
	}
}

func TestRecording(t *testing.T) {
	dir := t.TempDir()
	rec, err := NewRecord(dir, Local{}, false)
	if err != nil {
		t.Fatal(err)
	}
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
	replay, err := NewReplay(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := replay.Run(ctx, argv); err != nil ||
		got.Exit != 5 ||
		string(got.Stdout) != "C" ||
		string(got.Stderr) != "warning" {
		t.Fatalf("lost command result: %+v %v", got, err)
	}
	if _, err = replay.Run(ctx, []string{"zpool", "version"}); err == nil {
		t.Fatal("replay miss succeeded")
	}
}
