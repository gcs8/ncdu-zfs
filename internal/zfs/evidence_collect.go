package zfs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/block"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/sharing"
	"github.com/gcs8/ncdu-zfs/internal/zdbcache"
)

// PlanEvidence is also the revalidation path. A changed ordinal is a
// different plan, never permission to silently follow a replacement disk.
type EvidencePlan struct {
	Query runner.Inspection
	runner.Membership
	Host, Build           string
	DedupRatio, TableSize string
	Dataset, DatasetGUID  string
	Volume                bool
}

func (c Collector) PlanEvidence(ctx context.Context, p EvidencePlan, ordinal int) (EvidencePlan, error) {
	q := &p.Query
	if !q.MatchesSource(p.Host, p.Build) {
		return p, errors.New("inspection source changed")
	}
	switch c.Runner.(type) {
	case *runner.Record, *runner.Replay:
		return p, runner.ErrEvidenceMode
	}
	// Command history uses the kernel, not a device cache. Bind the same
	// live pool and build even when cachefile=none or the cache is private.
	if q.Flag == block.CommandHistory {
		if runner.Check([]string{"zpool", "history", q.Pool}) != nil {
			return p, errIdentity
		}
		guid, err := c.poolValue(ctx, q.Pool, "guid")
		if err != nil || guid != q.GUID {
			return p, errIdentity
		}
		err = c.bindLog(ctx, &p)
		return p, err
	}
	logRead := q.Logs() || q.Flag == "-i" || q.Flag == "-h" || q.Flag == "-ii"
	if !q.Logs() && q.Flag == "-ii" {
		return p, errLogHeader
	}
	cache, err := c.poolCache(ctx, q.Pool, q.Sudo)
	// Only the fixed sudo hint is safe to surface on intent/history panels.
	if logRead && (err != nil || cache.Unavailable != "" && cache.Unavailable != sudoCacheHint) {
		return p, errors.New("pool identity or cache unavailable; device discovery disabled")
	}
	if err != nil {
		return p, err
	}
	if cache.Unavailable != "" {
		return p, errors.New(cache.Unavailable)
	}
	if cache.GUID != q.GUID {
		return p, errors.New("pool GUID changed; refresh inventory")
	}
	q.Cache = cache.Path
	if logRead {
		err = c.bindLog(ctx, &p)
		return p, err
	}
	if q.Sharing() {
		version, err := c.run(ctx, []string{"zfs", "version"})
		if err != nil {
			return p, err
		}
		if ParseVersion(version.Stdout) != p.Build {
			return p, errors.New("ZFS version changed; refresh inventory")
		}
	} else if q.Flag == "-D" || q.Flag == "-T" || q.Flag == "-TT" {
		*q, err = q.PlanSharing(p.Build, p.DedupRatio, p.TableSize)
		if err != nil {
			return p, err
		}
	}
	if q.Flag == "-l" || q.Flag == "-lu" {
		p.Membership, err = runner.Members(ctx, c.Runner, q.Pool)
		if err != nil {
			return p, err
		}
		if ordinal < 0 || ordinal >= len(p.Leaves) {
			return p, errors.New("leaf no longer present")
		}
		q.Leaf = p.Leaves[ordinal]
	}
	// This also runs after a read. Ticket expiry gates admission, not results.
	_, err = q.Argv()
	return p, err
}

var errLogHeader = errors.New("read a live intent header first (z, then r if cached)")

func (c Collector) bindLog(ctx context.Context, p *EvidencePlan) error {
	q := &p.Query
	version, err := c.blockQuery(ctx, "zfs", "version")
	if err != nil || ParseVersion([]byte(version)) != p.Build {
		return errors.New("ZFS version changed or unavailable; refresh inventory")
	}
	var target block.Target
	if !q.History() {
		target, err = c.objset(ctx, BlockScope{Name: p.Dataset, GUID: p.DatasetGUID, Volume: p.Volume, Build: p.Build})
		if err != nil {
			return errIdentity
		}
	} else if p.Dataset != "" || p.DatasetGUID != "" || p.Volume {
		return errIdentity
	}
	if !q.Logs() {
		*q, err = q.PlanLog(ctx, c.Runner, p.Host, p.Build, p.DatasetGUID, target)
		return err
	}
	if t, guid := q.LogTarget(); t != target || guid != p.DatasetGUID {
		return errIdentity
	}
	return q.CheckLogBinding(c.Runner)
}

