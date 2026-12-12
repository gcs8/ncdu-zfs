package report

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/analyze"
	"github.com/gcs8/ncdu-zfs/internal/model"
	"github.com/gcs8/ncdu-zfs/internal/runner"
)

func size(n *int64) string {
	if n == nil {
		return "?"
	}
	x := float64(*n)
	for _, unit := range []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"} {
		if math.Abs(math.Round(x*100)/100) < 1024 {
			if unit == "B" {
				return fmt.Sprintf("%d B", *n)
			}
			return fmt.Sprintf("%.2f %s", x, unit)
		}
		x /= 1024
	}
	return "?"
}

func ratio(n *float64) string {
	if n == nil {
		return "?"
	}
	return fmt.Sprintf("%.2fx", *n)
}

// Property values and remote output are untrusted terminal text.
func text(s string) string { q := strconv.Quote(s); return q[1 : len(q)-1] }

func label(raw, display string) string {
	if display == raw || strings.HasSuffix(raw, "/"+display) || strings.HasSuffix(raw, "@"+display) {
		return text(raw)
	}
	return text(display) + " (" + text(raw) + ")"
}

func Report(w io.Writer, i *model.Inventory, scope string, asJSON bool) error {
	r, err := summarize(i, scope)
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(w).Encode(r)
	}
	var b strings.Builder
	if r.Version != "" {
		fmt.Fprintln(&b, text(r.Version))
	}
	for _, msg := range r.Warnings {
		fmt.Fprintln(&b, "Warning:", text(msg))
	}
	for _, p := range r.Pools {
		fmt.Fprintf(&b, "Pool %s  %s  size %s  allocated %s  free %s\n",
			label(p.Name, p.Display), text(p.Health), size(p.Size), size(p.Allocated), size(p.Free))
		fmt.Fprintf(&b, "  pool-only overhead %s (allocated minus root dataset used: parity, metadata, reservations)\n", size(p.Gap))
		for _, class := range slices.Sorted(maps.Keys(p.Classes)) {
			fmt.Fprintf(&b, "  %s: %s allocated\n", class, size(p.Classes[class]))
		}
	}
	fmt.Fprintln(&b, "Top datasets by used (including children)")
	for _, d := range r.ByUsed {
		s, c := d.Space, d.Compression
		fmt.Fprintf(&b, "  %s  used %s  dataset %s  snapshots %s  children %s  refreservation %s  gap %s\n",
			label(d.Name, d.Display), size(s.Used), size(s.Dataset), size(s.Snapshots),
			size(s.Children), size(s.Reservation), size(s.Gap))
		kind, amount := "saved", c.Saved
		if c.Overhead != nil {
			kind, amount = "allocation overhead", c.Overhead
		}
		fmt.Fprintf(&b, "    compression %s  logical %s  physical %s  %s %s\n",
			ratio(c.CompressRatio), size(c.LogicalUsed), size(c.Physical), kind, size(amount))
	}
	fmt.Fprintln(&b, "Top datasets by snapshot space")
	for _, d := range r.BySnapshots {
		fmt.Fprintf(&b, "  %s  %s\n", size(d.Space.Snapshots), label(d.Name, d.Display))
	}
	fmt.Fprintln(&b, "Top snapshots by unique space")
	for _, s := range r.ByUnique {
		fmt.Fprintf(&b, "  %s  %s\n", size(s.Unique), label(s.Name, s.Display))
	}
	a := r.ARC
	hit := "?"
	if a.HitRate != nil {
		hit = fmt.Sprintf("%.2f%%", 100*(*a.HitRate))
	}
	fmt.Fprintf(&b, "ARC size %s  target %s  max %s  metadata %s  data %s  demand metadata hit rate %s\n",
		size(a.Size), size(a.Target), size(a.Max), size(a.Metadata), size(a.Data), hit)
	_, err = io.WriteString(w, b.String())
	return err
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_.:@%/-]+$`)

func Snapshots(w io.Writer, c analyze.Curve, asJSON bool) error {
	var command string
	if c.Minimum != nil {
		_, last, _ := strings.Cut(c.Minimum.Snapshot, "@")
		target := c.Points[0].Snapshot
		if c.Minimum.N > 1 {
			target += "%" + last
		}
		// Validate the range and quote it as a single shell word.
		if err := runner.Check([]string{"zfs", "destroy", "-nvp", target}); err != nil {
			return err
		}
		if !shellSafe.MatchString(target) {
			target = runner.Quote(target)
		}
		command = "zfs destroy " + target
	}
	if asJSON {
		return json.NewEncoder(w).Encode(struct {
			analyze.Curve
			Command string `json:"command_not_executed,omitempty"`
		}{c, command})
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %d snapshots, usedbysnapshots %s\n", text(c.Dataset), c.Total, size(c.UsedBySnapshots))
	if c.Sampled {
		fmt.Fprintln(&b, "Sampled: marginal is unknown across skipped ranges. Use --exact for all points.")
	}
	fmt.Fprintln(&b, "   N      unique      reclaim     marginal  snapshot")
	for _, p := range c.Points {
		fmt.Fprintf(&b, "%4d %12s %12s %12s  %s\n", p.N, size(p.Unique), size(&p.Reclaim), size(p.Marginal), text(p.Snapshot))
	}
	if c.Blocker != "" {
		fmt.Fprintln(&b, "Stopped before", text(c.Blocker))
	} else if c.Gap != nil && *c.Gap != 0 {
		fmt.Fprintln(&b, "Mismatch: usedbysnapshots - reclaim =", size(c.Gap))
	}
	if c.Minimum != nil {
		fmt.Fprintf(&b, "Target %s: oldest %d reclaim %s\nNOT executed: %s\n",
			size(&c.Target), c.Minimum.N, size(&c.Minimum.Reclaim), command)
	} else if c.Target > 0 {
		fmt.Fprintln(&b, "Target not reached:", size(&c.Target))
	}
	_, err := io.WriteString(w, b.String())
	return err
}
