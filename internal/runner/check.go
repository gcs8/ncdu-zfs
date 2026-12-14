// Package runner is the only command execution boundary.
package runner

import (
	"errors"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Check checks an unprivileged invocation. Sudo is never inferred from argv.
func Check(argv []string) error {
	if len(argv) > 0 && argv[0] == "find" {
		return checkFind(argv)
	}
	return check(argv, false)
}

var errDenied = errors.New("command outside read-only allowlist")

func isCommandHistory(a []string) bool {
	if len(a) == 5 && a[0] == "sudo" && a[1] == "-n" {
		a = a[2:]
	}
	return len(a) == 3 && a[0] == "zpool" && a[1] == "history" && validPool(a[2])
}

// History is allowlisted only for a sealed stream. Never buffer, record or
// replay its raw stdout, even when called outside the evidence collector.
func checkBuffered(a []string, sudo bool) error {
	if isCommandHistory(a) {
		return errDenied
	}
	return check(a, sudo)
}

func check(a []string, sudo bool) error {
	if len(a) < 2 || slices.ContainsFunc(a, func(s string) bool { return strings.ContainsAny(s, "\x00\r\n") }) {
		return errDenied
	}
	if isCommandHistory(a) && (a[0] != "sudo" || sudo) {
		return nil
	}
	if a[0] == "sudo" {
		if !sudo || a[1] != "-n" || len(a) < 4 || !(a[2] == "test" || a[2] == "zdb" || a[2] == "zfs" && a[3] == "diff") {
			return errDenied
		}
		a = a[2:]
		// cachePath accepts arbitrary clean absolute paths. Confine sudo
		// probes under /etc to ZFS configuration, not system credentials.
		if a[0] == "test" && len(a) == 3 && (a[2] == "/etc" || strings.HasPrefix(a[2], "/etc/") && !strings.HasPrefix(a[2], "/etc/zfs/")) {
			return errDenied
		}
	}
	switch a[0] {
	case "uname":
		if len(a) == 2 && a[1] == "-s" {
			return nil
		}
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
		case "status":
			if len(a) == 4 && (a[2] == "-t" || a[2] == "-g" || a[2] == "-P" || a[2] == "-LP") && validPool(a[3]) {
				return nil
			}
			if len(a) == 2 || len(a) == 3 && validPool(a[2]) {
				return nil
			}
		case "iostat":
			if len(a) == 4 && a[2] == "-v" && validPool(a[3]) {
				return nil
			}
			// -y suppresses the lifetime sample. Both the interval and count
			// must be literal 1; omitting count or accepting 0 starts a loop.
			if len(a) == 6 && validPool(a[3]) && a[4] == "1" && a[5] == "1" {
				switch a[2] {
				case "-Hpvy", "-Hpvly", "-Hpvqy", "-Hpvwy", "-Hpvry":
					return nil
				}
			}
		case "list":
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
	case "test":
		if len(a) == 3 && (a[1] == "-f" || a[1] == "-s") && cachePath(a[2]) {
			return nil
		}
	case "zdb":
		// Without an explicit -U, OpenZFS 2.3 can silently scan /dev.
		if len(a) < 5 || a[1] != "-U" || !cachePath(a[2]) || !ValidDataset(a[len(a)-1]) {
			return errDenied
		}
		// Sensitive inspection templates require the separate streaming gate.
		if len(a) == 6 && a[3] == "-P" && a[4] == "-Lbbbs" && validPool(a[5]) {
			return nil
		}
	case "cat":
		if len(a) == 2 {
			rest, ok := strings.CutPrefix(a[1], "/proc/spl/kstat/zfs/")
			name, file, _ := strings.Cut(rest, "/")
			if ok && (rest == "arcstats" || validPool(name) && (file == "txgs" || file == "iostats")) {
				return nil
			}
		}
	case "sysctl":
		if len(a) == 3 && a[1] == "-q" {
			rest, ok := strings.CutPrefix(a[2], "kstat.zfs.")
			name, key, _ := strings.Cut(rest, ".")
			if ok && (rest == "misc.arcstats" || validPool(name) && (key == "txgs" || key == "misc.iostats")) {
				return nil
			}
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
	poolName    = regexp.MustCompile(`^` + pool + `$`)
	dataset     = regexp.MustCompile(`^` + ds + `$`)
	diffOperand = regexp.MustCompile(`^` + ds + `(@` + component + `)?$`)
	snapshot    = regexp.MustCompile(`^` + ds + `@` + component + `(%` + component + `)?$`)
	poolArg     = regexp.MustCompile(`^` + pool + `(,[a-zA-Z0-9_.:-]+)*$`) // also -o column lists
)

func validPool(name string) bool {
	_, err := strconv.ParseFloat(name, 64)
	return err != nil && poolName.MatchString(name)
}

// Shared by membership discovery and the streaming-only -l/-lu gate.
// Never admit these paths to buffered zdb execution via Check.
func validLabelLeaf(l Leaf) bool {
	return device(l.Path) && resolvedDisk.MatchString(l.Resolved) && decimalID(l.GUID)
}

func cachePath(file string) bool {
	if file == "/" || file == "/dev" || file == "/proc" || strings.HasPrefix(file, "/dev/") || strings.HasPrefix(file, "/proc/") {
		return false
	}
	return utf8.ValidString(file) && path.IsAbs(file) && path.Clean(file) == file && !strings.Contains(file, "..") &&
		strings.IndexFunc(file, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}

func flags(arg, allowed string) bool {
	return len(arg) > 1 && arg[0] == '-' && strings.Trim(arg[1:], allowed) == ""
}