func (c Collector) PlanIntentCounts(ctx context.Context, p EvidencePlan, e *Evidence) (EvidencePlan, error) {
	if e == nil || !e.logDetail.FollowsLog(p.Query) {
		return EvidencePlan{}, errLogHeader
	}
	p.Query = e.logDetail
	if err := c.recheck(ctx, p); err != nil {
		return EvidencePlan{}, err
	}
	if err := p.Query.CheckIntentCounts(); err != nil {
		return EvidencePlan{}, err
	}
	return p, nil
}

func (c Collector) recheck(ctx context.Context, p EvidencePlan) error {
	ordinal := 0
	if p.Query.Leaf.Path != "" {
		ordinal = slices.Index(p.Leaves, p.Query.Leaf)
	}
	actual, err := c.PlanEvidence(ctx, p, ordinal)
	if err != nil {
		return err
	}
	if actual.Query != p.Query || !slices.Equal(actual.Leaves, p.Leaves) {
		return errors.New("pool cache or membership changed; refresh")
	}
	return nil
}

// PlanRebuild starts from the summary the operator actually selected.
// Reopening the owner-only cache also catches failed saves and replacements.
func (c Collector) PlanRebuild(ctx context.Context, p EvidencePlan, at time.Time, index int) (EvidencePlan, error) {
	if err := c.recheck(ctx, p); err != nil {
		return EvidencePlan{}, err
	}
	q, err := p.Query.Reconstruct(c.Runner, p.Host, p.Build, at, index)
	if err != nil {
		return EvidencePlan{}, err
	}
	return EvidencePlan{Query: q, Host: p.Host, Build: p.Build}, nil
}

// Only the live summary owns this ticket. Re-check identity and show a
// second command before the user can request the aggregate histogram.
func (c Collector) PlanHistogram(ctx context.Context, p EvidencePlan, e *Evidence) (EvidencePlan, error) {
	if e == nil || e.Sharing == nil || p.Query.Flag != "-D" {
		return EvidencePlan{}, errors.New("run d for a fresh DDT summary first")
	}
	if err := e.Sharing.Budget(); err != nil {
		return EvidencePlan{}, err
	}
	if !e.histogram.Follows(p.Query, e.At) {
		return EvidencePlan{}, errors.New("rerun d with r; cached or invalid DDT summary")
	}
	p.Query = e.histogram
	if err := c.recheck(ctx, p); err != nil {
		return EvidencePlan{}, err
	}
	if err := p.Query.CheckHistogram(); err != nil {
		return EvidencePlan{}, err
	}
	return p, nil
}

func (c Collector) RunEvidence(ctx context.Context, p EvidencePlan) (*Evidence, runner.Objects, error) {
	var none runner.Objects
	if err := c.recheck(ctx, p); err != nil {
		return nil, none, err
	}
	d := decoder{q: p.Query}
	if d.q.Flag == "-dddd" {
		d.Objects = d.q.Objects.IDs()
		if len(d.Objects) == 0 {
			d.Objects = []string{"1"}
		}
	}
	var token runner.Objects
	var err error
	if d.q.Logs() {
		d.Logs, d.logDetail, err = d.q.ReadLog(ctx, c.Runner)
	} else if d.q.Sharing() {
		d.Sharing, d.histogram, err = d.q.ReadSharing(ctx, c.Runner)
	} else {
		token, err = d.q.Inspect(ctx, c.Runner, d.line)
		if err == nil {
			err = d.finish()
		}
	}
	if err != nil {
		return nil, none, err
	}
	if err = c.recheck(ctx, p); err != nil {
		return nil, none, err
	}
	if ctx.Err() != nil {
		return nil, none, ctx.Err()
	}
	d.At = time.Now()
	return &d.Evidence, token, nil
}

