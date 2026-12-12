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

func metadataFile(out io.Writer, pool, from string, json bool) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	z, err := zfs.ParseZDB(data)
	if err != nil {
		return err
	}
	m, err := analyze.AnalyzeMetadata(z, zfs.Capture{}, report.Command("zdb", "-P", "-Lbbbs", pool)+" (file)")
	if err != nil {
		return err
	}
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
	z, err := zfs.ParseZDB(capture.Stdout)
	if err != nil {
		return err
	}
	r.Metadata, err = analyze.AnalyzeMetadata(z, *capture, report.Command(capture.Argv...))
	if err != nil {
		return err
	}
	how := report.Command("zpool", "get", "-Hp", "-o", "value", "ashift", pool)
	if r.Assumed {
		how += ": 0 (auto); assumed 12"
	}
	r.How["ashift"] = how
	if capture.Classes != nil {
		r.How["special"] = report.Command("zpool", "list", "-vp", pool) + ": sum top-level special ALLOC at capture; % = 100 * ALLOC / SIZE"
	}
	if !r.AssumedPolicy {
		r.How["redundant_metadata"] = report.Command("zfs", "get", "-H", "-o", "value", "redundant_metadata", pool) + ": root policy; child overrides may differ"
	}
	if execute && o.replay == "" {
		if err := capture.Save(plan.GUID); err != nil {
			return errors.Join(r.Write(out, json), fmt.Errorf("save metadata cache: %w", err))
		}
	}
	return r.Write(out, json)
}
