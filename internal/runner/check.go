// Package runner is the only command execution boundary.
package runner

import (
	"errors"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Check checks an unprivileged invocation. Sudo is never inferred from argv.
func Check(argv []string) error { return check(argv, false) }

var errDenied = errors.New("command outside read-only allowlist")

func check(a []string, sudo bool) error {
	if len(a) < 2 || slices.ContainsFunc(a, func(s string) bool { return strings.ContainsAny(s, "\x00\r\n") }) {
		return errDenied
	}
	if a[0] == "sudo" {
		if !sudo || a[1] != "-n" || len(a) < 4 || !(a[2] == "zdb" || a[2] == "zfs" && a[3] == "diff") {
			return errDenied
		}
		a = a[2:]
	}
	switch a[0] {
	case "zfs":
		switch a[1] {
		case "version":
			if len(a) == 2 {
				return nil
			}
		case "diff":
			args := a[2:]
			for len(args) > 0 && flags(args[0], "FHt") {
				args = args[1:]
			}
			if len(args) < 1 || len(args) > 2 {
				return errDenied
			}
			for _, arg := range args {
				if !diffOperand.MatchString(arg) {
					return errDenied
				}
			}
			return nil
		case "list", "get", "userspace", "groupspace", "projectspace", "holds":
			return nil
		case "destroy":
			if len(a) == 4 && flags(a[2], "nvp") && strings.Contains(a[2], "n") && snapshot.MatchString(a[3]) {
				return nil
			}
		}
	case "zpool":
		switch a[1] {
		case "version":
			if len(a) == 2 {
				return nil
			}
		case "get":
			return nil
		case "list", "status", "iostat":
			// -c can execute scripts. Numeric operands can start interval loops.
			for _, arg := range a[2:] {
				if flags(arg, "HpvgoPLDTilqsyw") {
					continue
				}
				if _, err := strconv.ParseFloat(arg, 64); err == nil || !poolArg.MatchString(arg) {
					return errDenied
				}
			}
			return nil
		}
	case "zdb":
		for i, arg := range a[1:] {
			if !flags(arg, "bLsdDCP") && !(i > 0 && i == len(a)-2 && dataset.MatchString(arg)) {
				return errDenied
			}
		}
		return nil
	case "cat":
		if len(a) == 2 && kstat.MatchString(a[1]) && path.Clean(a[1]) == a[1] {
			return nil
		}
	case "sysctl":
		if len(a) == 3 && a[1] == "-q" && a[2] == "kstat.zfs.misc.arcstats" {
			return nil
		}
	}
	return errDenied
}

// Components may start with a space or dash. The complete operand always
// starts with the pool's letter and is passed as one argument.
const component = `[a-zA-Z0-9_.: -]+`
const pool = `[a-zA-Z]([a-zA-Z0-9_.: -]*[a-zA-Z0-9_.:-])?`
const ds = pool + `(/` + component + `)*`

// ValidDataset excludes flags, snapshot syntax and range delimiters.
func ValidDataset(name string) bool { return dataset.MatchString(name) }

var (
	kstat       = regexp.MustCompile(`^/proc/spl/kstat/zfs/([a-zA-Z0-9_.:-]+/)*[a-zA-Z0-9_.:-]+$`)
	dataset     = regexp.MustCompile(`^` + ds + `$`)
	diffOperand = regexp.MustCompile(`^` + ds + `(@` + component + `)?$`)
	snapshot    = regexp.MustCompile(`^` + ds + `@` + component + `(%` + component + `)?$`)
	poolArg     = regexp.MustCompile(`^` + pool + `(,[a-zA-Z0-9_.:-]+)*$`) // also -o column lists
)

func flags(arg, allowed string) bool {
	return len(arg) > 1 && arg[0] == '-' && strings.Trim(arg[1:], allowed) == ""
}
