package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Leaf is an exact kernel-reported member, never a typed path or a path
// extracted from a potentially stale cache. Resolved is used for comparison
// only: the argv always contains the literal -P spelling.
type Leaf struct{ Path, GUID, Resolved string }

// Partition links identify the partition itself, never a disk plus "-partN".
var devicePath = regexp.MustCompile(`^/dev/(?:` +
	`disk/by-partuuid/[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|` +
	`(disk/by-id/|gptid/|mapper/)?[a-zA-Z0-9][a-zA-Z0-9._: +\-]*)$`)

// Counters are zfs_nicenum values. An annotation may follow them (e.g.
// "too many errors" or "was /dev/..."). Never use its contents as a name.
// Match the last state/counter tuple and verify both names against list.
const counter = `[0-9]+(?:\.[0-9]+)?[KMGTPE]?`

var statusRow = regexp.MustCompile(`^\t( *)(\S(?:.*\S)?) +(ONLINE|DEGRADED|FAULTED|OFFLINE|UNAVAIL|REMOVED|SPLIT) +(` + counter + ` +` + counter + ` +` + counter + `)(?: +.*)?$`)
var spareRow = regexp.MustCompile(`^\t +(\S(?:.*\S)?) +(INUSE|AVAIL)(?: +.*)?$`)
var activeScan = regexp.MustCompile(`^scan: (resilver|rebuild)(?: \(.+\))? in progress\b`)
var spareName = regexp.MustCompile(`^(?:spare-[0-9]+|draid[123]-[0-9]+-[0-9]+|dspare-[0-9]+)$`)
var groupName = regexp.MustCompile(`^(?:mirror|raidz[123]|draid[123][:0-9dsc]*)-[0-9]+$`)
var resolvedDisk = regexp.MustCompile(`^/dev/((sd|vd|xvd|da|ada|nvd|vtbd)[a-z0-9]+(p[0-9]+)?|nvme[0-9]+n[0-9]+(p[0-9]+)?|dm-[0-9]+|gptid/[a-fA-F0-9-]+)$`)
var replacingName = regexp.MustCompile(`^replacing-[0-9]+$`)
var errMembers = errors.New("cannot verify pool membership")
var errResilver = errors.New("pool layout changing: resilver in progress")
var errRebuild = errors.New("pool layout changing: rebuild in progress")
var errReplace = errors.New("pool layout changing: replacement or resilver pending")
var errRemoving = errors.New("pool layout changing: device removal in progress")
var errSuspended = errors.New("pool is suspended; leaf devices are not offered")

// Only a completed or canceled removal leaves a stable layout.
var activeRemoval = regexp.MustCompile(`^remove: Evacuation of .+ in progress\b`)

type memberRow struct {
	name, state, counters string
	depth                 int
	inUse                 bool
}