// Never restore raw argv from disk. Only a typed, revalidated ordinal
// from a matching summary can supply the decimal vdev operand.
func (p EvidencePlan) file() string { return p.Query.CacheFile(p.Host, p.Build) }
func (p EvidencePlan) Save(e *Evidence) error {
	dir, err := zdbcache.Dir(p.Query.GUID, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	snapshot := *e
	if p.Query.Logs() {
		if !e.Logs.Valid(p.Query.Flag, p.Build) || e.At.IsZero() || e.At.After(time.Now()) {
			return errEvidence
		}
		snapshot = Evidence{At: e.At, Source: p.file(), Logs: e.Logs}
	} else if p.Query.Allocator() || p.Query.Sharing() {
		snapshot.Source = p.file()
	}
	data, err := json.Marshal(&snapshot)
	if err != nil {
		return err
	}
	if int64(len(data)) > p.cacheLimit() {
		return errEvidence
	}
	return writeAtomic(dir, p.file(), data)
}
func (p EvidencePlan) cacheLimit() int64 {
	if p.Query.Sharing() {
		return 128 << 10
	}
	if p.Query.Allocator() {
		return 64 << 20
	}
	return 4 << 20
}
func (p EvidencePlan) Cached() (*Evidence, error) {
	dir, err := zdbcache.Dir(p.Query.GUID, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	file := p.file()
	st, err := dir.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if st.Size() > p.cacheLimit() {
		return nil, errEvidence
	}
	data, err := zdbcache.Read(dir, file, p.cacheLimit())
	if err != nil {
		return nil, err
	}
	var e Evidence
	if json.Unmarshal(data, &e) != nil || e.At.IsZero() || e.At.After(time.Now()) {
		return nil, errEvidence
	}
	if p.Query.Logs() {
		projection := Evidence{At: e.At, Source: file, Logs: e.Logs}
		canonical, err := json.Marshal(&projection)
		if err != nil || !bytes.Equal(data, canonical) || !e.Logs.Valid(p.Query.Flag, p.Build) {
			return nil, errEvidence
		}
		if p.Query.Flag == "-ii" && !p.Query.MatchesHeader(e.Logs.Intent) {
			return nil, nil
		}
		return &projection, nil
	}
	if e.Logs != nil || (e.Sharing != nil) != p.Query.Sharing() || (e.Allocator != nil) != p.Query.Allocator() {
		return nil, errEvidence
	}
	switch p.Query.Flag {
	case "-D", "-DD", "-T", "-TT":
		// Reject omitted zeroes, duplicate keys and unknown fields in our own
		// canonical JSON. Cache contents are display-only, never a ticket.
		canonical, err := json.Marshal(&e)
		if err != nil || !bytes.Equal(data, canonical) || e.Source != file || e.Sharing == nil || !e.Sharing.Valid(p.Query.Flag, sharing.Version(p.Build)) {
			return nil, errEvidence
		}
	case "-m", "-mm", "-mmm":
		if e.At.Before(p.Query.Budget().At) {
			return nil, nil
		}
		if e.Source != file || !e.Allocator.valid(p.Query.Flag, p.Query.Budget()) {
			return nil, errEvidence
		}
	case "-C":
		if e.ConfigTXG == 0 || len(e.Nodes) == 0 || e.Nodes[0].GUID != p.Query.GUID {
			return nil, errEvidence
		}
	case "-u":
		if len(e.Uber) != 1 || e.Uber[0].TXG == 0 {
			return nil, errEvidence
		}
	case "-l", "-lu":
		if len(e.Labels) == 0 || p.Query.Flag == "-lu" && len(e.Uber) == 0 {
			return nil, errEvidence
		}
	case "-dddd":
		if len(e.Objects) < 2 || !slices.Equal(e.Objects, p.Query.Objects.IDs()) {
			return nil, errEvidence
		}
	default:
		return nil, errEvidence
	}
	return &e, nil
}
