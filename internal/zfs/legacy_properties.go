package zfs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gcs8/ncdu-zfs/internal/model"
)

// Old recordings have neither separate text reads nor an independent key
// list. Only use these argv on replay. A recorded fallback has no operands:
// select from the original scope, never add a name from the property stream.
func (c Collector) legacyTargeted(ctx context.Context, names map[string]bool, list string) (propertyResult, error) {
	out := propertyResult{propertyMap{}, map[string]bool{}}
	read := func(cmd string, set map[string]bool, ch ...string) (propertyResult, error) {
		return collect(ctx, c, cmd+list, func(data []byte) (propertyResult, error) {
			requested := strings.Split(list, ",")
			if cmd == targetCmd {
				if p, e := parseProperties(data, set, requested); e == nil {
					return propertyResult{props: p}, nil
				}
			}
			return legacyProperties(data, set, nil, requested)
		}, ch...)
	}
	for _, ch := range chunkOperands(slices.Sorted(maps.Keys(names)), maxConcurrency) {
		set := map[string]bool{}
		for _, name := range ch {
			set[name] = true
		}
		r, err := read(targetCmd, set, ch...)
		if err != nil {
			if replayBackend(c.Runner).Has(strings.Fields(fullCmd + list)) {
				return read(fullCmd, names)
			}
			return propertyResult{}, err
		}
		maps.Copy(out.props, r.props)
		maps.Copy(out.withheld, r.withheld)
	}
	return out, nil
}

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

// After an open user value a type line alone cannot establish a new get-all
// block. Check the native schema in zfs_prop_t order, including omissions by
// type. '?' marks instance- or version-dependent fields. FreeBSD spells
// 'zoned' as 'jailed'. Explicit v0.4 lists have no such independent shape.
func fullBlock(keys []string, kind string) bool {
	const common = "primarycache secondarycache usedbysnapshots usedbydataset usedbychildren usedbyrefreservation logbias objsetid dedup mlslabel sync "
	const tail = "?receive_resume_token encryption keylocation keyformat pbkdf2iters ?encryptionroot ?keystatus "
	var order string
	switch kind {
	case "filesystem":
		order = "type creation used available referenced compressratio mounted ?origin quota reservation recordsize mountpoint sharenfs checksum compression atime devices exec setuid readonly zoned snapdir aclmode aclinherit createtxg canmount xattr copies version utf8only normalization casesensitivity vscan nbmand sharesmb refquota refreservation guid " + common +
			"dnodesize refcompressratio written logicalused logicalreferenced volmode filesystem_limit snapshot_limit filesystem_count snapshot_count snapdev acltype context fscontext defcontext rootcontext relatime redundant_metadata overlay " + tail + "special_small_blocks ?snapshots_changed ?prefetch ?direct ?longname"
	case "volume":
		order = "type creation used available referenced compressratio ?origin reservation volsize volblocksize checksum compression readonly createtxg copies refreservation guid " + common +
			"refcompressratio written logicalused logicalreferenced volmode snapshot_limit snapshot_count snapdev context fscontext defcontext rootcontext redundant_metadata " + tail + "?snapshots_changed ?prefetch ?volthreading"
	default:
		return false
	}
	for k := range strings.FieldsSeq(order) {
		key, optional := strings.CutPrefix(k, "?")
		if len(keys) > 0 && (keys[0] == key || key == "zoned" && keys[0] == "jailed") {
			keys = keys[1:]
		} else if !optional {
			return false
		}
	}
	// Vendor extensions can follow the last upstream native.
	return true
}

