// Command ncdu-zfs is a read-only browser for ZFS space usage.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/report"
	"github.com/gcs8/ncdu-zfs/internal/runner"
	"github.com/gcs8/ncdu-zfs/internal/scan"
	"github.com/gcs8/ncdu-zfs/internal/ui"
	"github.com/gcs8/ncdu-zfs/internal/zfs"
)

var version string // Set by -ldflags "-X main.version=..." in release builds.

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				return s.Value
			}
		}
	}
	return "devel"
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "ncdu-zfs:", err)
		os.Exit(1)
	}
}

type options struct {
	host, record, replay             string
	sudo                             bool
	zdbOutputLimit                   int
	timeout, zdbTimeout, scanTimeout time.Duration
}

func (o options) backend() (runner.Runner, error) {
	if o.replay != "" {
		if o.record != "" || o.host != "" {
			return nil, errors.New("--replay cannot be combined with --record or --ssh")
		}
		return runner.NewReplay(o.replay, o.sudo)
	}
	if o.host != "" {
		r, err := runner.NewSSH(o.host, o.timeout, o.zdbTimeout, o.scanTimeout, o.sudo)
		if err != nil {
			return nil, err
		}
		r.ZDBOutputLimit = o.zdbOutputLimit
		return r, nil
	}
	return runner.Local{Timeout: o.timeout, ZDBTimeout: o.zdbTimeout, ZDBOutputLimit: o.zdbOutputLimit, ScanTimeout: o.scanTimeout, Sudo: o.sudo}, nil
}

