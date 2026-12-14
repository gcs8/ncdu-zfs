package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

// Keep text and JSON reports compatible with pre-filter captures. The
// missing ASIZE bins affect the histogram view, not the PSIZE estimates.
func warnAllocation(z *zfs.ZDB) {
	if note := z.AllocationWarning(); note != "" {
		fmt.Fprintln(os.Stderr, "Warning:", note)
	}
}

func metadataFile(out io.Writer, pool, from string, json bool) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	z, err := zfs.ParseZDB(data)
	if err != nil {
		return err
	}
	m, err := analyze.AnalyzeMetadata(z, zfs.Capture{}, "offline zdb capture")
	if err != nil {
		return err
	}
	warnAllocation(z)
	m.How["ashift"] = "offline file: no zpool get; assumed 12"
	return (report.MetadataReport{Pool: pool, Source: from, Metadata: m}).Write(out, json)
}

func (o options) metadata(ctx context.Context, out io.Writer, c zfs.Collector, pool string, execute, json bool) error {
	plan, err := c.PlanMetadata(ctx, pool, o.sudo)
	if err != nil {
		return err
	}
	r := report.MetadataReport{Pool: pool, Host: o.host, Command: report.Command(plan.Argv...), Source: "preview; no cache",
		Warning: "zdb reads every block of the pool and can take hours on large pools. Usually requires root (use --sudo for sudo -n)."}
	if plan.Unavailable != "" {
		r.Warning = plan.Unavailable
	}
	var capture *zfs.Capture
	switch {
	case execute:
		capture, err = c.RunMetadata(ctx, plan, o.host)
		if err != nil {
			return err
		}
		r.Source = "live"
		if o.replay != "" {
			r.Source = "replay"
		}
	case o.replay != "":
		r.Source = "replay preview"
		return r.Write(out, json)
	default:
		capture, err = zfs.LatestCapture(plan.GUID, o.host)
		if err != nil {
			return errors.Join(r.Write(out, json), fmt.Errorf("metadata cache: %w", err))
		}
		if capture == nil {
			return r.Write(out, json)
		}
		r.Source = "cache"
		r.CacheAge = new(time.Since(capture.End))
	}
	if err := r.Analyze(capture); err != nil {
		return err
	}
	warnAllocation(r.Blocks)
	if execute && o.replay == "" {
		if err := capture.Save(plan.GUID); err != nil {
			return errors.Join(r.Write(out, json), fmt.Errorf("save metadata cache: %w", err))
		}
	}
	return r.Write(out, json)
}
