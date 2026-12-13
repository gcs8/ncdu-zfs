package zfs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/scan"
	"github.com/gcs8/ncdu-zfs/internal/zdbcache"
)

type BlockScope struct {
	Pool, PoolGUID, Name, GUID, Host, Build string
	Volume, Sudo                            bool
	Tree                                    *scan.Tree
	Parents                                 []*scan.Node
	Node                                    *scan.Node
}

type BlockPlan struct {
	Scope    BlockScope
	Table    block.Table
	Eligible int
	Commands [][]string
	Boundary uint64
	config   EvidencePlan
	target   block.Target
	read     runner.ObjectRead
	classes  map[uint64]string
	topology map[string]string
	at       time.Time
	key      string
	deep     bool
}

type BlockReport struct {
	At                        time.Time
	Source                    string
	Summary                   *block.Summary
	Classes                   map[uint64]string
	Eligible, Selected, Other int
	Creation                  uint64
}

var errIdentity = errors.New("pool, objset or file changed; refresh inventory")

func (c Collector) blockQuery(ctx context.Context, argv ...string) (string, error) {
	res, err := runner.Poll(ctx, c.Runner, argv)
	if err != nil || res.Exit != 0 || len(res.Stderr) > 0 {
		return "", errIdentity
	}
	return strings.TrimSuffix(string(res.Stdout), "\n"), nil
}

func (c Collector) objset(ctx context.Context, s BlockScope) (block.Target, error) {
	name, _, snap := strings.Cut(s.Name, "@")
	if !runner.ValidDataset(name) || s.GUID == "" {
		return block.Target{}, errIdentity
	}
	data, err := c.blockQuery(ctx, "zfs", "list", "-Hp", "-o", "name,guid,objsetid,type", s.Name)
	if err != nil {
		return block.Target{}, err
	}
	v := strings.Split(data, "\t")
	kind := "filesystem"
	if s.Volume {
		kind = "volume"
	}
	if snap {
		kind = "snapshot"
	}
	if len(v) != 4 || v[0] != s.Name || v[1] != s.GUID || v[3] != kind {
		return block.Target{}, errIdentity
	}
	id, err := strconv.ParseUint(v[2], 10, 64)
	if err != nil || id == 0 {
		return block.Target{}, errIdentity
	}
	return block.Target{Name: s.Name, Objset: id, Zvol: s.Volume, Build: s.Build}, nil
}

func (c Collector) blockIdentity(ctx context.Context, s BlockScope) (block.Target, uint64, error) {
	t, err := c.objset(ctx, s)
	if err != nil {
		return t, 0, err
	}
	name, _, snap := strings.Cut(s.Name, "@")
	rows, err := c.blockQuery(ctx, "zfs", "list", "-Hp", "-t", "snapshot", "-d", "1", "-o", "name,createtxg", name)
	if err != nil {
		return t, 0, err
	}
	var newest uint64
	for row := range strings.Lines(rows) {
		n, val, ok := strings.Cut(strings.TrimSuffix(row, "\n"), "\t")
		if !ok || !strings.HasPrefix(n, name+"@") {
			continue
		}
		tx, err := strconv.ParseUint(val, 10, 64)
		if err != nil {
			return t, 0, errIdentity
		}
		newest = max(newest, tx)
	}
	if s.Tree != nil {
		p, err := scan.Prepare(ctx, c.Runner, name)
		if err != nil || p.GUID != s.GUID || p.Mount != s.Tree.Mount || p.OS != s.Tree.OS ||
			s.Tree.Dataset != name || s.Tree.GUID != s.GUID || snap || s.Volume {
			return t, 0, errIdentity
		}
		if err = p.CheckMount(ctx, c.Runner); err != nil {
			return t, 0, errIdentity
		}
	}
	return t, newest, nil
}

// Kernel class headings apply only to the top GUIDs at depth one, never
// child positions. Bind those GUIDs to immediate MOS config children.
func (c Collector) topClasses(ctx context.Context, pool string) (map[string]string, error) {
	raw, err := c.blockQuery(ctx, "zpool", "status", "-g", pool)
	if err != nil {
		return nil, err
	}
	result := map[string]string{}
	class := "normal"
	table, root := false, false
	for line := range strings.Lines(raw) {
		line = strings.TrimSuffix(line, "\n")
		if line == "config:" {
			table = true
			continue
		}
		if !table {
			continue
		}
		if strings.HasPrefix(line, "errors:") {
			break
		}
		if !strings.HasPrefix(line, "\t") {
			continue
		}
		text := strings.TrimSpace(line)
		switch text {
		case "special", "dedup", "logs", "cache", "spare", "spares":
			class = text
			if text == "logs" {
				class = "log"
			}
			continue
		}
		if !root {
			if strings.HasPrefix(text, "NAME ") {
				continue
			}
			if !strings.HasPrefix(text, pool+" ") {
				return nil, errIdentity
			}
			root = true
			continue
		}
		if class == "cache" || class == "spares" || class == "spare" {
			continue
		}
		if !strings.HasPrefix(line, "\t  ") {
			return nil, errIdentity
		}
		if strings.HasPrefix(line, "\t   ") {
			continue
		}
		f := strings.Fields(text)
		if len(f) < 2 {
			return nil, errIdentity
		}
		if _, err := strconv.ParseUint(f[0], 10, 64); err != nil || result[f[0]] != "" {
			return nil, errIdentity
		}
		result[f[0]] = class
	}
	if !root || len(result) == 0 {
		return nil, errIdentity
	}
	return result, nil
}

