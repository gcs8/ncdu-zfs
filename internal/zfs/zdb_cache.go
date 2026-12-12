package zfs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

type Capture struct {
	Argv     []string      `json:"argv"`
	Host     string        `json:"host,omitempty"`
	Start    time.Time     `json:"start"`
	End      time.Time     `json:"end"`
	Duration time.Duration `json:"duration_ns"`
	Exit     int           `json:"exit"`
	Ashift   int           `json:"ashift"`
	Stdout   []byte        `json:"-"`
}

// Pin every directory, including XDG_CACHE_HOME's parents. os.Root
// contains paths but permits symlinks within the root.
func cacheDir(guid string, create bool) (*os.File, error) {
	if _, err := strconv.ParseUint(guid, 10, 64); err != nil {
		return nil, fmt.Errorf("invalid pool GUID %q", guid)
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(base) {
		return nil, fmt.Errorf("cache path must be absolute")
	}
	parts := strings.Split(strings.TrimPrefix(filepath.Join(base, "ncdu-zfs", guid), "/"), "/")
	dir, err := os.Open("/")
	if err != nil {
		return nil, err
	}
	for i, part := range parts {
		parent := int(dir.Fd())
		if create {
			if err := unix.Mkdirat(parent, part, 0700); err != nil && err != unix.EEXIST {
				dir.Close()
				return nil, err
			}
		}
		fd, err := unix.Openat(parent, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		dir.Close()
		if err != nil {
			return nil, fmt.Errorf("open cache directory %q: %w", part, err)
		}
		dir = os.NewFile(uintptr(fd), part)
		if i >= len(parts)-2 && !private(dir, 0700) {
			dir.Close()
			return nil, fmt.Errorf("unsafe cache directory %q", part)
		}
	}
	return dir, nil
}

func private(f *os.File, mode uint32) bool {
	var st unix.Stat_t
	return unix.Fstat(int(f.Fd()), &st) == nil && st.Uid == uint32(os.Geteuid()) && uint32(st.Mode)&0777 == mode
}

func writeNew(dir int, name string, data []byte) error {
	fd, err := unix.Openat(dir, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), name)
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

func (c *Capture) Save(guid string) error {
	dir, err := cacheDir(guid, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	fd := int(dir.Fd())
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	stem := c.End.UTC().Format("zdb-blocks-20060102T150405.000000000Z")
	if err := writeNew(fd, stem+".txt", c.Stdout); err != nil {
		return err
	}
	// The header is the commit marker. Publish only after both files
	// have closed, without replacing another capture or a symlink.
	if err := writeNew(fd, stem+".tmp", data); err != nil {
		return err
	}
	defer unix.Unlinkat(fd, stem+".tmp", 0)
	return unix.Linkat(fd, stem+".tmp", fd, stem+".json", 0)
}

func readPrivate(dir int, name string) ([]byte, error) {
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !private(f, 0600) {
		return nil, fmt.Errorf("unsafe cache file %q", name)
	}
	return io.ReadAll(f)
}

func LatestCapture(guid, host string) (*Capture, error) {
	dir, err := cacheDir(guid, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	for _, name := range slices.Backward(names) {
		if !strings.HasPrefix(name, "zdb-blocks-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		data, err := readPrivate(int(dir.Fd()), name)
		if err != nil {
			return nil, err
		}
		var c Capture
		if err := json.Unmarshal(data, &c); err != nil {
			return nil, err
		}
		if c.End.IsZero() || len(c.Argv) == 0 {
			return nil, fmt.Errorf("incomplete cache header %q", name)
		}
		if c.Host != host || c.Exit != 0 {
			continue
		}
		c.Stdout, err = readPrivate(int(dir.Fd()), strings.TrimSuffix(name, ".json")+".txt")
		return &c, err
	}
	return nil, nil
}
