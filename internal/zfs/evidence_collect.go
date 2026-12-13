package zfs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/runner"
)

// PlanEvidence is also the revalidation path. A changed ordinal is a
// different plan, never permission to silently follow a replacement disk.
type EvidencePlan struct {
	Query       runner.Inspection
	Leaves      []runner.Leaf
	Host, Build string
}

func (c Collector) PlanEvidence(ctx context.Context, p EvidencePlan, ordinal int) (EvidencePlan, error) {
	q := &p.Query
	switch c.Runner.(type) {
	case *runner.Record, *runner.Replay:
		return p, runner.ErrEvidenceMode
	}
	cache, err := c.poolCache(ctx, q.Pool)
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
	if q.Flag == "-l" || q.Flag == "-lu" {
		p.Leaves, err = runner.Members(ctx, c.Runner, q.Pool)
		if err != nil {
			return p, err
		}
		if ordinal < 0 || ordinal >= len(p.Leaves) {
			return p, errors.New("leaf no longer present")
		}
		q.Leaf = p.Leaves[ordinal]
	}
	_, err = q.Argv()
	return p, err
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
	token, err := d.q.Inspect(ctx, c.Runner, d.line)
	if err != nil {
		return nil, none, err
	}
	if err = d.finish(); err != nil {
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

// Never restore command operands from cache. Bind the filename to this
// exact plan (including flags, object IDs and leaf identity) without writing
// hostnames, device paths or serialized CLI output into the file.
func (p EvidencePlan) file() string {
	a, _ := p.Query.Argv()
	key, _ := json.Marshal([]any{p.Host, p.Build, p.Query.GUID, p.Query.Leaf, a})
	return fmt.Sprintf("evidence-v1-%x.json", sha256.Sum256(key))
}
func (p EvidencePlan) Save(e *Evidence) error {
	dir, err := cacheDir(p.Query.GUID, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if int64(len(data)) > p.cacheLimit() {
		return errEvidence
	}
	return writeAtomic(dir, p.file(), data)
}
func (p EvidencePlan) cacheLimit() int64 {
	if p.Query.Allocator() {
		return 64 << 20
	}
	return 4 << 20
}
func (p EvidencePlan) Cached() (*Evidence, error) {
	dir, err := cacheDir(p.Query.GUID, false)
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
	data, err := readPrivateLimit(dir, file, p.cacheLimit())
	if err != nil {
		return nil, err
	}
	var e Evidence
	if json.Unmarshal(data, &e) != nil || e.At.IsZero() || e.At.After(time.Now()) {
		return nil, errEvidence
	}
	if (e.Allocator != nil) != p.Query.Allocator() {
		return nil, errEvidence
	}
	switch p.Query.Flag {
	case "-m", "-mm", "-mmm":
		if !e.Allocator.valid(p.Query.Flag) {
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
