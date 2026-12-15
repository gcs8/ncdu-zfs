package zfs

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zdbcache"
)

// Join kernel class headings to MOS IDs by top GUID, never row position.
// If one active special lacks a creation TXG, no birth split is safe.
func blockTopology(nodes []DiskNode, classes map[string]string) block.Topology {
	t := block.Topology{Classes: map[uint64]string{}}
	unknown := false
	for _, v := range nodes {
		if v.Depth != 1 {
			continue
		}
		class := classes[v.GUID]
		if v.Removing || v.Kind == "indirect" || v.Kind == "hole" || class == "" {
			class = "unresolved"
		}
		t.Classes[v.ID] = class
		if class == "special" {
			if v.Created == 0 {
				unknown = true
			}
			if t.Created == 0 || v.Created < t.Created {
				t.Created = v.Created
			}
		}
	}
	if unknown {
		t.Created = 0
	}
	return t
}

type PlacementPlan struct {
	config  EvidencePlan
	classes map[string]string
}

func (p PlacementPlan) GUID() string { return p.config.Query.GUID }

func (p PlacementPlan) hasSpecial() bool {
	for _, class := range p.classes {
		if class == "special" {
			return true
		}
	}
	return false
}

func (p PlacementPlan) Command() []string { a, _ := p.config.Query.Argv(); return a }

func (c Collector) PlanPlacement(ctx context.Context, pool, host string, sudo bool) (PlacementPlan, error) {
	var p PlacementPlan
	if !runner.ValidDataset(pool) || strings.Contains(pool, "/") {
		return p, errIdentity
	}
	switch c.Runner.(type) {
	case *runner.Record, *runner.Replay:
		return p, runner.ErrEvidenceMode
	}
	guid, err := c.poolValue(ctx, pool, "guid")
	if err != nil {
		return p, err
	}
	if !validGUID(guid) {
		return p, errIdentity
	}
	p.classes, err = c.topClasses(ctx, pool)
	if err != nil {
		return p, err
	}
	p.config = EvidencePlan{Host: host, Query: runner.Inspection{Pool: pool, GUID: guid, Flag: "-C", Sudo: sudo}}
	// No device access or dataset listing on a pool without a special class.
	if !p.hasSpecial() {
		return p, nil
	}
	version, err := c.blockQuery(ctx, "zfs", "version")
	if err != nil {
		return p, err
	}
	p.config.Build = ParseVersion([]byte(version))
	p.config, err = c.PlanEvidence(ctx, p.config, 0)
	return p, err
}

type PlacementProgress struct{ done, total atomic.Int64 }

func (p *PlacementProgress) Status() string {
	return fmt.Sprintf("datasets %d/%d", p.done.Load(), p.total.Load())
}

type PlacementTotal struct {
	Bytes     *block.Split `json:"bytes"`
	Estimated bool         `json:"estimated"`
	Partial   bool         `json:"partial"`
}

func (t *PlacementTotal) include(s *block.Split, estimated bool) error {
	if s == nil {
		t.Partial = true
		return nil
	}
	if t.Bytes == nil {
		t.Bytes = new(block.Split)
	}
	t.Estimated = t.Estimated || estimated
	return t.Bytes.AddSample(*s, 1, 1)
}

type DatasetPlacement struct {
	Name string `json:"name"`
	PlacementTotal
	Types       []runner.PlacementGroup `json:"types"`
	Unavailable string                  `json:"unavailable,omitempty"`
}

type Placement struct {
	Pool       string        `json:"pool"`
	SpecialIDs []uint64      `json:"special_vdev_ids"`
	Created    uint64        `json:"special_create_txg"`
	StartedAt  time.Time     `json:"started_at"`
	FinishedAt time.Time     `json:"finished_at"`
	Duration   time.Duration `json:"duration_ns"`
	PlacementTotal
	Datasets []DatasetPlacement `json:"datasets"`
}

type placementTarget struct {
	block.Target
	guid string
}

