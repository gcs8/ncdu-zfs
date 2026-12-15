// Package zdbcache pins private cache paths shared by collection and preflight.
package zdbcache

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

func underSudo() bool {
	return os.Geteuid() == 0 && (os.Getenv("SUDO_USER") != "" || os.Getenv("DOAS_USER") != "")
}

func cacheHome() (string, error) {
	if !underSudo() {
		return os.UserCacheDir()
	}
	// sudo and doas may preserve the caller's HOME or XDG_CACHE_HOME.
	// Use root's account, never the caller's environment, for the destination.
	root, err := user.LookupId("0")
	if err != nil {
		return "", err
	}
	home := filepath.Join(root.HomeDir, ".cache")
	if info, err := os.Lstat(home); err == nil {
		if !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0022 != 0 {
			return "", errors.New("unsafe root cache directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return home, nil
}

// SudoNote is for display only, after a successful save.
func SudoNote() string {
	if !underSudo() {
		return ""
	}
	dir, err := cacheHome()
	if err != nil {
		return ""
	}
	note := fmt.Sprintf("Saved in root's cache (%s).", filepath.Join(dir, "ncdu-zfs"))
	if os.Getenv("DOAS_USER") == "" {
		note += " Run ncdu-zfs --sudo from your own account to use your cache."
	}
	return note
}

// Ancestors of the private cache (e.g. FreeBSD /home) may be symlinks.
// Check the application-owned directories and pin each before descending.
func Dir(guid string, create bool) (*os.Root, error) {
	if _, err := strconv.ParseUint(guid, 10, 64); err != nil {
		return nil, fmt.Errorf("invalid pool GUID %q", guid)
	}
	home, err := cacheHome()
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(home) {
		return nil, fmt.Errorf("cache home must be absolute")
	}
	base := filepath.Join(home, "ncdu-zfs")
	if create {
		if err := os.MkdirAll(base, 0700); err != nil {
			return nil, err
		}
	}
	info, err := os.Lstat(base)
	if err != nil {
		return nil, err
	}
	root, err := privateDir(info, os.OpenRoot, base)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if create {
		if err := root.Mkdir(guid, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err = root.Lstat(guid)
	if err != nil {
		return nil, err
	}
	return privateDir(info, root.OpenRoot, guid)
}

func private(info os.FileInfo, mode os.FileMode) bool {
	return info.Mode().Perm() == mode && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

func privateDir(info os.FileInfo, open func(string) (*os.Root, error), name string) (*os.Root, error) {
	if !info.IsDir() || !private(info, 0700) {
		return nil, fmt.Errorf("unsafe cache directory %q", name)
	}
	root, err := open(name)
	if err != nil {
		return nil, err
	}
	actual, err := root.Stat(".")
	if err != nil || !os.SameFile(info, actual) {
		root.Close()
		return nil, fmt.Errorf("cache directory changed: %q", name)
	}
	return root, nil
}

func Read(dir *os.Root, name string, limit int64) ([]byte, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !private(info, 0600) {
		return nil, fmt.Errorf("unsafe cache file %q", name)
	}
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil, fmt.Errorf("cache file changed: %q", name)
	}
	if limit == 0 {
		return io.ReadAll(f)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("cache size limit exceeded")
	}
	return data, err
}