func (c Collector) PlanBlocks(ctx context.Context, s BlockScope) (BlockPlan, error) {
	var p BlockPlan
	p.Scope = s
	query := runner.Inspection{Pool: s.Pool, GUID: s.PoolGUID, Flag: "-C", Sudo: s.Sudo}
	config, err := c.PlanEvidence(ctx, EvidencePlan{Host: s.Host, Build: s.Build, Query: query}, 0)
	if err != nil {
		return p, err
	}
	p.config = config
	p.target, p.Boundary, err = c.blockIdentity(ctx, s)
	if err != nil {
		return p, err
	}
	var selectFiles runner.Selection
	var epoch time.Time
	if s.Tree != nil {
		selectFiles, p.Eligible, err = s.Tree.Objects(ctx, s.Parents, s.Node)
		if err != nil {
			return p, err
		}
		epoch = s.Tree.Completed
	}
	p.read, err = config.Query.ObjectRead(ctx, c.Runner, p.target, selectFiles)
	if err != nil {
		return p, err
	}
	p.topology, err = c.topClasses(ctx, s.Pool)
	if err != nil {
		return p, err
	}
	a, _ := config.Query.Argv()
	p.Commands = append([][]string{a}, p.read.Commands()...)
	key, _ := json.Marshal([]any{s.Host, s.Build, s.PoolGUID, s.GUID, p.target, p.Commands,
		p.Boundary, p.topology, epoch, selectFiles.Files, p.Eligible})
	p.key = fmt.Sprintf("blocks-v2-%x.json", sha256.Sum256(key))
	return p, nil
}

func (c Collector) checkBlocks(ctx context.Context, p BlockPlan) error {
	if err := c.recheck(ctx, p.config); err != nil {
		return err
	}
	t, txg, err := c.blockIdentity(ctx, p.Scope)
	if err != nil || t != p.target || txg != p.Boundary {
		return errIdentity
	}
	top, err := c.topClasses(ctx, p.Scope.Pool)
	if err != nil || !maps.Equal(top, p.topology) {
		return errIdentity
	}
	return ctx.Err()
}

func (c Collector) SizeBlocks(ctx context.Context, p BlockPlan) (BlockPlan, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := c.checkBlocks(ctx, p); err != nil {
		return p, err
	}
	cfg, _, err := c.RunEvidence(ctx, p.config)
	if err != nil {
		return p, err
	}
	p.classes = map[uint64]string{}
	for _, v := range cfg.Nodes {
		if v.Depth != 1 {
			continue
		}
		class := p.topology[v.GUID]
		if v.Removing || v.Kind == "indirect" || v.Kind == "hole" || class == "" {
			class = "unresolved"
		}
		p.classes[v.ID] = class
	}
	p.read, p.Table, err = p.read.Preflight(ctx)
	if err != nil {
		return p, err
	}
	if err = c.checkBlocks(ctx, p); err != nil {
		return p, err
	}
	if p.Eligible == 0 {
		p.Eligible = p.Table.Eligible
	}
	p.Commands = p.read.Commands()
	p.deep = true
	p.at = time.Now()
	return p, nil
}

func (c Collector) ReadBlocks(ctx context.Context, p BlockPlan) (*BlockReport, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if !p.deep || time.Since(p.at) > 5*time.Minute {
		return nil, errors.New("sizing expired; refresh the plan")
	}
	if err := c.checkBlocks(ctx, p); err != nil {
		return nil, err
	}
	summary, err := p.read.Read(ctx, p.Boundary)
	if err != nil {
		return nil, err
	}
	if err = c.checkBlocks(ctx, p); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return &BlockReport{At: time.Now(), Source: p.key, Summary: summary, Classes: p.classes,
		Eligible: p.Eligible, Selected: len(p.Table.Rows), Other: p.Table.Other, Creation: p.Table.Creation}, nil
}

func (p BlockPlan) SaveBlocks(report *BlockReport) error {
	if report.Source != p.key || report.Summary == nil {
		return errIdentity
	}
	dir, err := zdbcache.Dir(p.Scope.PoolGUID, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	b, err := json.Marshal(report)
	if err != nil {
		return err
	}
	if len(b) > 4<<20 {
		return block.ErrLimit
	}
	return writeAtomic(dir, p.key, b)
}

func (p BlockPlan) CachedBlocks() (*BlockReport, error) {
	dir, err := zdbcache.Dir(p.Scope.PoolGUID, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	raw, err := zdbcache.Read(dir, p.key, 4<<20)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var v BlockReport
	if json.Unmarshal(raw, &v) != nil || v.Source != p.key || v.Summary == nil || v.At.IsZero() || v.At.After(time.Now()) ||
		v.Selected <= 0 || v.Selected > v.Eligible || v.Selected > block.MaxObjects || v.Summary.Pointers > block.MaxPointers {
		return nil, errIdentity
	}
	return &v, nil
}