func (c Collector) placementTargets(ctx context.Context, p PlacementPlan) ([]placementTarget, error) {
	pool := p.config.Query.Pool
	rows, err := c.blockQuery(ctx, "zfs", "list", "-Hp", "-r", "-t", "filesystem,volume", "-o", "name,guid,objsetid,type", pool)
	if err != nil {
		return nil, err
	}
	var targets []placementTarget
	seen := map[string]bool{}
	for row := range strings.Lines(rows) {
		f := strings.Split(strings.TrimSuffix(row, "\n"), "\t")
		if len(f) != 4 || seen[f[0]] || f[0] != pool && !strings.HasPrefix(f[0], pool+"/") || !validGUID(f[1]) || f[3] != "filesystem" && f[3] != "volume" {
			return nil, errIdentity
		}
		id, err := strconv.ParseUint(f[2], 10, 64)
		if err != nil || id == 0 {
			return nil, errIdentity
		}
		seen[f[0]] = true
		targets = append(targets, placementTarget{block.Target{Name: f[0], Objset: id, Zvol: f[3] == "volume", Build: p.config.Build}, f[1]})
	}
	if !seen[pool] {
		return nil, errIdentity
	}
	return targets, nil
}

func (c Collector) RunPlacement(ctx context.Context, p PlacementPlan, progress *PlacementProgress) (*Placement, error) {
	q := p.config.Query
	out := &Placement{Pool: q.Pool, StartedAt: time.Now(), SpecialIDs: []uint64{}, Datasets: []DatasetPlacement{}}
	if !validGUID(q.GUID) {
		return nil, errIdentity
	}
	if p.hasSpecial() {
		if err := c.measurePlacement(ctx, p, progress, out); err != nil {
			return nil, err
		}
	}
	out.Duration = time.Since(out.StartedAt)
	out.FinishedAt = out.StartedAt.Add(out.Duration)
	return out, ctx.Err()
}

func (c Collector) measurePlacement(ctx context.Context, p PlacementPlan, progress *PlacementProgress, out *Placement) error {
	before, err := c.topClasses(ctx, out.Pool)
	if err != nil || !maps.Equal(before, p.classes) {
		return errIdentity
	}
	cfg, _, err := c.RunEvidence(ctx, p.config)
	if err != nil {
		return err
	}
	// A kernel special missing from the MOS is not evidence of absence.
	for guid, class := range p.classes {
		if class == "special" && !slices.ContainsFunc(cfg.Nodes, func(n DiskNode) bool { return n.Depth == 1 && n.GUID == guid }) {
			return errIdentity
		}
	}
	top := blockTopology(cfg.Nodes, p.classes)
	out.Created = top.Created
	for _, n := range cfg.Nodes {
		if n.Depth == 1 && top.Classes[n.ID] == "special" {
			out.SpecialIDs = append(out.SpecialIDs, n.ID)
		}
	}
	if len(out.SpecialIDs) == 0 {
		return nil
	}
	targets, err := c.placementTargets(ctx, p)
	if err != nil {
		return err
	}
	progress.total.Store(int64(len(targets)))
	out.Datasets = make([]DatasetPlacement, len(targets))
	tasks := make([]func(context.Context) error, len(targets))
	for i, t := range targets {
		tasks[i] = func(ctx context.Context) error {
			d := &out.Datasets[i]
			d.Name = t.Name
			groups, err := p.config.Query.Placement(ctx, c.Runner, t.Target, top)
			if err != nil {
				if runner.PlacementFatal(ctx, err) {
					return err
				}
				*d = unavailableDataset(t.Name, runner.PlacementFailure(err))
			} else {
				d.Types = groups
				for _, g := range groups {
					if err := d.include(g.Bytes, g.Estimated); err != nil {
						return err
					}
				}
			}
			progress.done.Add(1)
			return nil
		}
	}
	if err := RunBounded(ctx, tasks); err != nil {
		return err
	}
	// Rebind dataset GUIDs and objsets, kernel membership and the pool cache
	// before accepting a multi-command observation. Never follow a replacement.
	after, err := c.placementTargets(ctx, p)
	if err != nil {
		return err
	}
	live := make(map[string]placementTarget, len(after))
	for _, t := range after {
		live[t.Name] = t
	}
	for i, t := range targets {
		if live[t.Name] != t {
			out.Datasets[i] = unavailableDataset(t.Name, "dataset changed or disappeared")
		}
		delete(live, t.Name)
	}
	for name := range live {
		out.Datasets = append(out.Datasets, unavailableDataset(name, "dataset appeared during inspection"))
	}
	classes, err := c.topClasses(ctx, out.Pool)
	if err != nil || !maps.Equal(classes, p.classes) {
		return errIdentity
	}
	if err := c.recheck(ctx, p.config); err != nil {
		return err
	}
	for _, d := range out.Datasets {
		if err := out.include(d.Bytes, d.Estimated); err != nil {
			return err
		}
		out.Partial = out.Partial || d.Partial
	}
	SortPlacement(out.Datasets)
	return ctx.Err()
}

