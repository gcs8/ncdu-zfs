package zfs

import (
	"errors"
	"strings"
)

var errRecording = errors.New("recording contains ambiguous property rows; re-record with this version")

// The next printed native after each mutable string is fixed for these
// types in zfs_prop_t/zpool_prop_t (OpenZFS 2.1.14, 2.2.2 and 2.3.9).
// compatibility ends the 2.1 pool list; 2.2+ adds block cloning counters.
var afterText = map[string]string{
	"mountpoint": "sharenfs", "sharenfs": "checksum", "sharesmb": "refquota", "mlslabel": "sync",
	"context": "fscontext", "fscontext": "defcontext", "defcontext": "rootcontext", "rootcontext": "relatime", "keylocation": "keyformat",
	"altroot": "health", "bootfs": "delegation", "cachefile": "failmode", "comment": "expandsize", "compatibility": "bcloneused",
}

// Legacy data has no independent key query. Native text can only be followed
// by the next applicable native. User text ends the dataset; pool feature
// rows come *after* the pool user columns (including default "-" entries).
func followsText(prev, key, kind string) bool {
	if prev == "rootcontext" && kind == "volume" {
		return key == "redundant_metadata"
	}
	if prev == "compatibility" && strings.HasPrefix(key, "feature@") {
		return true
	}
	return afterText[prev] == key
}

// Only pre-split get-all recordings lack an explicit ordered key list.
// Keep the text boundary sticky across native keys: the apparent next
// native could itself be part of a multiline value.
type legacyOrder struct {
	name, header, kind, prev string
	sawText, user            bool
}

func (o *legacyOrder) accept(name, key, source, value string) bool {
	if afterText[o.prev] != "" && (o.name != name || !followsText(o.prev, key, o.kind)) {
		return false
	}
	if o.name != name {
		if o.sawText && name < o.name || source != "-" {
			return false
		}
		if key != "type" && key != "size" || o.header != "" && key != o.header {
			return false
		}
		*o = legacyOrder{name: name, header: key, kind: value}
		return true
	}
	user := textProperty(key) && strings.Contains(key, ":")
	feature := strings.HasPrefix(key, "feature@") || strings.HasPrefix(key, "unsupported@")
	if o.user && !user && !(o.header == "size" && feature) {
		return false
	}
	o.sawText = o.sawText || textProperty(key) && source != "-"
	o.user = o.user || user
	o.prev = key
	return true
}
