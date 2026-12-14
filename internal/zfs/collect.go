package zfs

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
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
	maxTextRetries   = 8
	// Branch-and-bound top-10 snapshot wave size (up to 8 datasets per worker).
	snapWaveSize = 24

	poolList     = "zpool list -Hp -o name,size,allocated,free,checkpoint,expandsize,fragmentation,capacity,dedupratio,health,guid"
	poolCmd      = "zpool get -Hp -o name,property,source,value "
	targetCmd    = "zfs get -Hp -o name,property,source,value -d 0 "
	fullCmd      = "zfs get -Hp -o name,property,source,value -t filesystem,volume "
	datasetList  = "zfs list -H -o name -t filesystem,volume"
	datasetList2 = "zfs list -H -o name -t filesystem,volume -d 2"
	datasetGet   = fullCmd + "all"
	snapList     = "zfs list -Hp -t snapshot" + snapOrder
	snapOrder    = " -s createtxg -o name,guid,createtxg,creation,used,referenced,written,logicalreferenced,compressratio,userrefs,clones,defer_destroy"
	bookmarkList = "zfs list -Hp -t bookmark -o name,guid,createtxg,creation"

	// Preserve the exact pre-split lists as replay keys.
	reportProps = "type,used,usedbydataset,usedbysnapshots,usedbychildren,usedbyrefreservation,logicalused,logicalreferenced,compressratio,refcompressratio,reservation,quantastor:volname,quantastor:sharename,quantastor:name"
	uiProps     = reportProps + ",available,referenced,origin,quota,refquota,refreservation,guid,objsetid,special_small_blocks,recordsize,volblocksize,volsize,org.truenas:description,org.freenas:description,mountpoint,mounted"
)

type Collector struct {
	Runner      runner.Runner
	textRetries *int // scoped to one collection, spent serially in batch order
}

type replayRunner interface {
	Has([]string) bool
}

func replayBackend(r runner.Runner) replayRunner {
	for r != nil {
		if rp, ok := r.(replayRunner); ok {
			return rp
		}
		u, ok := r.(interface{ Unwrap() runner.Runner })
		if !ok {
			return nil
		}
		r = u.Unwrap()
	}
	return nil
}

// IsReplay reports whether r or any wrapped runner is a recording replay.
func IsReplay(r runner.Runner) bool { return replayBackend(r) != nil }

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

type propertyMap = map[string]model.Properties

func keyCommand(cmd string) string {
	return strings.Replace(cmd, "name,property,source,value", "name,property", 1) + "all"
}

func (c Collector) propertyKeys(ctx context.Context, cmd string, targets ...string) (map[string]string, error) {
	return collect(ctx, c, keyCommand(cmd), parsePropertyKeys, targets...)
}

func parsePropertyKeys(data []byte) (map[string]string, error) {
	byName := map[string][]string{}
	if err := rows(data, 2, func(f []string) error {
		if !validPropertyNameBytes([]byte(f[1])) || f[1] == "all" {
			return errAmbiguousProperties
		}
		byName[f[0]] = append(byName[f[0]], f[1])
		return nil
	}); err != nil {
		return nil, err
	}
	keys := make(map[string]string, len(byName))
	for name, list := range byName {
		keys[name] = strings.Join(list, ",")
	}
	return keys, nil
}

// OpenZFS 2.2 can parse a missing operand as a vdev instead of a pool.
// Neither usage diagnostic alone proves an export. Require a fresh list
// to confirm the missing operand before retrying just the surviving pools.
func (c Collector) poolGet(ctx context.Context, command string, operands []string, names map[string]bool) (runner.Result, error) {
	argv := strings.Fields(command)
	r, err := c.run(ctx, append(argv, operands...))
	if !canFallback(ctx, err) || len(r.Stdout) != 0 {
		return r, err
	}
	msg := trimLine(string(r.Stderr))
	if r.Exit == 1 && len(operands) == 1 && msg == "cannot open '"+operands[0]+"': no such pool" {
		delete(names, operands[0])
		return runner.Result{}, nil
	}
	if r.Exit != 2 {
		return r, err
	}
	diagnostic, _, _ := strings.Cut(msg, "\n\nusage:\n\tget ")
	vdevHeader := fmt.Sprintf("Expected a list of vdevs in %q, but got:", operands[0])
	if diagnostic != "missing pool name." && !strings.HasPrefix(diagnostic, vdevHeader+"\n") {
		return r, err
	}
	current, e := collect(ctx, c, "zpool list -H -o name", parseNames)
	if e != nil {
		return runner.Result{}, e
	}
	var keep []string
	var want strings.Builder
	if current[operands[0]] {
		want.WriteString(vdevHeader)
	} else {
		want.WriteString("missing pool name.")
	}
	for j, n := range operands {
		kind := "unknown"
		if current[n] {
			keep = append(keep, n)
			kind = "pool"
		}
		if j > 0 && current[operands[0]] {
			fmt.Fprintf(&want, "\n\t%s (%s)", n, kind)
		}
	}
	if len(keep) == len(operands) || diagnostic != want.String() {
		return r, err
	}
	maps.DeleteFunc(names, func(n string, _ bool) bool { return !current[n] })
	if len(keep) == 0 {
		return runner.Result{}, nil
	}
	return c.run(ctx, append(argv, keep...))
}

