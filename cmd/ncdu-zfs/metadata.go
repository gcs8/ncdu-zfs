package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/zdbcache"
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

// Keep terminal redraws out of stdout and join the display goroutine before
// printing diagnostics or results, including on cancellation.
func metadataProgress(ctx context.Context, stderr *os.File) (context.Context, func()) {
	p := new(runner.BlockProgress)
	if !term.IsTerminal(stderr.Fd()) {
		return ctx, func() {}
	}
	return runner.WithBlockProgress(ctx, p), showProgress(stderr, "Metadata", p.Status)
}

func showProgress(stderr *os.File, title string, status func() string) func() {
	start := time.Now()
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(100 * time.Millisecond)
		var last string
		defer ticker.Stop()
		for {
			line := fmt.Sprintf("%s elapsed %s  %s", title, report.Duration(time.Since(start)), status())
			if line != last {
				fmt.Fprint(stderr, "\r\033[K", line)
				last = line
			}
			select {
			case <-stop:
				fmt.Fprint(stderr, "\r\033[K")
				return
			case <-ticker.C:
			}
		}
	}()
	return func() { close(stop); <-done }
}

func (o options) placement(ctx context.Context, out io.Writer, c zfs.Collector, pool string, asJSON bool, display report.PlacementOptions) error {
	p, err := c.PlanPlacement(ctx, pool, o.host, o.sudo)
	if err != nil {
		return err
	}
	progress := new(zfs.PlacementProgress)
	stop := func() {}
	if term.IsTerminal(os.Stderr.Fd()) && len(p.Command()) != 0 {
		stop = showProgress(os.Stderr, "Placement", progress.Status)
	}
	v, err := c.RunPlacement(ctx, p, progress)
	stop()
	if err != nil {
		return err
	}
	if len(v.SpecialIDs) > 0 && ctx.Err() == nil {
		if err = p.Save(v); err != nil {
			err = fmt.Errorf("save placement cache: %w", err)
		} else if note := zdbcache.SudoNote(); note != "" {
			fmt.Fprintln(os.Stderr, report.Text(note))
		}
	}
	display.Timeout = runner.PlacementTimeout(c.Runner)
	return errors.Join(err, report.Placement(v, p.GUID(), o.host).Write(out, asJSON, display))
}

func (o options) metadata(ctx context.Context, out io.Writer, c zfs.Collector, pool string, execute, json bool) error {
	plan, err := c.PlanMetadata(ctx, pool, o.sudo)
	if err != nil {
		return err
	}
	r := report.MetadataReport{Pool: pool, Host: o.host, Command: report.Command(plan.Argv...), Source: "preview; no cache",
		Warning: "zdb reads every block pointer and can take hours. " + report.RuntimeHint + " Usually requires root (use --sudo for sudo -n)."}
	if plan.Unavailable != "" {
		r.Warning = plan.Unavailable
	} else if !execute {
		classes, err := c.MetadataClasses(ctx, pool)
		// A failed optional hint must not hide a usable cached traversal.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, runner.ErrRecord) || errors.Is(err, runner.ErrTransport) {
			return err
		}
		r.Warning = report.Units("iec").SpecialHint(classes) + ". " + r.Warning
	}
	var capture *zfs.Capture
	switch {
	case execute:
		runCtx, stop := ctx, func() {}
		if o.replay == "" {
			runCtx, stop = metadataProgress(ctx, os.Stderr)
		}
		capture, err = c.RunMetadata(runCtx, plan, o.host)
		stop()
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
		if note := zdbcache.SudoNote(); note != "" {
			fmt.Fprintln(os.Stderr, report.Text(note))
		}
	}
	return r.Write(out, json)
}
