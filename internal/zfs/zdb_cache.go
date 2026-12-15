package zfs

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zdbcache"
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

const blocksPrefix = "zdb-v2-blocks-"

func (c *Capture) Save(guid string) error {
	if c.Exit != 0 {
		return errors.New("cannot cache failed zdb command")
	}
	dataOut, err := runner.BlockLines(c.Stdout)
	if err != nil {
		return err
	}
	if _, err := parseBlocks(dataOut); err != nil {
		return err
	}
	dir, err := zdbcache.Dir(guid, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	// Keep start/end for older readers alongside the report field names.
	data, err := json.Marshal(struct {
		*Capture
		StartedAt  time.Time `json:"started_at,omitzero"`
		FinishedAt time.Time `json:"finished_at"`
	}{c, c.Start, c.End})
	if err != nil {
		return err
	}
	// A unique pair, visible to readers only after the header rename.
	stem := blocksPrefix + c.End.UTC().Format("20060102T150405.000000000Z") + "-" + rand.Text()
	if err := writeAtomic(dir, stem+".blocks", dataOut); err != nil {
		return err
	}
	if err := writeAtomic(dir, stem+".json", data); err != nil {
		dir.Remove(stem + ".blocks")
		return err
	}
	return nil
}

func readPrivate(dir *os.Root, name string) ([]byte, error) { return zdbcache.Read(dir, name, 4<<20) }
func LatestCapture(guid, host string) (*Capture, error) {
	dir, err := zdbcache.Dir(guid, false)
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
		if !strings.HasPrefix(name, blocksPrefix) || !strings.HasSuffix(name, ".json") {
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
		c.Stdout, err = readPrivate(dir, strings.TrimSuffix(name, ".json")+".blocks")
		return &c, err
	}
	return nil, nil
}
