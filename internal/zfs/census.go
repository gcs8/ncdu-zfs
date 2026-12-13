package zfs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zdbcache"
)

// The list belongs to the selected objset. Identify the preceding snapshot
// from the current graph, not the display sort or a guessed TXG delta.
type Edge struct {
	Previous, Origin      string
	Start, End            uint64 // End is zero at the live head
	priorGUID, originGUID string
}
type CensusPlan struct {
	scope   BlockScope
	config  EvidencePlan
	target  block.Target
	Edge    Edge
	read    runner.CensusRead
	Header  block.Header
	Counted time.Time
}
type CensusReport struct {
	Source string
	At     time.Time
	Lists  bool
	Data   *block.Census
}

func validGUID(s string) bool { n, err := strconv.ParseUint(s, 10, 64); return err == nil && n != 0 }

func (c Collector) edge(ctx context.Context, s BlockScope) (Edge, error) {
	ds, _, snap := strings.Cut(s.Name, "@")
	var e Edge
	origin, err := c.blockQuery(ctx, "zfs", "get", "-Hp", "-o", "value", "origin", ds)
	if err != nil {
		return e, err
	}
	if origin != "-" {
		if !strings.HasPrefix(origin, s.Pool+"/") && !strings.HasPrefix(origin, s.Pool+"@") {
			return e, errIdentity
		}
		parent, tag, ok := strings.Cut(origin, "@")
		if !ok || !runner.ValidDataset(parent) || tag == "" || strings.ContainsAny(tag, "@/\r\n\t") {
			return e, errIdentity
		}
		row, err := c.blockQuery(ctx, "zfs", "list", "-Hp", "-o", "name,guid,createtxg", origin)
		if err != nil {
			return e, err
		}
		f := strings.Split(row, "\t")
		if len(f) != 3 || f[0] != origin || !validGUID(f[1]) {
			return e, errIdentity
		}
		e.Origin = origin
		e.originGUID = f[1]
		e.Previous = origin
		e.priorGUID = f[1]
		e.Start, err = strconv.ParseUint(f[2], 10, 64)
		if err != nil || e.Start == 0 {
			return e, errIdentity
		}
	}
	raw, err := c.blockQuery(ctx, "zfs", "list", "-Hp", "-t", "snapshot", "-d", "1", "-s", "createtxg", "-o", "name,guid,createtxg", ds)
	if err != nil {
		return e, err
	}
	for line := range strings.Lines(raw) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(f) != 3 || !strings.HasPrefix(f[0], ds+"@") || !validGUID(f[1]) {
			return e, errIdentity
		}
		n, err := strconv.ParseUint(f[2], 10, 64)
		if err != nil || n <= e.Start {
			return e, errIdentity
		}
		if f[0] == s.Name {
			if f[1] != s.GUID {
				return e, errIdentity
			}
			e.End = n
			break
		}
		e.Start = n
		e.Previous = f[0]
		e.priorGUID = f[1]
	}
	if snap && e.End == 0 {
		return e, errIdentity
	}
	return e, nil
}

func (c Collector) PlanCensus(ctx context.Context, s BlockScope) (CensusPlan, error) {
	var p CensusPlan
	if s.Node != nil || s.Tree != nil || !validGUID(s.GUID) {
		return p, errIdentity
	}
	p.scope = s
	query := runner.Inspection{Pool: s.Pool, GUID: s.PoolGUID, Flag: "-C", Sudo: s.Sudo}
	var err error
	p.config, err = c.PlanEvidence(ctx, EvidencePlan{Host: s.Host, Build: s.Build, Query: query}, 0)
	if err != nil {
		return p, err
	}
	p.target, err = c.objset(ctx, s)
	if err != nil {
		return p, err
	}
	p.read, err = p.config.Query.CensusRead(ctx, c.Runner, p.target)
	if err != nil {
		return p, err
	}
	p.Edge, err = c.edge(ctx, s)
	return p, err
}

func (p CensusPlan) Command() []string { return p.read.Command() }

func (p CensusPlan) Detail(lists bool) (CensusPlan, error) {
	next, err := p.read.Detail(lists)
	if err != nil {
		return CensusPlan{}, err
	}
	p.read = next
	return p, nil
}

func (c Collector) checkCensus(ctx context.Context, p CensusPlan) error {
	if err := c.recheck(ctx, p.config); err != nil {
		return err
	}
	t, err := c.objset(ctx, p.scope)
	if err != nil || t != p.target {
		return errIdentity
	}
	edge, err := c.edge(ctx, p.scope)
	if err != nil || edge != p.Edge {
		return errIdentity
	}
	return ctx.Err()
}

func (c Collector) CountCensus(ctx context.Context, p CensusPlan) (CensusPlan, error) {
	if err := c.checkCensus(ctx, p); err != nil {
		return CensusPlan{}, err
	}
	read, h, err := p.read.Count(ctx)
	if err != nil {
		return CensusPlan{}, err
	}
	if err = c.checkCensus(ctx, p); err != nil {
		return CensusPlan{}, err
	}
	if p.Edge.End != 0 && p.Edge.End != h.Creation {
		return CensusPlan{}, errIdentity
	}
	p.read, p.Header, p.Counted = read, h, time.Now()
	return p, nil
}

func (c Collector) RunCensus(ctx context.Context, p CensusPlan) (*CensusReport, error) {
	if err := c.checkCensus(ctx, p); err != nil {
		return nil, err
	}
	data, err := p.read.Read(ctx)
	if err != nil {
		return nil, err
	}
	if err = c.checkCensus(ctx, p); err != nil {
		return nil, err
	}
	if data.Live != nil && p.Edge.Origin == "" {
		return nil, errIdentity
	}
	return &CensusReport{Source: p.file(data.Dead != nil), At: time.Now(), Lists: data.Dead != nil, Data: data}, nil
}

func (p CensusPlan) file(lists bool) string {
	key, _ := json.Marshal([]any{p.scope.Host, p.scope.PoolGUID, p.scope.GUID, p.target, p.config.Query.Cache,
		p.scope.Sudo, lists, p.Edge, p.Edge.priorGUID, p.Edge.originGUID})
	return fmt.Sprintf("census-v1-%x.json", sha256.Sum256(key))
}

func (p CensusPlan) Save(v *CensusReport) error {
	if v == nil || v.Source != p.file(v.Lists) || !v.Data.Valid(p.target, v.Lists) || v.At.IsZero() || v.At.After(time.Now()) {
		return errIdentity
	}
	if v.Data.Live != nil && p.Edge.Origin == "" || p.Edge.End != 0 && p.Edge.End != v.Data.Creation {
		return errIdentity
	}
	dir, err := zdbcache.Dir(p.scope.PoolGUID, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(data) > 64<<10 {
		return block.ErrLimit
	}
	return writeAtomic(dir, v.Source, data)
}
func (p CensusPlan) Cached(lists bool) (*CensusReport, error) {
	dir, err := zdbcache.Dir(p.scope.PoolGUID, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	key := p.file(lists)
	data, err := zdbcache.Read(dir, key, 64<<10)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var v CensusReport

	if json.Unmarshal(data, &v) != nil || v.Source != key || v.At.IsZero() || v.At.After(time.Now()) ||
		v.Lists != lists || !v.Data.Valid(p.target, v.Lists) || v.Data.Live != nil && p.Edge.Origin == "" ||
		p.Edge.End != 0 && p.Edge.End != v.Data.Creation {
		return nil, errIdentity
	}
	if p.Header.Creation != 0 && (v.Data.Creation != p.Header.Creation || v.Data.Objects != p.Header.Objects) {
		return nil, nil
	}
	return &v, nil
}