// SortPlacement puts unavailable measurements last and breaks ties by name.
func SortPlacement(datasets []DatasetPlacement) {
	slices.SortFunc(datasets, func(a, b DatasetPlacement) int {
		normal := func(d DatasetPlacement) int64 {
			if d.Bytes == nil {
				return -1
			}
			return d.Bytes.Normal
		}
		return cmp.Or(cmp.Compare(normal(b), normal(a)), cmp.Compare(a.Name, b.Name))
	})
}

func unavailableDataset(name, reason string) DatasetPlacement {
	return DatasetPlacement{Name: name, Unavailable: reason, PlacementTotal: PlacementTotal{Partial: true}}
}

func (p PlacementPlan) file(partial bool) string {
	data, _ := json.Marshal([]any{p.config.Host, p.config.Build, p.Command(), p.classes})
	return fmt.Sprintf("placement-v2-%x-partial-%t.json", sha256.Sum256(data), partial)
}

const placementCacheLimit = 16 << 20

func (p PlacementPlan) Save(v *Placement) error {
	if len(v.SpecialIDs) == 0 {
		return errEvidence
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(data) > placementCacheLimit {
		return block.ErrLimit
	}
	dir, err := zdbcache.Dir(p.GUID(), true)
	if err != nil {
		return err
	}
	defer dir.Close()
	return writeAtomic(dir, p.file(v.Partial), data)
}

func (p PlacementPlan) Cached() (*Placement, error) {
	dir, err := zdbcache.Dir(p.GUID(), false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	// Keep the last complete run even if a newer partial is displayed.
	var latest *Placement
	for _, partial := range []bool{false, true} {
		v, err := p.read(dir, partial)
		if err != nil {
			return nil, err
		}
		if v != nil && (latest == nil || v.FinishedAt.After(latest.FinishedAt)) {
			latest = v
		}
	}
	return latest, nil
}

func (p PlacementPlan) read(dir *os.Root, partial bool) (*Placement, error) {
	data, err := zdbcache.Read(dir, p.file(partial), placementCacheLimit)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v, err := parsePlacement(data, p.config.Query.Pool, partial)
	// A live cache must not be future-dated. A replay has its own clock.
	if err == nil && v.FinishedAt.After(time.Now()) {
		return nil, errEvidence
	}
	return v, err
}

func ReplayPlacement(r *runner.Replay, pool, guid string) (*Placement, error) {
	data, err := r.PlacementCache(guid, placementCacheLimit)
	if err != nil {
		return nil, err
	}
	return parsePlacement(data, pool, false)
}

func parsePlacement(data []byte, pool string, partial bool) (*Placement, error) {
	var v Placement
	if json.Unmarshal(data, &v) != nil || v.Pool != pool || v.Partial != partial ||
		len(v.SpecialIDs) == 0 || !partial && v.Bytes == nil || len(v.Datasets) == 0 || v.StartedAt.IsZero() ||
		v.Duration <= 0 || v.FinishedAt.Sub(v.StartedAt) != v.Duration ||
		slices.ContainsFunc(v.Datasets, func(d DatasetPlacement) bool { return d.Partial }) != partial {
		return nil, errEvidence
	}
	canonical, err := json.Marshal(v)
	if err != nil || !bytes.Equal(canonical, data) {
		return nil, errEvidence
	}
	return &v, nil
}