// OpenZFS 2.2 expands "all" using only the first pool's user keys. Probe
// each pool in the existing serial pool task, then request the union so
// different user keys don't multiply the native and text value reads.
func (c Collector) poolKeys(ctx context.Context, names map[string]bool) (map[string]string, error) {
	keys := make(map[string]string, len(names))
	user := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if !runner.ValidDataset(name) || strings.Contains(name, "/") {
			return nil, fmt.Errorf("invalid pool %q", name)
		}
		present := map[string]bool{name: true}
		r, err := c.poolGet(ctx, keyCommand(poolCmd), []string{name}, present)
		if err != nil {
			return nil, err
		}
		if !present[name] {
			continue
		}
		one, err := parsePropertyKeys(r.Stdout)
		if err != nil {
			return nil, err
		}
		if len(one) != 1 || one[name] == "" {
			return nil, fmt.Errorf("invalid property keys for pool %q", name)
		}
		var native []string
		for key := range strings.SplitSeq(one[name], ",") {
			if model.IsUserProperty(key) {
				user[key] = true
			} else {
				native = append(native, key)
			}
		}
		keys[name] = strings.Join(native, ",")
	}
	if len(user) > 0 {
		suffix := "," + strings.Join(slices.Sorted(maps.Keys(user)), ",")
		for name := range keys {
			keys[name] += suffix
		}
	}
	return keys, nil
}

func (c Collector) properties(ctx context.Context, cmd, list string, targets []string, global bool) (propertyMap, error) {
	names := make(map[string]bool, len(targets))
	for _, n := range targets {
		names[n] = true
	}
	keys := strings.Split(list, ",")
	text := textProperty(keys[0])
	operands := targets
	if global {
		operands, names = nil, nil // validate each block, intersect at join
	}
	var r runner.Result
	var err error
	if cmd == poolCmd && len(operands) > 0 {
		r, err = c.poolGet(ctx, cmd+list, operands, names)
	} else {
		r, err = c.run(ctx, append(strings.Fields(cmd+list), operands...))
	}
	if err != nil {
		if (cmd == targetCmd && !text) || global || !canFallback(ctx, err) || len(r.Stderr) == 0 {
			return nil, err
		}
		// Account for each diagnostic before accepting surviving operands.
		suffix := "': dataset does not exist"
		if cmd == poolCmd {
			suffix = "': no such pool"
		}
		for line := range strings.Lines(string(r.Stderr)) {
			n, ok := strings.CutPrefix(trimLine(line), "cannot open '")
			n, missing := strings.CutSuffix(n, suffix)
			if !ok || !missing || !names[n] {
				return nil, err
			}
			delete(names, n)
		}
	}
	props, err := ParseProperties(r.Stdout, names, keys)
	if err != nil {
		return nil, fmt.Errorf("parse %s%s: %w", cmd, list, err)
	}
	if text {
		// A successful read accounts for every operand. Mark vanished names
		// explicitly so a retry can distinguish them from untrusted text.
		for _, n := range targets {
			if _, present := props[n]; !present {
				props[n] = nil
			}
		}
	}
	return props, nil
}