// Only consider the indentation-delimited config table for this pool. Pair
// paths with GUIDs and resolved names from the same ordered kernel tree.
func statusTree(pool string, raw []byte) ([]memberRow, error) {
	var rows []memberRow
	matched, config := false, false
	aux := ""
	inUse := make(map[string]bool)
	for line := range strings.Lines(string(raw)) {
		line = strings.TrimSuffix(line, "\n")
		if !config {
			if p, ok := strings.CutPrefix(strings.TrimSpace(line), "pool: "); ok {
				if matched || p != pool {
					return nil, errMembers
				}
				matched = true
			}
			// The pool header can be SUSPENDED (e.g. multihost) while every
			// vdev row still reads ONLINE. Never echo the header value.
			if st, ok := strings.CutPrefix(strings.TrimSpace(line), "state: "); ok {
				switch st {
				case "ONLINE", "DEGRADED":
				case "SUSPENDED":
					return nil, errSuspended
				default:
					return nil, errMembers
				}
			}
			if activeRemoval.MatchString(strings.TrimSpace(line)) {
				return nil, errRemoving
			}
			if scan := activeScan.FindStringSubmatch(strings.TrimSpace(line)); scan != nil {
				if scan[1] == "rebuild" {
					return nil, errRebuild
				}
				return nil, errResilver
			}
			if line == "config:" {
				config = true
			}
			continue
		}
		if strings.HasPrefix(line, "errors:") {
			break
		}
		text := strings.TrimSpace(line)
		if text == "" || len(rows) == 0 && strings.HasPrefix(text, "NAME ") {
			continue
		}
		if !strings.HasPrefix(line, "\t") {
			return nil, errMembers
		}
		switch text {
		case "logs", "cache", "spares", "spare", "dedup", "special":
			aux = text
			continue
		}
		// Scan the entire table, including non-data classes. A second note
		// (e.g. block size) can follow the scan annotation.
		switch {
		case strings.Contains(text, "(resilvering)"):
			return nil, errResilver
		case strings.Contains(text, "(awaiting resilver)"):
			return nil, errors.New("pool layout changing: awaiting resilver")
		case strings.Contains(text, "(rebuilding)"):
			return nil, errRebuild
		case strings.Contains(text, "(removing)"):
			return nil, errRemoving
		}
		if aux != "" {
			name, _, _ := strings.Cut(text, " ")
			if replacingName.MatchString(name) {
				return nil, errReplace
			}
			if aux == "spares" || aux == "spare" {
				if m := spareRow.FindStringSubmatch(line); m != nil && m[2] == "INUSE" {
					inUse[m[1]] = true
				}
			}
			continue
		}
		m := statusRow.FindStringSubmatch(line)
		if m == nil || len(m[1])%2 != 0 || len(rows) > 0 && (len(m[1]) == 0 || len(m[1])/2 > rows[len(rows)-1].depth+1) {
			return nil, errMembers
		}
		rows = append(rows, memberRow{name: m[2], state: m[3], counters: strings.Join(strings.Fields(m[4]), " "), depth: len(m[1]) / 2})
	}
	if !matched || len(rows) < 2 || rows[0].name != pool || rows[0].depth != 0 {
		return nil, errMembers
	}
	for i := range rows {
		rows[i].inUse = inUse[rows[i].name]
	}
	return rows, nil
}

func device(s string) bool {
	return len(s) < 1024 && devicePath.MatchString(s) && path.Clean(s) == s && !strings.Contains(s, "..") && !strings.HasSuffix(s, " ")
}

// Membership keeps live health information separate from device identity.
type Membership struct {
	Leaves   []Leaf
	Notice   string
	Counters map[string]string // nonzero READ WRITE CKSUM by leaf GUID
}

func Members(ctx context.Context, r Runner, pool string) (Membership, error) {
	if !validPool(pool) {
		return Membership{}, errDenied
	}
	var trees [3][]memberRow
	for i, flag := range []string{"-P", "-g", "-LP"} {
		res, err := Poll(ctx, r, []string{"zpool", "status", flag, pool})
		if err != nil {
			return Membership{}, err
		}
		if res.Exit != 0 {
			return Membership{}, errMembers
		}
		trees[i], err = statusTree(pool, res.Stdout)
		if err != nil {
			return Membership{}, err
		}
		if len(trees[i]) != len(trees[0]) {
			return Membership{}, errMembers
		}
	}
	// Only -P and -LP name interior vdevs. Reject a transition between
	// the two views even when the indentation has not changed.
	for i, row := range trees[0] {
		if row.name != trees[2][i].name && (replacingName.MatchString(row.name) || replacingName.MatchString(trees[2][i].name)) {
			return Membership{}, errReplace
		}
	}
	// status pads NAME with spaces: the path and the resolved target
	// could each have lost trailing bytes. Require a second exact view.
	for i, flag := range []string{"-vHP", "-vHLP"} {
		res, err := Poll(ctx, r, []string{"zpool", "list", flag, pool})
		if err != nil {
			return Membership{}, err
		}
		if res.Exit != 0 || !sameNames(res.Stdout, trees[2*i]) {
			return Membership{}, errMembers
		}
	}
	return leaves(trees[0], trees[1], trees[2])
}