func run(ctx context.Context, args []string, out io.Writer) (retErr error) {
	var o options
	f := flag.NewFlagSet("ncdu-zfs", flag.ContinueOnError)
	showVersion := f.Bool("version", false, "print the release version or VCS revision and exit")
	f.StringVar(&o.host, "ssh", "", "inspect [user@]host via SSH")
	f.BoolVar(&o.sudo, "sudo", false, "allow sudo -n for opt-in zdb, its cache checks, zpool history and zfs diff")
	f.StringVar(&o.record, "record", "", "record commands in a new directory (private data)")
	f.StringVar(&o.replay, "replay", "", "read a recorded directory instead of executing commands")
	f.DurationVar(&o.timeout, "timeout", 30*time.Second, "time limit per ordinary query")
	f.DurationVar(&o.scanTimeout, "scan-timeout", runner.DefaultScanTimeout, "time limit for the file walk")
	f.DurationVar(&o.zdbTimeout, "zdb-timeout", 0, fmt.Sprintf("time limit for zdb (default 12h; placement tables and groups %s)", runner.DefaultPlacementTimeout))
	outputLimit := f.String("zdb-output-limit", "", "placement output `SIZE` per table or type (bytes or IEC, e.g. 16GiB; default 2GiB, 8GiB for zvol trees)")
	f.Usage = func() {
		fmt.Fprintln(f.Output(), `Usage: ncdu-zfs --version
       ncdu-zfs [flags] [pool|dataset]
       ncdu-zfs [flags] report [--json] [pool|dataset]
       ncdu-zfs [flags] files [--json] DATASET
       ncdu-zfs [flags] snapshots [--json] [--exact] [--target SIZE] DATASET
       ncdu-zfs [flags] placement [--json] [--detail | --all] POOL
       ncdu-zfs [flags] metadata [--json] [--run | --from FILE] [--sudo] POOL`)
		f.PrintDefaults()
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	command := f.Arg(0)
	var opt analyze.Options
	var target, from string
	var execute, zdbTimeoutSet bool
	var display report.PlacementOptions
	asJSON := f.Bool("json", false, "emit JSON with byte counts")
	switch command {
	case "report", "files":
	case "placement":
		f.BoolVar(&display.Detail, "detail", false, "show per-type placement for each dataset")
		f.BoolVar(&display.All, "all", false, "list every dataset in the placement table")
	case "metadata":
		f.BoolVar(&execute, "run", false, "run zdb (reads every block; may take hours)")
		f.StringVar(&from, "from", "", "analyze an unscaled zdb output file offline")
	case "snapshots":
		f.BoolVar(&opt.Exact, "exact", false, "dry-run every unblocked prefix")
		f.StringVar(&target, "target", "", "minimum bytes to reclaim (e.g. 4GiB)")
	default:
		command = ""
	}
	if command != "" {
		if err := f.Parse(f.Args()[1:]); err != nil {
			return err
		}
	}
	if *showVersion {
		_, err := fmt.Fprintln(out, "ncdu-zfs", buildVersion())
		return err
	}
	var invalid string
	f.Visit(func(v *flag.Flag) {
		if v.Name == "zdb-timeout" {
			zdbTimeoutSet = true
		}
		if v.Value.String() == "" {
			invalid = v.Name
		}
	})
	if invalid != "" {
		return fmt.Errorf("--%s requires a non-empty value", invalid)
	}
	if command == "" && f.NArg() > 1 {
		return errors.New("expected at most one pool or dataset (quote names containing spaces)")
	}
	if f.NArg() > 1 || command != "" && command != "report" && f.NArg() != 1 {
		return fmt.Errorf("invalid arguments to %s (see --help)", command)
	}
	if *outputLimit != "" {
		n, err := zfs.ParseSize(*outputLimit)
		if err != nil || n <= 0 || n > math.MaxInt {
			return errors.New("--zdb-output-limit requires a positive byte count or IEC size in range")
		}
		o.zdbOutputLimit = int(n)
	}
	if target != "" {
		n, err := zfs.ParseSize(target)
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("target must be positive")
		}
		opt.Target = n
	}
	scope := f.Arg(0)
	if command == "placement" && (o.record != "" || o.replay != "") {
		return runner.ErrEvidenceMode
	}
	if command == "metadata" || command == "placement" {
		if !runner.ValidDataset(scope) || strings.Contains(scope, "/") {
			return fmt.Errorf("invalid pool %q", scope)
		}
		if from != "" {
			if execute || o.host != "" || o.record != "" || o.replay != "" {
				return errors.New("--from is offline; cannot combine with --run, --ssh, --record or --replay")
			}
			return metadataFile(out, scope, from, *asJSON)
		}
	}
	if o.scanTimeout <= 0 {
		return errors.New("scan-timeout must be positive")
	}
	if display.Detail && display.All {
		return errors.New("choose either --detail or --all")
	}
	if zdbTimeoutSet && o.zdbTimeout <= 0 {
		return errors.New("zdb-timeout must be positive")
	}
	if o.timeout <= 0 {
		return errors.New("timeout must be positive")
	}
	r, err := o.backend()
	if err != nil {
		return err
	}
	if closer, ok := r.(interface{ Close() }); ok {
		defer closer.Close()
	}
	if o.record != "" {
		rec, err := runner.NewRecord(o.record, r, o.sudo)
		if err != nil {
			return err
		}
		defer func() {
			retErr = errors.Join(retErr, rec.Close())
		}()
		r = rec
	}
	c := zfs.Collector{Runner: r}
	if command == "" {
		return ui.Run(ctx, c, scope, out, ui.MetadataOptions{Host: o.host, Sudo: o.sudo, Replay: o.replay != ""})
	}
	if command == "metadata" {
		return o.metadata(ctx, out, c, scope, execute, *asJSON)
	}
	if command == "placement" {
		return o.placement(ctx, out, c, scope, *asJSON, display)
	}
	if command == "files" {
		plan, err := scan.Prepare(ctx, r, scope)
		if err != nil {
			return err
		}
		tree, err := plan.Run(ctx, r)
		if err != nil {
			return err
		}
		return report.Files(out, tree, *asJSON)
	}
	if command == "report" {
		i, err := c.CollectReport(ctx, scope, *asJSON)
		if err != nil {
			return err
		}
		return report.Report(out, i, scope, o.host, *asJSON)
	}
	d, err := c.Dataset(ctx, scope)
	if err != nil {
		return err
	}
	opt.Sequential = zfs.IsReplay(r)
	curve, err := analyze.Reclaim(ctx, d, c.DryRun, opt)
	if err != nil {
		return err
	}
	return report.Snapshots(out, curve, *asJSON)
}
