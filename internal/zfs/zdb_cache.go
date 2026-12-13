package zfs

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/model"
)

type Capture struct {
	Argv      []string                    `json:"argv"`
	Host      string                      `json:"host,omitempty"`
	Start     time.Time                   `json:"start"`
	End       time.Time                   `json:"end"`
	Duration  time.Duration               `json:"duration_ns"`
	Exit      int                         `json:"exit"`
	Ashift    int                         `json:"ashift"`
	MaxCopies int64                       `json:"max_copies,omitempty"`
	Classes   map[string]model.ClassSpace `json:"classes"`
	Stdout    []byte                      `json:"-"`
}

// Ancestors of the private cache (e.g. FreeBSD /home) may be symlinks.
// Check the application-owned directories and pin each before descending.
func cacheDir(guid string, create bool) (*os.Root, error) {
	if _, err := strconv.ParseUint(guid, 10, 64); err != nil {
		return nil, fmt.Errorf("invalid pool GUID %q", guid)
	}
	home, err := os.UserCacheDir()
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

func writeAtomic(dir *os.Root, name string, data []byte) error {
	tmp := name + "." + rand.Text() + ".tmp"
	f, err := dir.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer dir.Remove(tmp)
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return dir.Rename(tmp, name)
}

func (c *Capture) Save(guid string) error {
	dataOut := zdbOutput(c.Stdout)
	if len(dataOut) == 0 {
		return fmt.Errorf("no zdb output to cache")
	}
	dir, err := cacheDir(guid, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	// A unique pair, visible to readers only after the header rename.
	stem := c.End.UTC().Format("zdb-blocks-20060102T150405.000000000Z") + "-" + rand.Text()
	if err := writeAtomic(dir, stem+".txt", dataOut); err != nil {
		return err
	}
	if err := writeAtomic(dir, stem+".json", data); err != nil {
		dir.Remove(stem + ".txt")
		return err
	}
	return nil
}

func readPrivate(dir *os.Root, name string) ([]byte, error) { return readPrivateLimit(dir, name, 0) }
func readPrivateLimit(dir *os.Root, name string, limit int64) ([]byte, error) {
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

func LatestCapture(guid, host string) (*Capture, error) {
	dir, err := cacheDir(guid, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return nil, err
	}
	// ReadDir sorts by name. A torn header, including one from another
	// host, must not hide an older valid capture for this host.
	for i := len(entries) - 1; i >= 0; i-- {
		name := entries[i].Name()
		if !strings.HasPrefix(name, "zdb-blocks-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		data, err := readPrivate(dir, name)
		if err != nil {
			return nil, err
		}
		var c Capture
		if json.Unmarshal(data, &c) != nil || c.End.IsZero() || len(c.Argv) == 0 || c.Host != host || c.Exit != 0 {
			continue
		}
		c.Stdout, err = readPrivate(dir, strings.TrimSuffix(name, ".json")+".txt")
		return &c, err
	}
	return nil, nil
}