// In scripted verbose output the first row is the pool. Vdev rows
// begin with a tab and have NAME plus nine values. Never trim NAME.
func sameNames(raw []byte, rows []memberRow) bool {
	for i, row := range rows {
		line, rest, ok := bytes.Cut(raw, []byte{'\n'})
		if !ok {
			return false
		}
		raw = rest
		if i != 0 {
			if len(line) == 0 || line[0] != '\t' || bytes.Count(line, []byte{'\t'}) != 10 {
				return false
			}
			line = line[1:]
		}
		name, _, ok := bytes.Cut(line, []byte{'\t'})
		if !ok || string(name) != row.name {
			return false
		}
	}
	return len(raw) == 0 || raw[0] != '\t'
}

func leaves(names, ids, resolved []memberRow) (Membership, error) {
	out := Membership{Counters: make(map[string]string)}
	seen := make(map[string]bool)
	var ancestors []memberRow
	var reasons []string
	excluded := 0
	for i, row := range names {
		if ids[i].depth != row.depth || resolved[i].depth != row.depth || ids[i].state != row.state || resolved[i].state != row.state {
			return Membership{}, errors.New("pool layout changing: status views disagree")
		}
		ancestors = ancestors[:row.depth]
		if i+1 < len(names) && names[i+1].depth > row.depth {
			if row.name != resolved[i].name {
				return Membership{}, errMembers
			}
			ancestors = append(ancestors, row)
			continue
		}
		l := Leaf{row.name, ids[i].name, resolved[i].name}
		// Even a file, unsupported alias or inactive leaf can collide with a
		// candidate. Check all three identities before excluding anything.
		if seen[l.Path] || seen[l.GUID] || seen[l.Resolved] {
			return Membership{}, fmt.Errorf("%w: duplicate path, GUID or resolved device", errMembers)
		}
		seen[l.Path], seen[l.GUID], seen[l.Resolved] = true, true, true
		reason := exclusion(ancestors, row, l, row.inUse || ids[i].inUse || resolved[i].inUse)
		if reason != "" {
			excluded++
			if !slices.Contains(reasons, reason) {
				reasons = append(reasons, reason)
			}
			continue
		}
		if row.counters != "0 0 0" {
			out.Counters[l.GUID] = row.counters
		}
		out.Leaves = append(out.Leaves, l)
	}
	if len(out.Leaves) == 0 {
		return Membership{}, fmt.Errorf("all leaves excluded: %s", strings.Join(reasons, ", "))
	}
	if excluded > 0 {
		noun := "leaves"
		if len(out.Leaves) == 1 {
			noun = "leaf"
		}
		out.Notice = fmt.Sprintf("%d %s available · %d excluded: %s", len(out.Leaves), noun, excluded, strings.Join(reasons, ", "))
	}
	return out, nil
}

func exclusion(ancestors []memberRow, row memberRow, l Leaf, inUse bool) string {
	for i, a := range ancestors {
		// The pool name itself is not a vdev type. Only echo kernel group
		// names with a known grammar, never arbitrary paths or annotations.
		if i > 0 && spareName.MatchString(a.name) {
			reason := a.name + " in use"
			if i > 1 && groupName.MatchString(ancestors[i-1].name) {
				reason += " (" + ancestors[i-1].name + ")"
			}
			return reason
		}
		if i > 0 && replacingName.MatchString(a.name) {
			return a.name + " pending"
		}
		if a.state != "ONLINE" && a.state != "DEGRADED" {
			return a.state + " ancestor"
		}
	}
	switch {
	case inUse || spareName.MatchString(row.name):
		return "spare in use"
	case row.state != "ONLINE":
		return row.state
	case !validLabelLeaf(l):
		return "unsupported device or identity"
	}
	return ""
}
