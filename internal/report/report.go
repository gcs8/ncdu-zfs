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

func Size(n *int64) string { return Units("iec").Size(n) }

type Units string

func (u Units) Size(n *int64) string {
	if n == nil {
		return "?"
	}
	x := float64(*n)
	base, units := 1024.0, []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	if u == "si" {
		base, units = 1000, []string{"B", "kB", "MB", "GB", "TB", "PB", "EB"}
	}
	for _, unit := range units {
		if math.Abs(math.Round(x*100)/100) < base {
			if unit == "B" {
				return fmt.Sprintf("%d B", *n)
			}
			return fmt.Sprintf("%.2f %s", x, unit)
		}
		x /= base
	}
	return "?"
}

func Ratio(n *float64) string {
	if n == nil {
		return "?"
	}
	return fmt.Sprintf("%.2fx", *n)
}

// Property values and remote output are untrusted terminal text.
func Text(s string) string { q := strconv.Quote(s); return q[1 : len(q)-1] }

func label(raw, display string) string {
	if display == raw || strings.HasSuffix(raw, "/"+display) || strings.HasSuffix(raw, "@"+display) {
		return Text(raw)
	}
	return Text(display) + " (" + Text(raw) + ")"
}

func (groups auxiliaryDevices) Lines() []string {
	var lines []string
	for _, class := range slices.Sorted(maps.Keys(groups)) {
		group := groups[class]
		var states []string
		for _, state := range slices.Sorted(maps.Keys(group.States)) {
			label := Text(state)
			if len(group.States) > 1 {
				label = fmt.Sprintf("%d %s", group.States[state], label)
			}
			states = append(states, label)
		}
		lines = append(lines, fmt.Sprintf("%s: %d (%s)", class, group.Count, strings.Join(states, ", ")))
	}
	return lines
}

func NoPools(host string) string {
	if host != "" {
		return "No ZFS pools found on " + Text(host) + "."
	}
	return "No ZFS pools found."
}

func Report(w io.Writer, i *model.Inventory, scope, host string, asJSON bool) error {
	r, err := summarize(i, scope)
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(w).Encode(r)
	}
	var b strings.Builder
	if r.Version != "" {
		fmt.Fprintln(&b, Text(r.Version))
	}
	for _, msg := range r.Warnings {
		fmt.Fprintln(&b, "Warning:", Text(msg))
	}
	if len(r.Pools) == 0 {
		fmt.Fprintln(&b, NoPools(host))
		_, err := io.WriteString(w, b.String())
		return err
	}
	for _, p := range r.Pools {
		fmt.Fprintf(&b, "Pool %s  %s  size %s  allocated %s  free %s\n",
			label(p.Name, p.Display), Text(p.Health), Size(p.Size), Size(p.Allocated), Size(p.Free))
		fmt.Fprintf(&b, "  pool-only overhead %s (allocated minus root dataset used: parity, metadata, reservations)\n", Size(p.Gap))
		for _, class := range slices.Sorted(maps.Keys(p.Classes)) {
			fmt.Fprintf(&b, "  %s: %s allocated\n", class, Size(p.Classes[class]))
		}
		for _, line := range p.Devices.Lines() {
			fmt.Fprintf(&b, "  %s\n", line)
		}
	}
	fmt.Fprintln(&b, "Top datasets by used (including children)")
	for _, d := range r.ByUsed {
		s, c := d.Space, d.Compression
		fmt.Fprintf(&b, "  %s  used %s  dataset %s  snapshots %s  children %s  refreservation %s  gap %s\n",
			label(d.Name, d.Display), Size(s.Used), Size(s.Dataset), Size(s.Snapshots),
			Size(s.Children), Size(s.Reservation), Size(s.Gap))
		kind, amount := "saved", c.Saved
		if c.Overhead != nil {
			kind, amount = "allocation overhead", c.Overhead
		}
		fmt.Fprintf(&b, "    compression %s  logical %s  physical %s  %s %s\n",
			Ratio(c.CompressRatio), Size(c.LogicalUsed), Size(c.Physical), kind, Size(amount))
	}
	fmt.Fprintln(&b, "Top datasets by snapshot space")
	for _, d := range r.BySnapshots {
		fmt.Fprintf(&b, "  %s  %s\n", Size(d.Space.Snapshots), label(d.Name, d.Display))
	}
	fmt.Fprintln(&b, "Top snapshots by unique space")
	for _, s := range r.ByUnique {
		fmt.Fprintf(&b, "  %s  %s\n", Size(s.Unique), label(s.Name, s.Display))
	}
	a := r.ARC
	hit := "?"
	if a.HitRate != nil {
		hit = fmt.Sprintf("%.2f%%", 100*(*a.HitRate))
	}
	fmt.Fprintf(&b, "ARC size %s  target %s  max %s  metadata %s  data %s  demand metadata hit rate %s\n",
		Size(a.Size), Size(a.Target), Size(a.Max), Size(a.Metadata), Size(a.Data), hit)
	_, err = io.WriteString(w, b.String())
	return err
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_.:@%/-]+$`)

// DestroyTarget formats a single shell word for display only. Reject
// separators inside a snapshot name rather than expanding a different range.
func DestroyTarget(dataset, first, last string) (string, error) {
	if !runner.ValidDataset(dataset) || first == "" || last == "" || strings.ContainsAny(first+last, "@%") {
		return "", fmt.Errorf("invalid snapshot range")
	}
	target := dataset + "@" + first
	if first != last {
		target += "%" + last
	}
	if err := runner.Check([]string{"zfs", "destroy", "-nvp", target}); err != nil {
		return "", err
	}
	if !shellSafe.MatchString(target) {
		target = runner.Quote(target)
	}
	return target, nil
}

func Snapshots(w io.Writer, c analyze.Curve, asJSON bool) error {
	var command string
	if c.Minimum != nil {
		_, first, _ := strings.Cut(c.Points[0].Snapshot, "@")
		_, last, _ := strings.Cut(c.Minimum.Snapshot, "@")
		target, err := DestroyTarget(c.Dataset, first, last)
		if err != nil {
			return err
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
	fmt.Fprintf(&b, "%s: %d snapshots, usedbysnapshots %s\n", Text(c.Dataset), c.Total, Size(c.UsedBySnapshots))
	if c.Sampled {
		fmt.Fprintln(&b, "Sampled: marginal is unknown across skipped ranges. Use --exact for all points.")
	}
	fmt.Fprintln(&b, "   N      unique      reclaim     marginal  snapshot")
	for _, p := range c.Points {
		fmt.Fprintf(&b, "%4d %12s %12s %12s  %s\n", p.N, Size(p.Unique), Size(&p.Reclaim), Size(p.Marginal), Text(p.Snapshot))
	}
	if c.Blocker != "" {
		fmt.Fprintln(&b, "Stopped before", Text(c.Blocker))
	} else if c.Gap != nil && *c.Gap != 0 {
		fmt.Fprintln(&b, "Mismatch: usedbysnapshots - reclaim =", Size(c.Gap))
	}
	if c.Minimum != nil {
		fmt.Fprintf(&b, "Target %s: oldest %d reclaim %s\nNOT executed: %s\n",
			Size(&c.Target), c.Minimum.N, Size(&c.Minimum.Reclaim), command)
	} else if c.Target > 0 {
		fmt.Fprintln(&b, "Target not reached:", Size(&c.Target))
	}
	_, err := io.WriteString(w, b.String())
	return err
}
