package zfs

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
)

type MetadataPlan struct {
	GUID        string
	Argv        []string
	Unavailable string
}

func (c Collector) poolValue(ctx context.Context, pool, property string) (string, error) {
	flags := "-Hp"
	if property == "cachefile" {
		flags = "-H"
	}
	r, err := c.run(ctx, []string{"zpool", "get", flags, "-o", "value", property, pool})
	if err != nil {
		return "", err
	}
	return trimLine(string(r.Stdout)), nil
}

// Resolve cache and pool identity without invoking zdb or trying discovery.
type poolCache struct{ GUID, Path, Unavailable string }

const sudoCacheHint = "sudo -n could not run test for the cache check; allow test (/usr/bin/test on Linux, /bin/test on FreeBSD) and zdb with NOPASSWD in sudoers, or use a readable cache without --sudo"

func (c Collector) poolCache(ctx context.Context, pool string, sudo bool) (poolCache, error) {
	var p poolCache
	if !runner.ValidDataset(pool) || strings.Contains(pool, "/") {
		return p, fmt.Errorf("invalid pool %q", pool)
	}
	guid, err := c.poolValue(ctx, pool, "guid")
	if err != nil {
		return p, err
	}
	if _, err := strconv.ParseUint(guid, 10, 64); err != nil {
		return p, fmt.Errorf("invalid pool GUID %q", guid)
	}
	p.GUID = guid
	cache, err := c.poolValue(ctx, pool, "cachefile")
	if err != nil {
		return p, err
	}
	switch cache {
	case "none":
		p.Unavailable = "cachefile=none: zdb device discovery is disabled"
		return p, nil
	case "-", "":
		// ZPOOL_CACHE on Linux and FreeBSD. ZPOOL_CACHE_BOOT is only a
		// FreeBSD open-error fallback, not the default to select here.
		cache = "/etc/zfs/zpool.cache"
	}
	if err := runner.Check([]string{"test", "-f", cache}); err != nil {
		return p, fmt.Errorf("invalid zdb cachefile %q: %w", cache, err)
	}
	for _, flag := range []string{"-f", "-s"} {
		argv := []string{"test", flag, cache}
		if sudo {
			argv = append([]string{"sudo", "-n"}, argv...)
		}
		res, err := c.Runner.Run(ctx, argv)
		if err != nil {
			return p, fmt.Errorf("check zdb cachefile %q: %w", cache, err)
		}
		if res.Exit != 0 {
			// A false test exits 1 silently. sudo -n can also exit 1, but
			// writes a diagnostic. Never include that text in the plan.
			if sudo && len(res.Stderr) != 0 {
				p.Unavailable = sudoCacheHint
				return p, nil
			}
			p.Unavailable = fmt.Sprintf("cachefile %q missing, empty, inaccessible or not regular; zdb device discovery is disabled", cache)
			return p, nil
		}
	}
	p.Path = cache
	return p, nil
}

func (c Collector) PlanMetadata(ctx context.Context, pool string, sudo bool) (MetadataPlan, error) {
	bound, err := c.poolCache(ctx, pool, sudo)
	p := MetadataPlan{GUID: bound.GUID, Unavailable: bound.Unavailable}
	if err != nil || p.Unavailable != "" {
		return p, err
	}
	p.Argv = []string{"zdb", "-U", bound.Path, "-P", "-Lbbbs", pool}
	if sudo {
		p.Argv = append([]string{"sudo", "-n"}, p.Argv...)
	}
	return p, err
}

const CopiesCommand = "zfs get -Hp -o value -t filesystem -r copies"

// The root alone misses overrides on descendants. Reject empty or
// malformed readings before starting the expensive traversal.
func maxCopies(data []byte) (int64, error) {
	var highest int64
	for raw := range strings.Lines(string(data)) {
		value := trimLine(raw)
		n := model.Number(value)
		if n == nil || *n < 1 || *n > 3 {
			return 0, fmt.Errorf("invalid filesystem copies %q", value)
		}
		highest = max(highest, *n)
	}
	if highest == 0 {
		return 0, fmt.Errorf("no filesystem copies reported")
	}
	return highest, nil
}

func (c Collector) RunMetadata(ctx context.Context, p MetadataPlan, host string) (*Capture, error) {
	if p.Unavailable != "" {
		return nil, fmt.Errorf("%s", p.Unavailable)
	}
	if len(p.Argv) == 0 {
		return nil, fmt.Errorf("missing zdb command")
	}
	pool := p.Argv[len(p.Argv)-1]
	value, err := c.poolValue(ctx, pool, "ashift")
	if err != nil {
		return nil, err
	}
	ashift, err := strconv.Atoi(value)
	if err != nil || ashift != 0 && (ashift < 9 || ashift > 16) {
		return nil, fmt.Errorf("invalid ashift %q", value)
	}
	copies, err := collect(ctx, c, CopiesCommand, maxCopies, pool)
	if err != nil {
		return nil, err
	}
	classes, err := c.MetadataClasses(ctx, pool)
	if err != nil {
		return nil, err
	}
	result, err := runner.RunBlocks(ctx, c.Runner, p.Argv)
	if err != nil {
		return nil, err
	}
	if result.Exit != 0 {
		return nil, &exitError{argv: p.Argv, exit: result.Exit}
	}
	var end time.Time
	if !result.StartedAt.IsZero() {
		end = result.StartedAt.Add(result.Duration)
	}
	return &Capture{Argv: p.Argv, Host: host, Start: result.StartedAt, End: end,
		Duration: result.Duration, Exit: result.Exit, Ashift: ashift, MaxCopies: copies,
		Classes: classes, Stdout: result.Stdout}, nil
}

// MetadataClasses reads the kernel counters without starting a traversal.
// A missing map is unknown, not evidence that the pool lacks a special class.
func (c Collector) MetadataClasses(ctx context.Context, pool string) (map[string]model.ClassSpace, error) {
	listing, err := c.run(ctx, []string{"zpool", "list", "-vp", pool})
	if err != nil {
		return nil, err
	}
	trees, err := ParseVdevs(listing.Stdout, []*model.Pool{{Name: pool}})
	if err != nil {
		return nil, err
	}
	if len(trees[pool]) == 0 {
		return nil, fmt.Errorf("no vdevs reported for %q", pool)
	}
	return model.ClassSpaceByName(trees[pool]), nil
}
