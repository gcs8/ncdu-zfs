// Package scan walks a single mounted ZFS filesystem without reading file data.
package scan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
)

const Limit = 2_000_000

var ErrLimit = errors.New("scan exceeds 2,000,000 entries; no partial totals")

type Plan struct {
	Progress                        *atomic.Int64
	Dataset, GUID, Mount, OS        string
	Referenced, RecordSize, Special *int64
	Argv                            []string
}

func query(ctx context.Context, r runner.Runner, a ...string) (string, error) {
	res, err := r.Run(ctx, a)
	if err != nil {
		return "", fmt.Errorf("%s: %w", a[0], err)
	}
	if res.Exit != 0 {
		return "", fmt.Errorf("%s exit %d: %q", a[0], res.Exit, strings.TrimSpace(string(res.Stderr)))
	}
	return strings.TrimSuffix(string(res.Stdout), "\n"), nil
}

func lookup(ctx context.Context, r runner.Runner, operand string) (Plan, error) {
	line, err := query(ctx, r, "zfs", "list", "-Hp", "-o", "name,type,mounted,guid,referenced,recordsize,special_small_blocks,mountpoint", operand)
	if err != nil {
		return Plan{}, err
	}
	f := strings.Split(line, "\t")
	if len(f) != 8 || f[1] != "filesystem" || f[2] != "yes" || !runner.ValidDataset(f[0]) {
		return Plan{}, fmt.Errorf("%q: need one mounted ZFS filesystem", operand)
	}
	if id, err := strconv.ParseUint(f[3], 10, 64); err != nil || id == 0 {
		return Plan{}, errors.New("missing dataset GUID")
	}
	return Plan{Dataset: f[0], GUID: f[3], Mount: f[7], Referenced: model.Number(f[4]),
		RecordSize: model.Number(f[5]), Special: model.Number(f[6])}, nil
}

func Prepare(ctx context.Context, r runner.Runner, dataset string) (Plan, error) {
	if !runner.ValidDataset(dataset) {
		return Plan{}, fmt.Errorf("invalid dataset %q", dataset)
	}
	p, err := lookup(ctx, r, dataset)
	if err != nil {
		return Plan{}, err
	}
	if p.Dataset != dataset {
		return Plan{}, errors.New("unexpected dataset identity")
	}
	p.OS, err = query(ctx, r, "uname", "-s")
	if err != nil {
		return Plan{}, err
	}
	p.Argv, err = runner.Find(p.OS, p.Mount)
	if err != nil {
		return Plan{}, fmt.Errorf("cannot scan mountpoint %q: %w", p.Mount, err)
	}
	return p, nil
}

func (p Plan) Heavy() bool { return p.Referenced == nil || *p.Referenced > 50<<30 }

func (p Plan) verify(ctx context.Context, r runner.Runner, before bool) error {
	// Resolve by absolute path, not name: an unmounted filesystem can expose
	// a directory on its parent. Check both sides of the non-atomic walk.
	now, err := lookup(ctx, r, p.Mount)
	if err != nil {
		return err
	}
	if now.GUID != p.GUID || now.Mount != p.Mount || now.Dataset != p.Dataset || before && now.Heavy() && !p.Heavy() {
		return errors.New("filesystem or size changed; reopen the scan plan")
	}
	return nil
}

func (p Plan) Run(ctx context.Context, r runner.Runner) (*Tree, error) {
	want, err := runner.Find(p.OS, p.Mount)
	if err != nil || !slices.Equal(want, p.Argv) {
		return nil, errors.New("file scan plan changed")
	}
	if err := p.verify(ctx, r, true); err != nil {
		return nil, err
	}
	var tree *Tree
	start := time.Now()
	res, err := runner.Walk(ctx, r, want, func(rd io.Reader) error {
		var err error
		tree, err = p.parse(ctx, rd, Limit)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("scan %q: %w", p.Dataset, err)
	}
	if err = p.verify(ctx, r, false); err != nil {
		return nil, err
	}
	tree.Incomplete = res.Exit == 1 || len(res.Stderr) > 0
	tree.ErrorCount = res.StderrLines
	tree.StderrSample = string(res.Stderr)
	tree.Completed = time.Now()
	tree.Duration = tree.Completed.Sub(start)
	return tree, ctx.Err()
}

// CheckMount pins path resolution to the scanned ZFS dataset.
func (p Plan) CheckMount(ctx context.Context, r runner.Runner) error { return p.verify(ctx, r, false) }
