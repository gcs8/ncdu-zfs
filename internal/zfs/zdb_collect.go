package zfs

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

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
	return strings.TrimSuffix(string(r.Stdout), "\n"), nil
}

// PlanMetadata runs only cheap zpool queries. In particular, never probe
// for a pool by trying zdb, and never retry with -e.
func (c Collector) PlanMetadata(ctx context.Context, pool string, sudo bool) (MetadataPlan, error) {
	var p MetadataPlan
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
	a := []string{"zdb"}
	switch cache {
	case "none":
		p.Unavailable = "cachefile=none: zdb cannot find this pool without -e, which is not allowed"
		return p, nil
	case "-", "":
	default:
		a = append(a, "-U", cache)
	}
	a = append(a, "-P", "-Lbbbs", pool)
	if err := runner.Check(a); err != nil {
		return p, fmt.Errorf("invalid zdb cachefile %q: %w", cache, err)
	}
	if sudo {
		a = append([]string{"sudo", "-n"}, a...)
	}
	p.Argv = a
	return p, nil
}

func (c Collector) RunMetadata(ctx context.Context, p MetadataPlan, host string) (*Capture, error) {
	if p.Unavailable != "" {
		return nil, fmt.Errorf("%s", p.Unavailable)
	}
	if len(p.Argv) == 0 {
		return nil, fmt.Errorf("missing zdb command")
	}
	probe, cancel := context.WithTimeout(ctx, 30*time.Second)
	value, err := c.poolValue(probe, p.Argv[len(p.Argv)-1], "ashift")
	cancel()
	if err != nil {
		return nil, err
	}
	ashift, err := strconv.Atoi(value)
	if err != nil || ashift != 0 && (ashift < 9 || ashift > 16) {
		return nil, fmt.Errorf("invalid ashift %q", value)
	}
	start := time.Now().UTC()
	result, err := c.run(ctx, p.Argv)
	if err != nil {
		return nil, err
	}
	return &Capture{Argv: p.Argv, Host: host, Start: start, End: time.Now().UTC(),
		Duration: result.Duration, Exit: result.Exit, Ashift: ashift, Stdout: result.Stdout}, nil
}
