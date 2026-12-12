package zfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
)

const (
	poolList     = "zpool list -Hp -o name,size,allocated,free,checkpoint,expandsize,fragmentation,capacity,dedupratio,health,guid"
	poolGet      = "zpool get -Hp -o name,property,source,value all"
	datasetList  = "zfs list -H -o name -t filesystem,volume"
	datasetGet   = "zfs get -Hp -o name,property,source,value -t filesystem,volume all"
	snapList     = "zfs list -Hp -t snapshot" + snapOrder
	snapOrder    = " -s createtxg -o name,guid,createtxg,creation,used,referenced,written,logicalreferenced,compressratio,userrefs,clones,defer_destroy"
	bookmarkList = "zfs list -Hp -t bookmark -o name,guid,createtxg,creation"
)

type Collector struct{ Runner runner.Runner }

func (c Collector) run(ctx context.Context, a []string) (runner.Result, error) {
	r, err := c.Runner.Run(ctx, a)
	if err != nil {
		return r, fmt.Errorf("%q: %w", a, err)
	}
	if r.Exit != 0 {
		return r, fmt.Errorf("%q: exit %d: %q", a, r.Exit, bytes.TrimSpace(r.Stderr))
	}
	return r, nil
}

func collect[T any](ctx context.Context, c Collector, command string, parse func([]byte) (T, error), operands ...string) (T, error) {
	r, err := c.run(ctx, append(strings.Fields(command), operands...))
	if err != nil {
		var zero T
		return zero, err
	}
	value, err := parse(r.Stdout)
	if err != nil {
		return value, fmt.Errorf("parse %s: %w", command, err)
	}
	return value, nil
}

// Optional commands may be unsupported, but lost sessions and recording
// failures invalidate the collection.
func fatal(err error) bool {
	return errors.Is(err, runner.ErrRecord) || errors.Is(err, runner.ErrTransport)
}

func (c Collector) properties(ctx context.Context, cmd string, names map[string]bool, start propertyStart, target ...string) (map[string]model.Properties, error) {
	return collect(ctx, c, cmd, func(data []byte) (map[string]model.Properties, error) {
		return ParseProperties(data, names, start)
	}, target...)
}

// Dataset reads only the requested dataset and its immediate snapshots.
func (c Collector) Dataset(ctx context.Context, name string) (*model.Dataset, error) {
	if !runner.ValidDataset(name) {
		return nil, fmt.Errorf("invalid dataset %q", name)
	}
	props, err := c.properties(ctx, datasetGet, map[string]bool{name: true}, nil, name)
	if err != nil {
		return nil, err
	}
	p, ok := props[name]
	if !ok {
		return nil, fmt.Errorf("unknown dataset %q", name)
	}
	snaps, err := collect(ctx, c, "zfs list -Hp -t snapshot -d 1"+snapOrder, ParseSnapshots, name)
	if err != nil {
		return nil, err
	}
	d := &model.Dataset{Name: name, Type: p["type"].Value, Props: p}
	i := model.Inventory{Datasets: map[string]*model.Dataset{name: d}}
	i.Link(snaps, nil)
	return d, nil
}

func (c Collector) Collect(ctx context.Context) (*model.Inventory, error) {
	i := &model.Inventory{}
	version, err := c.run(ctx, []string{"zfs", "version"})
	if fatal(err) {
		return nil, err
	}
	if err == nil {
		i.Version = ParseVersion(version.Stdout)
	} else {
		i.Warnings = append(i.Warnings, err.Error())
	}
	i.Pools, err = collect(ctx, c, poolList, ParsePools)
	if err != nil {
		return nil, err
	}
	if len(i.Pools) == 0 {
		i.Datasets = make(map[string]*model.Dataset)
		return i, ctx.Err()
	}
	trees, err := collect(ctx, c, "zpool list -vp", func(data []byte) (map[string][]*model.Vdev, error) {
		return ParseVdevs(data, i.Pools)
	})
	if err != nil {
		return nil, err
	}
	poolNames := make(map[string]bool, len(i.Pools))
	for _, p := range i.Pools {
		poolNames[p.Name] = true
	}
	pools, err := c.properties(ctx, poolGet, poolNames, poolStart)
	if err != nil {
		return nil, err
	}
	for _, p := range i.Pools {
		p.Vdevs, p.Props = trees[p.Name], pools[p.Name]
	}
	names, err := collect(ctx, c, datasetList, parseNames)
	if err != nil {
		return nil, err
	}
	// Later commands may see newly imported pools or delegated subtrees.
	for name := range pools {
		poolNames[name] = true
	}
	for name := range names {
		pool, _, _ := strings.Cut(name, "/")
		poolNames[pool] = true
	}
	props, err := c.properties(ctx, datasetGet, names, datasetStart(poolNames))
	if err != nil {
		return nil, err
	}
	i.Datasets = make(map[string]*model.Dataset, len(props))
	for name, p := range props {
		i.Datasets[name] = &model.Dataset{Name: name, Type: p["type"].Value, Props: p}
	}
	snaps, err := collect(ctx, c, snapList, ParseSnapshots)
	if err != nil {
		return nil, err
	}
	marks, err := collect(ctx, c, bookmarkList, ParseBookmarks)
	if fatal(err) {
		return nil, err
	}
	if err != nil {
		i.Warnings = append(i.Warnings, err.Error())
		marks = nil
	}
	i.Link(snaps, marks)
	// Probe the inspected machine, not the client OS (SSH and replay).
	for _, command := range []string{"cat /proc/spl/kstat/zfs/arcstats", "sysctl -q kstat.zfs.misc.arcstats"} {
		r, err := c.run(ctx, strings.Fields(command))
		if fatal(err) {
			return nil, err
		}
		if err == nil {
			i.ARC = ParseARC(r.Stdout)
			if len(i.ARC) > 0 {
				i.ARCFreeBSD = strings.HasPrefix(command, "sysctl ")
				break
			}
		}
	}
	if len(i.ARC) == 0 {
		i.Warnings = append(i.Warnings, "ARC statistics unavailable")
	}
	return i, ctx.Err()
}

// DryRun takes short snapshot names. Never construct a mutating argv here.
func (c Collector) DryRun(ctx context.Context, dataset, first, last string) (int64, error) {
	target := dataset + "@" + first + "%" + last
	r, err := c.run(ctx, []string{"zfs", "destroy", "-nvp", target})
	if err != nil {
		return 0, err
	}
	n, err := ParseReclaim(bytes.Join([][]byte{r.Stdout, r.Stderr}, []byte("\n")))
	if err != nil {
		return 0, fmt.Errorf("dry run %q: %w", target, err)
	}
	return n, nil
}

// HoldTags returns only the tags for the requested snapshot. The third
// field is a platform-specific timestamp, not part of the tag.
func (c Collector) HoldTags(ctx context.Context, snapshot string) ([]string, error) {
	r, err := c.run(ctx, []string{"zfs", "holds", "-H", snapshot})
	if err != nil {
		return nil, err
	}
	var tags []string
	for line := range strings.Lines(string(r.Stdout)) {
		f := strings.SplitN(trimLine(line), "\t", 3)
		if len(f) == 3 && f[0] == snapshot && f[1] != "" {
			tags = append(tags, f[1])
		}
	}
	return tags, nil
}
