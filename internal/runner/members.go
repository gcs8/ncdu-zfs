package runner

import (
	"bytes"
	"context"
	"errors"
	"path"
	"regexp"
	"strings"
)

// Leaf is an exact kernel-reported member, never a typed path or a path
// extracted from a potentially stale cache. Resolved is used for comparison
// only: the argv always contains the literal -P spelling.
type Leaf struct{ Path, GUID, Resolved string }

// Partition links identify the partition itself, never a disk plus "-partN".
var devicePath = regexp.MustCompile(`^/dev/(?:` +
	`disk/by-partuuid/[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|` +
	`disk/by-partlabel/zfs-[0-9a-f]{16}|` +
	`(disk/by-id/|gptid/|mapper/)?[a-zA-Z0-9][a-zA-Z0-9._: +\-]*)$`)

// Anchor the whole row. A state word inside a path must not shorten it
// to a different device. Decline annotated or changing layouts.
var statusRow = regexp.MustCompile(`^\t( *)(\S(?:.*\S)?) +(?:ONLINE|DEGRADED) +[0-9.]+[KMGT]? +[0-9.]+[KMGT]? +[0-9.]+[KMGT]? *$`)
var resolvedDisk = regexp.MustCompile(`^/dev/((sd|vd|xvd|da|ada|nvd|vtbd)[a-z0-9]+(p[0-9]+)?|nvme[0-9]+n[0-9]+(p[0-9]+)?|dm-[0-9]+|gptid/[a-fA-F0-9-]+)$`)
var replacingRow = regexp.MustCompile(`^\t +replacing-[0-9]+ `)
var errMembers = errors.New("cannot verify pool membership")
var errChanging = errors.New("pool layout changing (resilver/replace); try after it completes")

type memberRow struct {
	name  string
	depth int
}

// Only consider the indentation-delimited config table for this pool. Pair
// paths with GUIDs and resolved names from the same ordered kernel tree.
func statusTree(pool string, raw []byte) ([]memberRow, error) {
	var rows []memberRow
	matched, config := false, false
table:
	for line := range strings.Lines(string(raw)) {
		line = strings.TrimSuffix(line, "\n")
		if !config {
			if p, ok := strings.CutPrefix(strings.TrimSpace(line), "pool: "); ok {
				if matched || p != pool {
					return nil, errMembers
				}
				matched = true
			}
			if strings.HasPrefix(strings.TrimSpace(line), "scan: resilver in progress") {
				return nil, errChanging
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
			break table
		}
		// A replacing vdev can have entirely ONLINE, unannotated children.
		if replacingRow.MatchString(line) || strings.HasSuffix(text, "(resilvering)") || strings.HasSuffix(text, "(awaiting resilver)") {
			return nil, errChanging
		}
		m := statusRow.FindStringSubmatch(line)
		if m == nil || len(m[1])%2 != 0 || len(rows) > 0 && (len(m[1]) == 0 || len(m[1])/2 > rows[len(rows)-1].depth+1) {
			return nil, errMembers
		}
		rows = append(rows, memberRow{m[2], len(m[1]) / 2})
	}
	if !matched || len(rows) < 2 || rows[0].name != pool || rows[0].depth != 0 {
		return nil, errMembers
	}
	return rows, nil
}

func device(s string) bool {
	return len(s) < 1024 && devicePath.MatchString(s) && path.Clean(s) == s && !strings.Contains(s, "..") && !strings.HasSuffix(s, " ")
}

func Members(ctx context.Context, r Runner, pool string) ([]Leaf, error) {
	if !validPool(pool) {
		return nil, errDenied
	}
	var trees [3][]memberRow
	for i, flag := range []string{"-P", "-g", "-LP"} {
		res, err := Poll(ctx, r, []string{"zpool", "status", flag, pool})
		if err != nil {
			return nil, err
		}
		if res.Exit != 0 {
			return nil, errMembers
		}
		trees[i], err = statusTree(pool, res.Stdout)
		if err != nil {
			return nil, err
		}
		if len(trees[i]) != len(trees[0]) {
			return nil, errMembers
		}
	}
	// status pads NAME with spaces: the path and the resolved target
	// could each have lost trailing bytes. Require a second exact view.
	for i, flag := range []string{"-vHP", "-vHLP"} {
		res, err := Poll(ctx, r, []string{"zpool", "list", flag, pool})
		if err != nil {
			return nil, err
		}
		if res.Exit != 0 || !sameNames(res.Stdout, trees[2*i]) {
			return nil, errMembers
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

func leaves(names, ids, resolved []memberRow) ([]Leaf, error) {
	var out []Leaf
	seen := make(map[string]bool)
	for i, row := range names {
		if ids[i].depth != row.depth || resolved[i].depth != row.depth {
			return nil, errMembers
		}
		if i == 0 || i+1 < len(names) && names[i+1].depth > row.depth {
			continue
		}
		l := Leaf{row.name, ids[i].name, resolved[i].name}
		if !validLabelLeaf(l) {
			continue
		}
		if seen[l.Path] || seen[l.GUID] || seen[l.Resolved] {
			return nil, errMembers
		}
		seen[l.Path], seen[l.GUID], seen[l.Resolved] = true, true, true
		out = append(out, l)
	}
	if len(out) == 0 {
		return nil, errMembers
	}
	return out, nil
}
