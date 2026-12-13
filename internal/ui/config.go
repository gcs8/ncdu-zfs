package ui

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

const configLimit = 16 << 10

// Only display preferences, never a host, a command, or permission to run one.
type preferences struct {
	Version  int      `json:"version"`
	Advanced bool     `json:"advanced"`
	Panels   []string `json:"panels"`
	Columns  struct {
		Datasets []string `json:"datasets"`
	} `json:"columns"`
	Units   string `json:"units"`
	Theme   string `json:"theme"`
	Live    bool   `json:"live"`
	Treemap bool   `json:"treemap,omitempty"`
	Refresh int    `json:"refresh_seconds"`
	ShowZDB bool   `json:"show_zdb"`
}

var panelIDs = []string{"waterfall", "topology", "timeline", "bands", "arc"}
var columnIDs = []string{"used", "refer", "snap", "comp", "type", "name"}
var themes = []string{"auto", "dark", "light", "mono"}

func defaults() preferences {
	p := preferences{Version: 1, Panels: slices.Clone(panelIDs), Units: "iec", Theme: "auto", Refresh: 5, ShowZDB: true}
	p.Columns.Datasets = slices.Clone(columnIDs)
	return p
}

func distinct(ids, allowed []string) bool {
	for i, id := range ids {
		if !slices.Contains(allowed, id) || slices.Contains(ids[:i], id) {
			return false
		}
	}
	return ids != nil
}

func (p preferences) valid() bool {
	return p.Version == 1 && distinct(p.Panels, panelIDs) &&
		distinct(p.Columns.Datasets, columnIDs) && slices.Contains(p.Columns.Datasets, "name") &&
		(p.Units == "iec" || p.Units == "si") && slices.Contains(themes, p.Theme) &&
		p.Refresh >= 1 && p.Refresh <= 60
}

// The schema has two objects and only scalar arrays. encoding/json alone
// silently accepts duplicate keys, null scalars and case-folded field names.
func decodeConfig(data []byte) (preferences, error) {
	var p preferences
	if err := json.Unmarshal(data, &p); err != nil || !p.valid() {
		return p, errors.New("invalid settings or unsupported config version")
	}

	// Check exact field names and duplicates, including the columns object.
	return p, configKeys(json.NewDecoder(bytes.NewReader(data)), []string{
		"version", "advanced", "panels", "columns", "units", "theme", "live", "refresh_seconds", "show_zdb", "treemap",
	})
}

func configKeys(d *json.Decoder, expected []string) error {
	if start, _ := d.Token(); start != json.Delim('{') {
		return errors.New("expected config object")
	}
	for d.More() {
		tok, _ := d.Token()
		key, _ := tok.(string)
		i := slices.Index(expected, key)
		if i < 0 {
			return errors.New("unknown or duplicate config key")
		}
		expected = slices.Delete(expected, i, i+1)
		if key == "columns" {
			if err := configKeys(d, []string{"datasets"}); err != nil {
				return err
			}
			continue
		}
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil || string(raw) == "null" {
			return errors.New("invalid config value")
		}
	}
	// Version 1 files predating the treemap omit this opt-in field.
	if len(expected) != 0 && !slices.Equal(expected, []string{"treemap"}) {
		return errors.New("missing config field")
	}
	_, err := d.Token()
	return err
}

func configRoot(create bool) (*os.Root, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(base) {
		return nil, errors.New("config home must be absolute")
	}
	dir := filepath.Join(base, "ncdu-zfs")
	if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() || st.Mode().Perm() != 0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errors.New("unsafe config directory (owner only, 0700 required)")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	if actual, err := root.Stat("."); err != nil || !os.SameFile(st, actual) {
		root.Close()
		return nil, errors.New("config directory changed")
	}
	return root, nil
}

func readConfig(root *os.Root) (preferences, error) {
	st, err := root.Lstat("config")
	if err != nil {
		return preferences{}, err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return preferences{}, errors.New("unsafe config (owner only, regular file, 0600 required)")
	}
	f, err := root.OpenFile("config", os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return preferences{}, err
	}
	defer f.Close()
	if actual, err := f.Stat(); err != nil || !os.SameFile(st, actual) {
		return preferences{}, errors.New("config changed")
	}
	data, err := io.ReadAll(io.LimitReader(f, configLimit+1))
	if err != nil {
		return preferences{}, err
	}
	if len(data) > configLimit {
		return preferences{}, errors.New("config exceeds 16 KiB")
	}
	return decodeConfig(data)
}

func loadConfig() (preferences, error) {
	root, err := configRoot(false)
	if err == nil {
		defer root.Close()
		var p preferences
		p, err = readConfig(root)
		if err == nil {
			return p, nil
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return defaults(), nil
	}
	p := defaults()
	p.ShowZDB = false
	return p, err
}

func (p preferences) save() error {
	if !p.valid() {
		return errors.New("invalid settings")
	}
	root, err := configRoot(true)
	if err != nil {
		return err
	}
	defer root.Close()
	if _, err := readConfig(root); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("will not overwrite config: %w", err)
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp := ".config-" + rand.Text()
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return root.Rename(tmp, "config")
}