// One block per independently listed name. Never restart an earlier block
// or splice a native key into a user-property suffix. A duplicate can be a
// fake copy of the expected next row, so discard everything from the first
// free-form value in that case, not just the second occurrence.
func legacyProperties(data []byte, names map[string]bool, start propertyStart, requested []string) (propertyResult, error) {
	out := propertyResult{propertyMap{}, map[string]bool{}}
	var name, header, prev, previous string
	var p model.Properties
	var user, duplicate, afterUser bool
	var keys []string
	finish := func() {
		if p == nil {
			return
		}
		if afterUser && (requested != nil || duplicate || !fullBlock(keys, p["type"].Value)) {
			// In the unscoped v0.4 fallback a preceding label could contain
			// the entire requested block of an already destroyed dataset.
			delete(out.props, name)
			out.withheld[previous] = true
			maps.DeleteFunc(out.props[previous], func(k string, _ model.Property) bool { return textProperty(k) })
			return
		}
		if requested != nil && len(keys) != len(requested) {
			out.withheld[name] = true
		}
		if out.withheld[name] {
			unsafe := false
			for _, k := range keys {
				if textProperty(k) {
					unsafe = true
					delete(p, k)
				} else if duplicate && unsafe {
					delete(p, k)
				}
			}
		}
	}
	for raw := range strings.Lines(string(data)) {
		line := trimLine(raw)
		n, rest, _ := strings.Cut(line, "\t")
		k, rest, _ := strings.Cut(rest, "\t")
		s, v, ok := strings.Cut(rest, "\t")
		if !ok || !validPropertyNameBytes([]byte(k)) || !validSourceBytes([]byte(n), []byte(s)) {
			if name == "" {
				return propertyResult{}, errAmbiguousProperties
			}
			if p != nil && textProperty(prev) {
				a := p[prev]
				a.Value += "\n" + line
				p[prev] = a
			}
			continue
		}
		if header == "" {
			header = k
		}
		isHeader := k == header && s == "-" && (k == "type" || k == "size")
		listed := names[n] || start != nil && isHeader && !textProperty(prev) && start(n, k, v)
		newBlock := isHeader && n != name && (listed || requested != nil)
		if name == "" || newBlock && afterText[prev] == "" && (n > name || !textProperty(prev)) {
			if out.props[n] != nil && afterUser {
				out.withheld[name] = true
				duplicate = true
				continue
			}
			if !listed && requested == nil || out.props[n] != nil {
				return propertyResult{}, errAmbiguousProperties
			}
			open := textProperty(prev) && p != nil && p[prev].Source != "-" && header != "size"
			finish()
			afterUser = open
			previous, name, prev, user, duplicate, p = name, n, "", false, false, nil
			keys = keys[:0]
			if listed {
				p = make(model.Properties, max(len(requested), 72))
				out.props[n] = p
			}
		}
		if p == nil {
			continue
		}
		if n != name {
			if !textProperty(prev) && !out.withheld[name] && !afterUser {
				return propertyResult{}, errAmbiguousProperties
			}
			out.withheld[name] = true
			continue
		}
		if _, dup := p[k]; dup {
			if header != "type" && header != "size" {
				return propertyResult{}, errAmbiguousProperties
			}
			out.withheld[name] = true
			duplicate = true
			continue
		}
		if requested != nil {
			if len(keys) >= len(requested) || k != requested[len(keys)] {
				out.withheld[name] = true
				continue
			}
		} else {
			feature := strings.HasPrefix(k, "feature@") || strings.HasPrefix(k, "unsupported@")
			if afterText[prev] != "" && !followsText(prev, k, p["type"].Value) {
				out.withheld[name] = true
				continue
			}
			inUserSuffix := textProperty(prev) && strings.Contains(prev, ":")
			if (user || inUserSuffix && !textProperty(k)) && !(header == "size" && feature) {
				// A second user row has no independent delimiter. Warn in i;
				// report needs a warning only if a summary property was lost.
				out.withheld[name] = out.withheld[name] || !textProperty(k) || strings.Contains(","+uiProps+",", ","+k+",")
				continue
			}
			if textProperty(k) && strings.Contains(k, ":") {
				parent, inherited := strings.CutPrefix(s, "inherited from ")
				_, suspect := out.withheld[parent]
				a, found := out.props[parent][k]
				user = !inherited || !found || suspect || a.Value != v
			}
		}
		p[k] = model.Property{Source: s, Value: v}
		prev = k
		keys = append(keys, k)
	}
	finish()
	if len(out.props) == 0 && len(names) != 0 {
		return propertyResult{}, fmt.Errorf("%w: no matching blocks", errAmbiguousProperties)
	}
	return out, nil
}