// Retry only suspect text. Reserve both halves together so a bad left
// subtree cannot consume the right half's retry. Never retry numbers here.
func (c Collector) retryText(ctx context.Context, cmd, list string, names []string, labels propertyMap) error {
	if len(names) < 2 || *c.textRetries+2 > maxTextRetries {
		return ctx.Err()
	}
	*c.textRetries += 2
	mid := len(names) / 2
	for _, half := range [][]string{names[:mid], names[mid:]} {
		if err := ctx.Err(); err != nil {
			return err
		}
		p, err := c.properties(ctx, cmd, list, half, false)
		if errors.Is(err, errAmbiguousProperties) || canFallback(ctx, err) {
			err = c.retryText(ctx, cmd, list, half, labels)
		}
		if err != nil {
			return err
		}
		maps.Copy(labels, p)
	}
	return ctx.Err()
}

type propertyResult struct {
	props    propertyMap
	withheld map[string]bool
}

// Group identical schemas so every successful command has an exact row
// contract. Only validated, explicitly requested text can join the numbers.
func (c Collector) splitProperties(ctx context.Context, cmd string, names map[string]bool, keys map[string]string, fixed string) (propertyResult, error) {
	if c.textRetries == nil {
		c.textRetries = new(int)
	}
	groups := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		list := fixed
		if list == "" {
			list = keys[name]
		}
		if list == "" && cmd == poolCmd { // exported after zpool list
			continue
		}
		if list == "" || !runner.ValidDataset(name) {
			return propertyResult{}, fmt.Errorf("parse %sall: missing or invalid name %q", cmd, name)
		}
		groups[list] = append(groups[list], name)
	}
	var tasks []func(context.Context) error
	var parts []func() error
	out := propertyResult{make(propertyMap, len(names)), map[string]bool{}}
	for _, list := range slices.Sorted(maps.Keys(groups)) {
		var native, text []string
		for key := range strings.SplitSeq(list, ",") {
			if textProperty(key) {
				text = append(text, key)
			} else {
				native = append(native, key)
			}
		}
		if len(native) == 0 || cmd == poolCmd && native[0] != "size" || cmd != poolCmd && native[0] != "type" {
			return propertyResult{}, fmt.Errorf("parse %sall: invalid property list", cmd)
		}
		// The split already gives small inventories two parallel reads.
		for _, ch := range chunkOperands(groups[list], 1) {
			var numbers, labels propertyMap
			allPools := cmd == poolCmd && len(ch) == len(groups[list]) && len(groups) == 1
			tasks = append(tasks, func(ctx context.Context) (err error) {
				numbers, err = c.properties(ctx, cmd, strings.Join(native, ","), ch, allPools)
				return err
			})
			// Never pass a user-defined option or an oversized argv element.
			v := strings.Join(text, ",")
			var retry bool
			if v != "" && len(v) <= maxBatchArgBytes && !strings.HasPrefix(v, "-") && (cmd != fullCmd || *c.textRetries < maxTextRetries) {
				if cmd == fullCmd { // explicit-name fallback
					*c.textRetries++
				}
				tasks = append(tasks, func(ctx context.Context) (err error) {
					labels, err = c.properties(ctx, cmd, v, ch, allPools)
					retry = errors.Is(err, errAmbiguousProperties) || canFallback(ctx, err)
					if retry {
						return ctx.Err()
					}
					return err
				})
			}
			parts = append(parts, func() error {
				if retry {
					labels = propertyMap{}
					if err := c.retryText(ctx, cmd, v, ch, labels); err != nil {
						return err
					}
				}
				for _, n := range ch {
					p := numbers[n]
					if label, read := labels[n]; p == nil || read && label == nil {
						continue
					}
					if len(text) > 0 && labels[n] == nil {
						out.withheld[n] = true
					}
					if cmd == poolCmd {
						maps.DeleteFunc(labels[n], func(k string, v model.Property) bool { return model.IsUserProperty(k) && v.Source == "default" })
					}
					maps.Copy(p, labels[n])
					out.props[n] = p
				}
				return nil
			})
		}
	}
	// The pool reader already occupies one of the three base-task slots.
	if err := RunTasks(ctx, cmd == poolCmd || IsReplay(c.Runner), tasks); err != nil {
		return propertyResult{}, err
	}
	for _, join := range parts {
		if err := join(); err != nil {
			return propertyResult{}, err
		}
	}
	return out, nil
}

