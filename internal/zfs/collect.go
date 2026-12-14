package zfs

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
)

const (
	// Cap concurrent remote commands per host at normal-polling level.
	maxConcurrency = runner.MaxConcurrency
	// Keep batched dataset argv lines well below Linux/FreeBSD ARG_MAX limits.
	maxBatchArgBytes = 16384
	// Branch-and-bound top-10 snapshot wave size (up to 8 datasets per worker).
	snapWaveSize = 24

	poolList     = "zpool list -Hp -o name,size,allocated,free,checkpoint,expandsize,fragmentation,capacity,dedupratio,health,guid"
	poolGet      = "zpool get -Hp -o name,property,source,value all"
	datasetList  = "zfs list -H -o name -t filesystem,volume"
	datasetList2 = "zfs list -H -o name -t filesystem,volume -d 2"
	datasetGet   = "zfs get -Hp -o name,property,source,value -t filesystem,volume all"
	snapList     = "zfs list -Hp -t snapshot" + snapOrder
	snapOrder    = " -s createtxg -o name,guid,createtxg,creation,used,referenced,written,logicalreferenced,compressratio,userrefs,clones,defer_destroy"
	bookmarkList = "zfs list -Hp -t bookmark -o name,guid,createtxg,creation"

	reportProps = "type,used,usedbydataset,usedbysnapshots,usedbychildren,usedbyrefreservation,logicalused,logicalreferenced,compressratio,refcompressratio,reservation,quantastor:volname,quantastor:sharename,quantastor:name"
	uiProps     = reportProps + ",available,referenced,origin,quota,refquota,refreservation,guid,objsetid,special_small_blocks,recordsize,volblocksize,volsize,org.truenas:description,org.freenas:description,mountpoint,mounted"
)

type Collector struct{ Runner runner.Runner }

type replayRunner interface {
	Replay() bool
	Has([]string) bool
}

type runnerUnwrapper interface {
	Unwrap() runner.Runner
}

func replayBackend(r runner.Runner) replayRunner {
	for r != nil {
		if rp, ok := r.(replayRunner); ok && rp.Replay() {
			return rp
		}
		u, ok := r.(runnerUnwrapper)
		if !ok {
			return nil
		}
		r = u.Unwrap()
	}
	return nil
}

func useLegacy(r runner.Runner, probe []string) bool {
	rp := replayBackend(r)
	return rp != nil && !rp.Has(probe)
}

type exitError struct {
	argv   []string
	exit   int
	stderr []byte
}

func (e *exitError) Error() string {
	return fmt.Sprintf("%q: exit %d: %q", e.argv, e.exit, bytes.TrimSpace(e.stderr))
}

