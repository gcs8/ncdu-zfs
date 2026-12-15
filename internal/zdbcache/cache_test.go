package zdbcache

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

func TestNonRootCache(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires non-root")
	}
	xdg := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", xdg)
	t.Setenv("SUDO_USER", "root")
	t.Setenv("DOAS_USER", "root")
	if note := SudoNote(); note != "" {
		t.Errorf("unexpected note: %s", note)
	}
	dir, err := Dir("42", true)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if _, err := os.Stat(filepath.Join(xdg, "ncdu-zfs", "42")); err != nil {
		t.Fatal(err)
	}
}

func TestElevatedCache(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root")
	}
	root, err := user.LookupId("0")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	want := filepath.Join(root.HomeDir, ".cache")
	for _, key := range []string{"SUDO_USER", "DOAS_USER"} {
		t.Setenv("SUDO_USER", "")
		t.Setenv("DOAS_USER", "")
		t.Setenv(key, "caller")
		if got, err := cacheHome(); err != nil || got != want {
			t.Errorf("%s: cache home %q, want %q: %v", key, got, want, err)
		}
		if note := SudoNote(); !strings.Contains(note, filepath.Join(want, "ncdu-zfs")) || strings.Contains(note, "--sudo") != (key == "SUDO_USER") {
			t.Errorf("%s: unexpected note %q", key, note)
		}
	}
}