// Use the old command only when replaying a recording without a key query.
func (c Collector) allProperties(ctx context.Context, cmd string, names map[string]bool, targets ...string) (propertyResult, error) {
	rp := replayBackend(c.Runner)
	if rp != nil && rp.Has(append(strings.Fields(cmd+"all"), targets...)) {
		return collect(ctx, c, cmd+"all", func(data []byte) (propertyResult, error) {
			p, err := ParseProperties(data, names, nil)
			if err != nil {
				return propertyResult{}, errRecording
			}
			return propertyResult{props: p}, nil
		}, targets...)
	}
	var keys map[string]string
	var err error
	if cmd == poolCmd && len(names) > 1 && (rp == nil || !rp.Has(strings.Fields(keyCommand(cmd)))) {
		keys, err = c.poolKeys(ctx, names)
	} else {
		keys, err = c.propertyKeys(ctx, cmd, targets...)
	}
	if err != nil {
		return propertyResult{}, err
	}
	if cmd == fullCmd {
		cmd = targetCmd
	}
	return c.splitProperties(ctx, cmd, names, keys, "")
}

const TextWarning = "Ambiguous text properties withheld"

func (r propertyResult) warn(i *model.Inventory) {
	names := slices.Sorted(maps.Keys(r.withheld))
	if len(names) > 0 {
		i.Warnings = append(i.Warnings, fmt.Sprintf("%s (%d): %s", TextWarning, len(names), strings.Join(names[:min(3, len(names))], ", ")))
	}
}

// ErrorRank ranks concurrent task failures: genuine fatal (5) > non-fallback
// material (4) > fallback exitError (3) > ErrNotRecorded (2) > Canceled (1).
func ErrorRank(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, runner.ErrRecord):
		return 5
	case errors.Is(err, context.Canceled):
		return 1
	case errors.Is(err, runner.ErrTransport):
		return 5
	case errors.Is(err, runner.ErrNotRecorded):
		return 2
	case errors.Is(err, context.DeadlineExceeded):
		return 4
	}
	var exit *exitError
	if errors.As(err, &exit) {
		return 3
	}
	return 4
}

type rankedError struct {
	err  error
	rank int
	idx  int
}

func (e *rankedError) add(idx int, err error) bool {
	r := ErrorRank(err)
	if r > e.rank || r == e.rank && r > 0 && idx < e.idx {
		e.err, e.rank, e.idx = err, r, idx
	}
	return r >= 3
}

func (e *rankedError) result(ctx context.Context) error {
	if e.err != nil {
		return e.err
	}
	return ctx.Err()
}

// RunBounded executes tasks with at most maxConcurrency simultaneous workers.
// The first material error cancels sibling workers; all workers finish before
// return, and higher-ranked errors take priority with lowest-index ties.
func RunBounded(ctx context.Context, tasks []func(context.Context) error) error {
	if len(tasks) <= 1 {
		if len(tasks) == 1 {
			if err := ctx.Err(); err != nil {
				return err
			}
			return tasks[0](ctx)
		}
		return ctx.Err()
	}
	bctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	var best rankedError
	sem := make(chan struct{}, maxConcurrency)
	var wg sync.WaitGroup
	for i, task := range tasks {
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
		go func(idx int, fn func(context.Context) error) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := fn(bctx); err != nil {
				mu.Lock()
				stop := best.add(idx, err)
				mu.Unlock()
				if stop {
					cancel()
				}
			}
		}(i, task)
	}
	wg.Wait()
	return best.result(ctx)
}

// RunTasks executes tasks sequentially when sequential is true (replay),
// or via RunBounded otherwise, returning the highest-ranked error.
func RunTasks(ctx context.Context, sequential bool, tasks []func(context.Context) error) error {
	if !sequential {
		return RunBounded(ctx, tasks)
	}
	var best rankedError
	for i, task := range tasks {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := task(ctx); err != nil {
			if errors.Is(err, runner.ErrNotRecorded) && best.rank > 0 {
				// Later tasks were never started after an earlier task canceled the batch.
				break
			}
			best.add(i, err)
		}
	}
	return best.result(ctx)
}