func (c Collector) run(ctx context.Context, a []string) (runner.Result, error) {
	r, err := c.Runner.Run(ctx, a)
	if err != nil {
		return r, fmt.Errorf("%q: %w", a, err)
	}
	if r.Exit != 0 {
		return r, &exitError{argv: a, exit: r.Exit, stderr: r.Stderr}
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
	if errors.Is(err, runner.ErrRecord) {
		return true
	}
	return errors.Is(err, runner.ErrTransport) && !errors.Is(err, context.Canceled)
}

func canFallback(ctx context.Context, err error) bool {
	if ctx.Err() != nil || fatal(err) || errors.Is(err, runner.ErrNotRecorded) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var exit *exitError
	return errors.As(err, &exit)
}

func (c Collector) properties(ctx context.Context, cmd string, names map[string]bool, start propertyStart, target ...string) (map[string]model.Properties, error) {
	return collect(ctx, c, cmd, func(data []byte) (map[string]model.Properties, error) {
		return ParseProperties(data, names, start)
	}, target...)
}

type errorBucket struct {
	firstFatal    error // ErrRecord, non-canceled ErrTransport, ErrNotRecorded
	firstNoFall   error // other non-fallback material error (timeout, parse, etc.)
	firstOrdinary error // fallback-eligible exitError
	firstCancel   error // context.Canceled (including SSH-wrapped cancellation)
}

func (b *errorBucket) add(ctx context.Context, err error) (shouldCancel bool) {
	switch {
	case errors.Is(err, runner.ErrRecord):
		if b.firstFatal == nil {
			b.firstFatal = err
		}
		return true
	case errors.Is(err, context.Canceled):
		if b.firstCancel == nil {
			b.firstCancel = err
		}
		return false
	case errors.Is(err, runner.ErrTransport) || errors.Is(err, runner.ErrNotRecorded):
		if b.firstFatal == nil {
			b.firstFatal = err
		}
		return true
	case !canFallback(ctx, err):
		if b.firstNoFall == nil {
			b.firstNoFall = err
		}
		return true
	default:
		if b.firstOrdinary == nil {
			b.firstOrdinary = err
		}
		return true
	}
}

func (b *errorBucket) hasMaterial() bool {
	return b.firstFatal != nil || b.firstNoFall != nil || b.firstOrdinary != nil
}

func (b *errorBucket) result(ctx context.Context) error {
	if b.firstFatal != nil {
		return b.firstFatal
	}
	if b.firstNoFall != nil {
		return b.firstNoFall
	}
	if b.firstOrdinary != nil {
		return b.firstOrdinary
	}
	if b.firstCancel != nil {
		return b.firstCancel
	}
	return ctx.Err()
}

// runBounded executes tasks with at most maxConcurrency simultaneous workers.
// The first material error cancels sibling workers; all workers finish before
// return, and genuine fatal errors take priority over ordinary command exits.
func runBounded(ctx context.Context, tasks []func(context.Context) error) error {
	if len(tasks) <= 1 {
		if len(tasks) == 1 {
			return tasks[0](ctx)
		}
		return ctx.Err()
	}
	bctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	var errs errorBucket
	sem := make(chan struct{}, maxConcurrency)
	var wg sync.WaitGroup
	for _, task := range tasks {
		select {
		case <-bctx.Done():
			continue
		case sem <- struct{}{}:
		}
		if bctx.Err() != nil {
			<-sem
			continue
		}
		wg.Add(1)
		go func(fn func(context.Context) error) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := fn(bctx); err != nil {
				mu.Lock()
				stop := errs.add(ctx, err)
				mu.Unlock()
				if stop {
					cancel()
				}
			}
		}(task)
	}
	wg.Wait()
	return errs.result(ctx)
}

func (c Collector) runTasks(ctx context.Context, tasks []func(context.Context) error) error {
	if replayBackend(c.Runner) == nil {
		return runBounded(ctx, tasks)
	}
	var errs errorBucket
	for _, task := range tasks {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := task(ctx); err != nil {
			if errors.Is(err, runner.ErrNotRecorded) && (errs.hasMaterial() || errs.firstCancel != nil) {
				// Later chunks were never started after an earlier task canceled the batch.
				break
			}
			errs.add(ctx, err)
		}
	}
	return errs.result(ctx)
}

// chunkOperands distributes dataset operands round-robin across workers while
// keeping each command's quoted argument size under maxBatchArgBytes.
func chunkOperands(items []string, workers int) [][]string {
	if len(items) == 0 {
		return nil
	}
	totalBytes := 0
	for _, s := range items {
		totalBytes += len(runner.Quote(s)) + 1
	}
	effective := min(workers, max(1, (len(items)+7)/8))
	n := max(effective, (totalBytes+maxBatchArgBytes-1)/maxBatchArgBytes)
	chunks := make([][]string, n)
	sizes := make([]int, n)
	for i, s := range items {
		cost := len(runner.Quote(s)) + 1
		target := i % n
		if len(chunks[target]) > 0 && sizes[target]+cost > maxBatchArgBytes {
			target = -1
			for j := range chunks {
				if len(chunks[j]) == 0 || sizes[j]+cost <= maxBatchArgBytes {
					target = j
					break
				}
			}
			if target < 0 {
				chunks, sizes = append(chunks, nil), append(sizes, 0)
				target = len(chunks) - 1
			}
		}
		chunks[target] = append(chunks[target], s)
		sizes[target] += cost
	}
	return slices.DeleteFunc(chunks, func(c []string) bool { return len(c) == 0 })
}