func (c Collector) runTasks(ctx context.Context, tasks []func(context.Context) error) error {
	return RunTasks(ctx, IsReplay(c.Runner), tasks)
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

// ErrDatasetChanged means a lazy read no longer describes the selected inventory row.
var ErrDatasetChanged = errors.New("dataset changed")

// DatasetID identifies a dataset instance by its type, immutable GUID, and clone origin.
type DatasetID struct {
	Type, GUID, Origin string
}

func (c Collector) identityList(ctx context.Context, argv []string) (runner.Result, error) {
	r, err := c.run(ctx, argv)
	if canFallback(ctx, err) && bytes.HasSuffix(bytes.TrimSpace(r.Stderr), []byte(": dataset does not exist")) {
		return r, ErrDatasetChanged
	}
	return r, err
}

// DatasetIdentities reads the current type, GUID, and origin for one or more datasets.
func (c Collector) DatasetIdentities(ctx context.Context, names ...string) (map[string]DatasetID, error) {
	if len(names) == 0 {
		return map[string]DatasetID{}, nil
	}
	for _, name := range names {
		if !runner.ValidDataset(name) {
			return nil, fmt.Errorf("invalid dataset %q", name)
		}
	}
	ids := make(map[string]DatasetID, len(names))
	// A cached source may have more dependent clones than fit in one argv.
	for _, batch := range chunkOperands(names, 1) {
		r, err := c.identityList(ctx, append([]string{"zfs", "list", "-Hp", "-d", "0", "-o", "name,type,guid,origin"}, batch...))
		if err != nil {
			return nil, err
		}
		err = rows(r.Stdout, 4, func(f []string) error {
			ids[f[0]] = DatasetID{Type: f[1], GUID: f[2], Origin: f[3]}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("parse dataset identities: %w", err)
		}
	}
	return ids, nil
}

// DatasetProps returns verified properties and whether text was withheld.
func (c Collector) DatasetProps(ctx context.Context, name string) (model.Properties, bool, error) {
	if !runner.ValidDataset(name) {
		return nil, false, fmt.Errorf("invalid dataset %q", name)
	}
	r, err := c.allProperties(ctx, targetCmd, map[string]bool{name: true}, name)
	if err == nil && r.props[name] == nil {
		return nil, false, ErrDatasetChanged
	}
	return r.props[name], r.withheld[name], err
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

// CheckSnapshotIdentities rechecks a batch after the dataset post-check.
// An entire rename-and-restore can fit between the two dataset reads.
func (c Collector) CheckSnapshotIdentities(ctx context.Context, before map[string]DatasetID, listed map[*model.Dataset][]*model.Snapshot) error {
	if len(listed) == 0 {
		return nil
	}
	type snapshotSet struct {
		byName  map[string]*model.Snapshot
		maxTXG  int64
		matched bool
	}
	sets := make(map[string]*snapshotSet, len(listed))
	for ds, snaps := range listed {
		if !runner.ValidDataset(ds.Name) {
			return fmt.Errorf("invalid dataset %q", ds.Name)
		}
		set := &snapshotSet{byName: make(map[string]*model.Snapshot, len(snaps))}
		sets[ds.Name] = set
		for _, s := range snaps {
			if set.byName[s.Name] != nil || s.GUID == "" || s.GUID == "-" || s.CreateTXG == nil {
				return ErrDatasetChanged
			}
			set.byName[s.Name] = s
			set.maxTXG = max(set.maxTXG, *s.CreateTXG)
		}
	}
	names := slices.Sorted(maps.Keys(sets)) // stable argv for record/replay
	for _, batch := range chunkOperands(names, 1) {
		argv := append([]string{"zfs", "list", "-Hp", "-t", "snapshot", "-d", "1", "-o", "name,guid,createtxg"}, batch...)
		if useLegacy(c.Runner, argv) {
			continue // older recordings have no independent second listing
		}
		r, err := c.identityList(ctx, argv)
		if err != nil {
			return err
		}
		err = rows(r.Stdout, 3, func(f []string) error {
			ds, _, ok := strings.Cut(f[0], "@")
			set := sets[ds]
			txg, err := strconv.ParseInt(f[2], 10, 64)
			if !ok || set == nil || len(set.byName) == 0 || err != nil || f[1] == "" || f[1] == "-" {
				return ErrDatasetChanged
			}
			if s, listed := set.byName[f[0]]; listed {
				if s == nil || s.GUID != f[1] || *s.CreateTXG != txg {
					return ErrDatasetChanged
				}
				set.matched = true
			} else if txg <= set.maxTXG {
				return ErrDatasetChanged
			}
			set.byName[f[0]] = nil // reject duplicate rows
			return nil
		})
		if err != nil {
			return err
		}
		// Pruning is fine as long as one unique snapshot still ties each
		// nonempty listing to the dataset seen after the identity check.
		for _, name := range batch {
			if set := sets[name]; len(set.byName) != 0 && !set.matched {
				return ErrDatasetChanged
			}
		}
	}
	// Promotion can transfer snapshots intact, even during the recheck.
	// Read the dataset identities last so we see the change in origin.
	after, err := c.DatasetIdentities(ctx, names...)
	if errors.Is(err, runner.ErrNotRecorded) && IsReplay(c.Runner) {
		// Older ancestry recordings have only the two identity reads in
		// clone-to-origin order, not this extra read in sorted order.
		return nil
	}
	if err != nil {
		return err
	}
	for _, name := range names {
		id, ok := after[name]
		if !ok || id != before[name] {
			return ErrDatasetChanged
		}
	}
	return nil
}

// Dataset reads only the requested dataset and its immediate snapshots.
func (c Collector) Dataset(ctx context.Context, name string) (*model.Dataset, error) {
	if !runner.ValidDataset(name) {
		return nil, fmt.Errorf("invalid dataset %q", name)
	}
	var (
		props propertyResult
		snaps []*model.Snapshot
	)
	err := c.runTasks(ctx, []func(context.Context) error{
		func(ctx context.Context) (e error) {
			props, e = c.allProperties(ctx, fullCmd, map[string]bool{name: true}, name)
			return e
		},
		func(ctx context.Context) (e error) {
			snaps, e = collect(ctx, c, "zfs list -Hp -t snapshot -d 1"+snapOrder, ParseSnapshots, name)
			return e
		},
	})
	if err != nil {
		return nil, err
	}
	p, ok := props.props[name]
	if !ok {
		return nil, fmt.Errorf("unknown dataset %q", name)
	}
	d := &model.Dataset{Name: name, Type: p["type"].Value, Props: p, TextWithheld: props.withheld[name]}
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

func buildDatasets(r propertyResult, partial bool) map[string]*model.Dataset {
	ds := make(map[string]*model.Dataset, len(r.props))
	for name, p := range r.props {
		ds[name] = &model.Dataset{Name: name, Type: p["type"].Value, Props: p, PartialProps: partial, SnapsPending: partial, TextWithheld: r.withheld[name]}
	}
	return ds
}

func (c Collector) initInventory(ctx context.Context) (*model.Inventory, map[string]bool, error) {
	i := &model.Inventory{}
	var err error
	if i.Pools, err = collect(ctx, c, poolList, ParsePools); err != nil {
		return nil, nil, err
	}
	if len(i.Pools) == 0 {
		var verWarn string
		if i.Version, verWarn, err = c.collectVersion(ctx); err != nil {
			return nil, nil, err
		}
		appendWarnings(i, verWarn)
		i.Datasets = make(map[string]*model.Dataset)
		return i, nil, ctx.Err()
	}
	poolNames := make(map[string]bool, len(i.Pools))
	for _, p := range i.Pools {
		poolNames[p.Name] = true
	}
	return i, poolNames, nil
}

func (c Collector) baseTasks(i *model.Inventory, poolNames map[string]bool, needPoolProps bool, trees *map[string][]*model.Vdev, pools *propertyResult, verWarn, arcWarn *string) []func(context.Context) error {
	tasks := []func(context.Context) error{
		func(ctx context.Context) (e error) {
			*trees, e = collect(ctx, c, "zpool list -vp", func(data []byte) (map[string][]*model.Vdev, error) {
				return ParseVdevs(data, i.Pools)
			})
			return e
		},
		func(ctx context.Context) (e error) { i.Version, *verWarn, e = c.collectVersion(ctx); return e },
		func(ctx context.Context) (e error) { i.ARC, i.ARCFreeBSD, *arcWarn, e = c.collectARC(ctx); return e },
	}
	if needPoolProps {
		tasks = slices.Insert(tasks, 0, func(ctx context.Context) (e error) {
			*pools, e = c.allProperties(ctx, poolCmd, poolNames)
			return e
		})
	}
	return tasks
}

func attachPools(i *model.Inventory, trees map[string][]*model.Vdev, pools propertyResult) {
	if pools.props != nil {
		i.Pools = slices.DeleteFunc(i.Pools, func(p *model.Pool) bool { return pools.props[p.Name] == nil })
	}
	for _, p := range i.Pools {
		p.Vdevs = trees[p.Name]
		p.Props = pools.props[p.Name]
	}
	pools.warn(i)
}

func (c Collector) collectBase(ctx context.Context, scope string, needPoolProps bool) (*model.Inventory, map[string]bool, error) {
	i, poolNames, err := c.initInventory(ctx)
	if err != nil || len(i.Pools) == 0 {
		return i, nil, err
	}
	var (
		verWarn, arcWarn string
		trees            map[string][]*model.Vdev
		pools            propertyResult
		d2Names, names   map[string]bool
	)
	// Older targeted reports have no pool property commands.
	if rp := replayBackend(c.Runner); rp != nil && needPoolProps &&
		!rp.Has(strings.Fields(poolCmd+"all")) && !rp.Has(strings.Fields(keyCommand(poolCmd))) {
		needPoolProps = false
		for name := range poolNames {
			if rp.Has(append(strings.Fields(keyCommand(poolCmd)), name)) {
				needPoolProps = true
				break
			}
		}
	}
	tasks := c.baseTasks(i, poolNames, needPoolProps, &trees, &pools, &verWarn, &arcWarn)
	scopePool, _, _ := strings.Cut(scope, "/")
	if scope == "" || poolNames[scopePool] && runner.ValidDataset(scope) {
		tasks = append(tasks, func(ctx context.Context) error {
			var args []string
			if scope != "" {
				args = []string{scope}
			}
			var e error
			if d2Names, e = collect(ctx, c, datasetList2, parseNames, args...); e == nil || !canFallback(ctx, e) {
				return e
			}
			all, fe := collect(ctx, c, datasetList, parseNames)
			if fe != nil || scope == "" {
				names = all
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
			return nil
		})
	} else {
		names = map[string]bool{}
	}
	if err := c.runTasks(ctx, tasks); err != nil {
		return nil, nil, err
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
					return nil, nil, e
				}
				if scope != "" {
					names, e = collect(ctx, c, datasetList+" -r", parseNames, scope)
				} else {
					names, e = collect(ctx, c, datasetList, parseNames)
				}
				if e != nil {
					return nil, nil, e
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
	attachPools(i, trees, pools)
	appendWarnings(i, verWarn, arcWarn)
	return i, names, nil
}

func (c Collector) collectDatasetProps(ctx context.Context, names map[string]bool, list string) (propertyResult, error) {
	if rp := replayBackend(c.Runner); rp != nil {
		// v0.4 recorded either exact chunks or one global fallback. Validate
		// every block in the latter before retaining the original scope.
		cmd := targetCmd
		chunks := chunkOperands(slices.Sorted(maps.Keys(names)), maxConcurrency)
		if rp.Has(strings.Fields(fullCmd + list)) {
			cmd, chunks = fullCmd, [][]string{nil}
		}
		if len(chunks) > 0 && rp.Has(append(strings.Fields(cmd+list), chunks[0]...)) {
			out := propertyResult{props: propertyMap{}}
			for _, ch := range chunks {
				p, err := c.properties(ctx, cmd, list, ch, cmd == fullCmd)
				if errors.Is(err, errAmbiguousProperties) {
					return propertyResult{}, errRecording
				}
				if err != nil {
					return propertyResult{}, err
				}
				for n, props := range p {
					if names[n] {
						out.props[n] = props
					}
				}
			}
			return out, nil
		}
	}
	r, err := c.splitProperties(ctx, targetCmd, names, nil, list)
	if !canFallback(ctx, err) {
		return r, err
	}
	// A destroyed operand can fail a whole chunk. Re-list, intersect with the
	// original scope and retry only those operands. Never parse global text.
	current, e := collect(ctx, c, datasetList, parseNames)
	if e != nil {
		return propertyResult{}, e
	}
	maps.DeleteFunc(current, func(n string, _ bool) bool { return !names[n] })
	return c.splitProperties(ctx, fullCmd, current, nil, list)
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
		name, used, ok := bytes.Cut(trimBytes(raw), []byte("	"))
		if !ok || len(name) == 0 || bytes.IndexByte(used, '	') >= 0 {
			return nil, fmt.Errorf("line %d: expected 2 tab-separated columns", lineNo)
		}
		if at := bytes.IndexByte(name, '@'); at <= 0 || at == len(name)-1 {
			return nil, fmt.Errorf("line %d: invalid snapshot name", lineNo)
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
	var best model.Top[*model.Snapshot]
	var all []*model.Snapshot
	for pos := 0; pos < len(cands); {
		cutoff := int64(-1)
		if len(best) == 10 {
			cutoff = best[9].Bytes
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
				best = best.Add(snap, snap.Name, snap.Used)
			}
		}
	}
	return all, nil
}

// Collect reads the full inventory (all dataset properties, snapshots and bookmarks),
// also serving legacy --replay fixtures recorded before targeted collection.
func (c Collector) Collect(ctx context.Context) (*model.Inventory, error) {
	c.textRetries = new(int)
	i, poolNames, err := c.initInventory(ctx)
	if err != nil || len(i.Pools) == 0 {
		return i, err
	}
	var (
		verWarn, markWarn, arcWarn string
		trees                      map[string][]*model.Vdev
		pools                      propertyResult
		names                      map[string]bool
		snaps                      []*model.Snapshot
		marks                      []model.Bookmark
	)
	tasks := append([]func(context.Context) error{
		func(ctx context.Context) (e error) { snaps, e = collect(ctx, c, snapList, ParseSnapshots); return e },
		func(ctx context.Context) (e error) { names, e = collect(ctx, c, datasetList, parseNames); return e },
	}, c.baseTasks(i, poolNames, true, &trees, &pools, &verWarn, &arcWarn)...)
	tasks = append(tasks, func(ctx context.Context) error {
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
	})
	if err := c.runTasks(ctx, tasks); err != nil {
		return nil, err
	}
	attachPools(i, trees, pools)
	props, err := c.allProperties(ctx, fullCmd, names)
	if err != nil {
		return nil, err
	}
	props.warn(i)
	i.Datasets = buildDatasets(props, false)
	i.Link(snaps, marks)
	appendWarnings(i, verWarn, markWarn, arcWarn)
	return i, ctx.Err()
}

// CollectReport collects only the properties and top-10 candidate snapshots
// needed for report output, producing exact byte-identical report summaries.
// Bookmarks are omitted because no report view reads Dataset.Bookmarks; full
// Collect and legacy replays still populate them.
func (c Collector) CollectReport(ctx context.Context, scope string, includePoolProps bool) (*model.Inventory, error) {
	probe := strings.Fields(datasetList2)
	if scope != "" && runner.ValidDataset(scope) {
		probe = append(probe, scope)
	}
	if useLegacy(c.Runner, probe) {
		return c.Collect(ctx)
	}
	c.textRetries = new(int)
	i, names, err := c.collectBase(ctx, scope, includePoolProps)
	if err != nil || len(i.Pools) == 0 {
		return i, err
	}
	props, err := c.collectDatasetProps(ctx, names, reportProps)
	if err != nil {
		return nil, err
	}
	props.warn(i)
	i.Datasets = buildDatasets(props, false)
	snaps, err := c.collectTopSnapshots(ctx, i.Datasets, scope)
	if err != nil {
		return nil, err
	}
	i.Link(snaps, nil)
	return i, ctx.Err()
}

// CollectUI collects pools, ARC and the UI property subset for immediate
// interactive browsing; full properties and per-dataset snapshots load on demand.
// Bookmarks are omitted because no TUI view reads Dataset.Bookmarks; full
// Collect and legacy replays still populate them.
func (c Collector) CollectUI(ctx context.Context) (*model.Inventory, error) {
	if rp := replayBackend(c.Runner); rp != nil {
		if rp.Has(strings.Fields(datasetGet)) || !rp.Has(strings.Fields(datasetList2)) {
			return c.Collect(ctx)
		}
	}
	c.textRetries = new(int)
	i, names, err := c.collectBase(ctx, "", true)
	if err != nil || len(i.Pools) == 0 {
		return i, err
	}
	props, err := c.collectDatasetProps(ctx, names, uiProps)
	if err != nil {
		return nil, err
	}
	props.warn(i)
	i.Datasets = buildDatasets(props, true)
	i.Link(nil, nil)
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