func collectChunks[T any](ctx context.Context, c Collector, items []string, fn func(context.Context, []string) (T, error)) ([]T, error) {
	chunks := chunkOperands(items, maxConcurrency)
	parts := make([]T, len(chunks))
	tasks := make([]func(context.Context) error, len(chunks))
	for idx, ch := range chunks {
		tasks[idx] = func(ctx context.Context) error {
			v, err := fn(ctx, ch)
			if err != nil {
				return err
			}
			parts[idx] = v
			return nil
		}
	}
	return parts, c.runTasks(ctx, tasks)
}

// DatasetID identifies a dataset instance by its type and immutable GUID.
type DatasetID struct {
	Type, GUID string
}

// DatasetIdentities reads the current type and GUID for one or more datasets.
func (c Collector) DatasetIdentities(ctx context.Context, names ...string) (map[string]DatasetID, error) {
	if len(names) == 0 {
		return map[string]DatasetID{}, nil
	}
	for _, name := range names {
		if !runner.ValidDataset(name) {
			return nil, fmt.Errorf("invalid dataset %q", name)
		}
	}
	r, err := c.run(ctx, append([]string{"zfs", "list", "-Hp", "-d", "0", "-o", "name,type,guid"}, names...))
	if err != nil {
		return nil, err
	}
	ids := make(map[string]DatasetID, len(names))
	err = rows(r.Stdout, 3, func(f []string) error {
		ids[f[0]] = DatasetID{Type: f[1], GUID: f[2]}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("parse dataset identities: %w", err)
	}
	return ids, nil
}

// DatasetProps reads the complete property set for one dataset.
func (c Collector) DatasetProps(ctx context.Context, name string) (model.Properties, error) {
	if !runner.ValidDataset(name) {
		return nil, fmt.Errorf("invalid dataset %q", name)
	}
	props, err := c.properties(ctx, "zfs get -Hp -o name,property,source,value -d 0 all", map[string]bool{name: true}, nil, name)
	if err != nil {
		return nil, err
	}
	p, ok := props[name]
	if !ok {
		return nil, fmt.Errorf("unknown dataset %q", name)
	}
	return p, nil
}

// DatasetSnapshots reads the immediate snapshots for one dataset.
func (c Collector) DatasetSnapshots(ctx context.Context, name string) ([]*model.Snapshot, error) {
	if !runner.ValidDataset(name) {
		return nil, fmt.Errorf("invalid dataset %q", name)
	}
	snaps, err := collect(ctx, c, "zfs list -Hp -t snapshot -d 1"+snapOrder, ParseSnapshots, name)
	if err != nil {
		return nil, err
	}
	prefix := name + "@"
	for _, s := range snaps {
		if !strings.HasPrefix(s.Name, prefix) {
			return nil, fmt.Errorf("unexpected snapshot %q for dataset %q", s.Name, name)
		}
	}
	return snaps, nil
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

func (c Collector) collectVersion(ctx context.Context) (string, string, error) {
	version, err := c.run(ctx, []string{"zfs", "version"})
	if fatal(err) || errors.Is(err, context.Canceled) {
		return "", "", err
	}
	if err != nil {
		return "", err.Error(), nil
	}
	return ParseVersion(version.Stdout), "", nil
}

func (c Collector) collectARC(ctx context.Context) (map[string]int64, bool, string, error) {
	// Probe the inspected machine, not the client OS (SSH and replay).
	for _, command := range []string{"cat /proc/spl/kstat/zfs/arcstats", "sysctl -q kstat.zfs.misc.arcstats"} {
		r, err := c.run(ctx, strings.Fields(command))
		if fatal(err) || errors.Is(err, context.Canceled) {
			return nil, false, "", err
		}
		if err == nil {
			if arc := ParseARC(r.Stdout); len(arc) > 0 {
				return arc, strings.HasPrefix(command, "sysctl "), "", nil
			}
		}
	}
	return nil, false, "ARC statistics unavailable", nil
}

func appendWarnings(i *model.Inventory, warnings ...string) {
	for _, w := range warnings {
		if w != "" {
			i.Warnings = append(i.Warnings, w)
		}
	}
}

func buildDatasets(props map[string]model.Properties, partial bool) map[string]*model.Dataset {
	ds := make(map[string]*model.Dataset, len(props))
	for name, p := range props {
		ds[name] = &model.Dataset{Name: name, Type: p["type"].Value, Props: p, PartialProps: partial, SnapsPending: partial}
	}
	return ds
}

func (c Collector) collectBase(ctx context.Context, scope string, needPoolProps bool) (*model.Inventory, map[string]bool, map[string]bool, string, string, error) {
	i := &model.Inventory{}
	var verWarn, arcWarn string
	var err error
	if i.Pools, err = collect(ctx, c, poolList, ParsePools); err != nil {
		return nil, nil, nil, "", "", err
	}
	if len(i.Pools) == 0 {
		if i.Version, verWarn, err = c.collectVersion(ctx); err != nil {
			return nil, nil, nil, "", "", err
		}
		appendWarnings(i, verWarn)
		i.Datasets = make(map[string]*model.Dataset)
		return i, nil, nil, "", "", nil
	}
	poolNames := make(map[string]bool, len(i.Pools))
	for _, p := range i.Pools {
		poolNames[p.Name] = true
	}
	var (
		trees          map[string][]*model.Vdev
		pools          map[string]model.Properties
		d2Names, names map[string]bool
	)
	tasks := []func(context.Context) error{
		func(ctx context.Context) (e error) {
			trees, e = collect(ctx, c, "zpool list -vp", func(data []byte) (map[string][]*model.Vdev, error) {
				return ParseVdevs(data, i.Pools)
			})
			return e
		},
		func(ctx context.Context) (e error) { i.Version, verWarn, e = c.collectVersion(ctx); return e },
		func(ctx context.Context) (e error) { i.ARC, i.ARCFreeBSD, arcWarn, e = c.collectARC(ctx); return e },
	}
	if needPoolProps {
		tasks = append(tasks, func(ctx context.Context) (e error) {
			pools, e = c.properties(ctx, poolGet, poolNames, poolStart)
			return e
		})
	}
	scopePool, _, _ := strings.Cut(scope, "/")
	if scope == "" || poolNames[scopePool] && runner.ValidDataset(scope) {
		tasks = append(tasks, func(ctx context.Context) error {
			var e error
			if scope != "" {
				if d2Names, e = collect(ctx, c, datasetList2, parseNames, scope); e != nil {
					if !canFallback(ctx, e) {
						return e
					}
					all, fe := collect(ctx, c, datasetList, parseNames)
					if fe != nil {
						return fe
					}
					names = make(map[string]bool)
					prefix := scope + "/"
					for n := range all {
						if n == scope || strings.HasPrefix(n, prefix) {
							names[n] = true
						}
					}
					if scope != scopePool && len(names) > 0 && all[scopePool] {
						names[scopePool] = true
					}
				}
				return nil
			}
			if d2Names, e = collect(ctx, c, datasetList2, parseNames); e != nil {
				if !canFallback(ctx, e) {
					return e
				}
				names, e = collect(ctx, c, datasetList, parseNames)
				return e
			}
			return nil
		})
	} else {
		names = map[string]bool{}
	}
	if err := c.runTasks(ctx, tasks); err != nil {
		return nil, nil, nil, "", "", err
	}
	if names == nil {
		names = d2Names
		targetDepth := 2
		if scope != "" {
			targetDepth = strings.Count(scope, "/") + 2
		}
		var roots []string
		for name := range d2Names {
			if strings.Count(name, "/") == targetDepth {
				roots = append(roots, name)
			}
		}
		if len(roots) > 0 {
			slices.Sort(roots)
			parts, e := collectChunks(ctx, c, roots, func(ctx context.Context, ch []string) (map[string]bool, error) {
				return collect(ctx, c, datasetList+" -r", parseNames, ch...)
			})
			if e != nil {
				if !canFallback(ctx, e) {
					return nil, nil, nil, "", "", e
				}
				if scope != "" {
					names, e = collect(ctx, c, datasetList+" -r", parseNames, scope)
				} else {
					names, e = collect(ctx, c, datasetList, parseNames)
				}
				if e != nil {
					return nil, nil, nil, "", "", e
				}
			} else {
				for _, m := range parts {
					maps.Copy(names, m)
				}
			}
		}
		if scope != "" && scope != scopePool && len(names) > 0 {
			names[scopePool] = true
		}
	}
	for _, p := range i.Pools {
		p.Vdevs = trees[p.Name]
		if pools != nil {
			p.Props = pools[p.Name]
		}
	}
	for name := range pools {
		poolNames[name] = true
	}
	for name := range names {
		pool, _, _ := strings.Cut(name, "/")
		poolNames[pool] = true
	}
	return i, names, poolNames, verWarn, arcWarn, nil
}

func (c Collector) collectDatasetProps(ctx context.Context, names, poolNames map[string]bool, propList string) (map[string]model.Properties, error) {
	if len(names) == 0 {
		return map[string]model.Properties{}, nil
	}
	cmd := "zfs get -Hp -o name,property,source,value -d 0 " + propList
	parts, err := collectChunks(ctx, c, slices.Sorted(maps.Keys(names)), func(ctx context.Context, ch []string) (map[string]model.Properties, error) {
		set := make(map[string]bool, len(ch))
		for _, name := range ch {
			set[name] = true
		}
		return c.properties(ctx, cmd, set, nil, ch...)
	})
	if err != nil {
		if !canFallback(ctx, err) {
			return nil, err
		}
		return c.properties(ctx, "zfs get -Hp -o name,property,source,value -t filesystem,volume "+propList, names, datasetStart(poolNames))
	}
	props := make(map[string]model.Properties, len(names))
	for _, m := range parts {
		maps.Copy(props, m)
	}
	return props, nil
}

type uniqueSnapRow struct {
	model.Snapshot
	used int64
}

func parseSnapUnique(data []byte) ([]*model.Snapshot, error) {
	if len(data) == 0 {
		return nil, nil
	}
	n := min(bytes.Count(data, []byte("\n"))+1, len(data)/4)
	rows := make([]uniqueSnapRow, 0, n)
	snaps := make([]*model.Snapshot, 0, n)
	lineNo := 0
	for raw := range bytes.Lines(data) {
		lineNo++
		name, used, ok := bytes.Cut(trimBytes(raw), []byte("\t"))
		if !ok || len(name) == 0 || bytes.IndexByte(used, '\t') >= 0 {
			return snaps, fmt.Errorf("line %d: expected 2 tab-separated columns", lineNo)
		}
		if at := bytes.IndexByte(name, '@'); at <= 0 || at == len(name)-1 {
			return snaps, fmt.Errorf("line %d: invalid snapshot name", lineNo)
		}
		rows = append(rows, uniqueSnapRow{})
		r := &rows[len(rows)-1]
		r.Name = string(name)
		r.Used = model.NumberInto(&r.used, string(used))
		snaps = append(snaps, &r.Snapshot)
	}
	return snaps, nil
}

// collectTopSnapshots uses exact branch-and-bound on usedbysnapshots >= snap.used
// to find the top-10 snapshots by unique bytes without scanning low-snapshot subtrees.
func (c Collector) collectTopSnapshots(ctx context.Context, datasets map[string]*model.Dataset, scope string) ([]*model.Snapshot, error) {
	type cand struct {
		name string
		ubs  *int64
	}
	cands := make([]cand, 0, len(datasets))
	for name, d := range datasets {
		if scope != "" && name != scope && !strings.HasPrefix(name, scope+"/") {
			continue
		}
		cands = append(cands, cand{name, d.Props.Number("usedbysnapshots")})
	}
	// Unknown usedbysnapshots sort first (infinite upper bound) and are always probed.
	slices.SortFunc(cands, func(a, b cand) int {
		if a.ubs == nil && b.ubs == nil {
			return strings.Compare(a.name, b.name)
		}
		if a.ubs == nil {
			return -1
		}
		if b.ubs == nil {
			return 1
		}
		return cmp.Or(cmp.Compare(*b.ubs, *a.ubs), strings.Compare(a.name, b.name))
	})
	var best, all []*model.Snapshot
	snapVal := func(s *model.Snapshot) int64 {
		if s.Used != nil {
			return *s.Used
		}
		return -1
	}
	for pos := 0; pos < len(cands); {
		cutoff := int64(-1)
		if len(best) == 10 {
			cutoff = snapVal(best[9])
		}
		var wave []string
		for pos < len(cands) && len(wave) < snapWaveSize {
			if cands[pos].ubs != nil && *cands[pos].ubs < cutoff {
				pos = len(cands)
				break
			}
			wave = append(wave, cands[pos].name)
			pos++
		}
		if len(wave) == 0 {
			break
		}
		parts, err := collectChunks(ctx, c, wave, func(ctx context.Context, ch []string) ([]*model.Snapshot, error) {
			return collect(ctx, c, "zfs list -Hp -t snapshot -d 1 -o name,used", parseSnapUnique, ch...)
		})
		if err != nil {
			if !canFallback(ctx, err) {
				return nil, err
			}
			if scope != "" {
				return collect(ctx, c, "zfs list -Hp -t snapshot -r -o name,used", parseSnapUnique, scope)
			}
			return collect(ctx, c, "zfs list -Hp -t snapshot -o name,used", parseSnapUnique)
		}
		for _, s := range parts {
			all = append(all, s...)
			for _, snap := range s {
				val := snapVal(snap)
				at := len(best)
				for at > 0 {
					pv := snapVal(best[at-1])
					if pv > val || pv == val && best[at-1].Name <= snap.Name {
						break
					}
					at--
				}
				if at < 10 {
					best = slices.Insert(best[:min(len(best), 9)], at, snap)
				}
			}
		}
	}
	return all, nil
}

// collectLegacy runs the original 9-command set with bounded concurrency
// for legacy --replay fixtures recorded before targeted collection.
func (c Collector) collectLegacy(ctx context.Context) (*model.Inventory, error) {
	i := &model.Inventory{}
	var verWarn, markWarn, arcWarn string
	var err error
	if i.Pools, err = collect(ctx, c, poolList, ParsePools); err != nil {
		return nil, err
	}
	if len(i.Pools) == 0 {
		if i.Version, verWarn, err = c.collectVersion(ctx); err != nil {
			return nil, err
		}
		appendWarnings(i, verWarn)
		i.Datasets = make(map[string]*model.Dataset)
		return i, ctx.Err()
	}
	poolNames := make(map[string]bool, len(i.Pools))
	for _, p := range i.Pools {
		poolNames[p.Name] = true
	}
	var (
		trees      map[string][]*model.Vdev
		pools      map[string]model.Properties
		names      map[string]bool
		dsPropsRaw runner.Result
		snaps      []*model.Snapshot
		marks      []model.Bookmark
	)
	err = c.runTasks(ctx, []func(context.Context) error{
		func(ctx context.Context) (e error) { snaps, e = collect(ctx, c, snapList, ParseSnapshots); return e },
		func(ctx context.Context) (e error) { dsPropsRaw, e = c.run(ctx, strings.Fields(datasetGet)); return e },
		func(ctx context.Context) (e error) { names, e = collect(ctx, c, datasetList, parseNames); return e },
		func(ctx context.Context) (e error) {
			trees, e = collect(ctx, c, "zpool list -vp", func(d []byte) (map[string][]*model.Vdev, error) {
				return ParseVdevs(d, i.Pools)
			})
			return e
		},
		func(ctx context.Context) (e error) {
			pools, e = c.properties(ctx, poolGet, poolNames, poolStart)
			return e
		},
		func(ctx context.Context) error {
			m, e := collect(ctx, c, bookmarkList, ParseBookmarks)
			if fatal(e) || errors.Is(e, context.Canceled) {
				return e
			}
			if e != nil {
				markWarn = e.Error()
			} else {
				marks = m
			}
			return nil
		},
		func(ctx context.Context) (e error) { i.Version, verWarn, e = c.collectVersion(ctx); return e },
		func(ctx context.Context) (e error) { i.ARC, i.ARCFreeBSD, arcWarn, e = c.collectARC(ctx); return e },
	})
	if err != nil {
		return nil, err
	}
	for _, p := range i.Pools {
		p.Vdevs, p.Props = trees[p.Name], pools[p.Name]
	}
	for name := range pools {
		poolNames[name] = true
	}
	for name := range names {
		pool, _, _ := strings.Cut(name, "/")
		poolNames[pool] = true
	}
	props, err := ParseProperties(dsPropsRaw.Stdout, names, datasetStart(poolNames))
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", datasetGet, err)
	}
	i.Datasets = buildDatasets(props, false)
	i.Link(snaps, marks)
	appendWarnings(i, verWarn, markWarn, arcWarn)
	return i, ctx.Err()
}

// Collect reads the full inventory (all dataset properties, snapshots and bookmarks).
func (c Collector) Collect(ctx context.Context) (*model.Inventory, error) {
	if useLegacy(c.Runner, strings.Fields(datasetList2)) {
		return c.collectLegacy(ctx)
	}
	i, names, poolNames, verWarn, arcWarn, err := c.collectBase(ctx, "", true)
	if err != nil || len(i.Pools) == 0 {
		return i, err
	}
	props, err := c.collectDatasetProps(ctx, names, poolNames, "all")
	if err != nil {
		return nil, err
	}
	i.Datasets = buildDatasets(props, false)
	var snaps []*model.Snapshot
	if len(names) > 0 {
		parts, sErr := collectChunks(ctx, c, slices.Sorted(maps.Keys(names)), func(ctx context.Context, ch []string) ([]*model.Snapshot, error) {
			return collect(ctx, c, "zfs list -Hp -t snapshot -d 1"+snapOrder, ParseSnapshots, ch...)
		})
		if sErr != nil {
			if !canFallback(ctx, sErr) {
				return nil, sErr
			}
			snaps, sErr = collect(ctx, c, snapList, ParseSnapshots)
			if sErr != nil {
				return nil, sErr
			}
		} else {
			for _, s := range parts {
				snaps = append(snaps, s...)
			}
		}
	}
	var markWarn string
	marks, err := collect(ctx, c, bookmarkList, ParseBookmarks)
	if fatal(err) || errors.Is(err, context.Canceled) {
		return nil, err
	}
	if err != nil {
		markWarn = err.Error()
		marks = nil
	}
	i.Link(snaps, marks)
	appendWarnings(i, verWarn, markWarn, arcWarn)
	return i, ctx.Err()
}

// CollectReport collects only the properties and top-10 candidate snapshots
// needed for report output, producing exact byte-identical report summaries.
// Bookmarks are omitted because no report view reads Dataset.Bookmarks; full
// Collect and legacy replays still populate them.
func (c Collector) CollectReport(ctx context.Context, scope string) (*model.Inventory, error) {
	probe := strings.Fields(datasetList2)
	if scope != "" && runner.ValidDataset(scope) {
		probe = append(probe, scope)
	}
	if useLegacy(c.Runner, probe) {
		return c.collectLegacy(ctx)
	}
	i, names, poolNames, verWarn, arcWarn, err := c.collectBase(ctx, scope, false)
	if err != nil || len(i.Pools) == 0 {
		return i, err
	}
	props, err := c.collectDatasetProps(ctx, names, poolNames, reportProps)
	if err != nil {
		return nil, err
	}
	i.Datasets = buildDatasets(props, false)
	snaps, err := c.collectTopSnapshots(ctx, i.Datasets, scope)
	if err != nil {
		return nil, err
	}
	i.Link(snaps, nil)
	appendWarnings(i, verWarn, arcWarn)
	return i, ctx.Err()
}

// CollectUI collects pools, ARC and the UI property subset for immediate
// interactive browsing; full properties and per-dataset snapshots load on demand.
// Bookmarks are omitted because no TUI view reads Dataset.Bookmarks; full
// Collect and legacy replays still populate them.
func (c Collector) CollectUI(ctx context.Context) (*model.Inventory, error) {
	if rp := replayBackend(c.Runner); rp != nil {
		if rp.Has(strings.Fields(datasetGet)) || !rp.Has(strings.Fields(datasetList2)) {
			return c.collectLegacy(ctx)
		}
	}
	i, names, poolNames, verWarn, arcWarn, err := c.collectBase(ctx, "", true)
	if err != nil || len(i.Pools) == 0 {
		return i, err
	}
	props, err := c.collectDatasetProps(ctx, names, poolNames, uiProps)
	if err != nil {
		return nil, err
	}
	i.Datasets = buildDatasets(props, true)
	i.Link(nil, nil)
	appendWarnings(i, verWarn, arcWarn)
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
