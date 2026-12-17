# ncdu-zfs design

`ncdu-zfs` is an ncdu-style terminal browser for ZFS. It answers the questions
`zfs list` makes hard: where pool space actually went, which snapshots hold it,
how many snapshots you would have to destroy to get real space back, how well
data compresses, how much metadata a pool carries and what a special vdev
would need to hold it.

It is a **read-only** tool. It never changes pool or dataset state.

[On-disk evidence](docs/ONDISK.md) catalogs the structures and proposed
views. It does not expand the current command allowlist.

The [F2 setup screen](docs/ONDISK.md#advanced-mode-and-setup-screen)
writes `~/.config/ncdu-zfs/config` by default, only on explicit Save. This is the only
persistent application state besides local caches and explicitly requested
recordings (`--record`). No configuration is written on an SSH peer. `i`
opens an [info overlay](docs/ONDISK.md#block-inspector), never a traversal.
Advanced mode and live meters do not grant zdb consent. The [cache checks](internal/zfs/zdb_collect.go) require an explicit `-U` path.
MOS ZAP, history, intent-log and detailed object modes refuse
raw `--record` before launch. Their stdout can contain checksum salts, ioctl
payloads, xattr values and symlink targets.

## Targets

| Platform | ZFS | Notes |
| --- | --- | --- |
| TrueNAS SCALE, generic Linux | OpenZFS 2.1 – 2.4 | `/proc/spl/kstat/zfs/arcstats` |
| TrueNAS CORE, FreeBSD 13/14 | OpenZFS 2.1 – 2.2 (FreeBSD base or ports) | `sysctl -q kstat.zfs.misc.arcstats` |
| OSNEXUS QuantaStor 6/7 (Ubuntu) | `zfs-2.3.9+qs` observed | GUID pool/dataset names; friendly names in user props |

One static Go binary per OS/arch (`CGO_ENABLED=0`), `linux/amd64`,
`linux/arm64`, `freebsd/amd64`. No libzfs linkage: inventory queries use the installed
`zfs` and `zpool` tools, with `-H -p` where supported (scripted output,
exact bytes) and `LC_ALL=C`. See [all query families](docs/REFERENCE.md#commands-ncdu-zfs-runs). Do not depend on `-j` JSON output (2.3+ only).

## Safety contract (hard boundary)

All external commands go through one `Runner`. The runner enforces an
allowlist **before** executing anything; a rejected argv is a programming
error and returns an error without running.

Allowed forms (some have no current caller):

- `zfs list`, `zfs get`, `zfs version`, `zfs userspace|groupspace|projectspace`,
  `zfs holds`, `zfs diff`.
- `zfs destroy` **only** when a single-dash flag cluster before the target
  contains `n` (dry run) and the argv contains no other subcommand-like
  arguments. The collector generates `-nvp` followed by one snapshot or
  a range such as `pool/ds@a%b`.
- `zpool history POOL` only, or `sudo -n zpool history POOL` with
  `--sudo`. Require one validated pool and a sealed streaming plan. No
  flags, dataset arguments, buffered execution, recording or replay.
- `zpool list`, `zpool get`, `zpool status`, `zpool version`. For meters
  allow `zpool status -t P` and only `zpool iostat FLAGS P 1 1` with
  `-Hpvy`, `-Hpvly`, `-Hpvqy`, `-Hpvry` or `-Hpvwy`. These skip the first
  report and exit after one interval. Keep the original `iostat -v P`
  one-shot. No script flags, arbitrary counts or interval loops.
- `zdb` uses fixed templates: filtered `-P -Lbbbs POOL`,
  plus [streaming evidence](#pool-evidence-boundary), the
  [dataset census](#dataset-census-boundary) and
  [metadata placement](docs/INSPECTION.md#metadata-placement).
  Require leading `-U` with a
  clean absolute cache file path other than `/` and outside `/dev` and `/proc`.
  Require `test -f PATH` and `test -s PATH` before planning zdb, with the
  same privilege as zdb. Only `--sudo` permits `sudo -n test -f PATH` and
  `sudo -n test -s PATH`. Under `/etc/`, privileged tests are confined to
  `/etc/zfs/`. The probes use ordinary non-PTY SSH, never a zdb traversal
  or a fallback to discovery. Keep pool property reads unprivileged.
  No `-e` discovery, `-F`/`-X` recovery or `-R` raw reads. zdb is **opt-in**: the
  UI shows the exact command and an estimate warning and only runs it after an
  explicit key press; results are cached.
- `uname -s` and the two fixed `find` templates below, only for explicit
  streaming scans. No arbitrary predicates, commands, flags or sudo.
  The exact `-path` predicate prunes only the mount root's `.zfs`.
- `sysctl -q` only for `kstat.zfs.misc.arcstats`, `kstat.zfs.P.txgs` and
  `kstat.zfs.P.misc.iostats` (FreeBSD). Linux `cat` only for `arcstats`,
  `P/txgs` and `P/iostats` under `/proc/spl/kstat/zfs/`. P is one validated
  pool name, never a path or option. Reject dotted sysctl components.
- [Live meters](README.md#live-meters-l) require both F2 gates. One visible
  feed at a time, 1–60 seconds, bounded samples, no background inventory.
  Status, histograms and interval I/O have [longer minimum periods](docs/REFERENCE.md#meters).

Unit tests cover the allowlist. The user can copy a clearly labelled
manual destroy command, but the tool never executes it.

## Pool evidence boundary

Pool evidence uses a streaming-only runner separate from ordinary buffered `Run`.
Prefix every zdb inspection with `zdb -U CACHE -P` (optional leading `sudo -n`
only when explicitly enabled). Use the same cache resolver as pool metadata. `CACHE`
is a clean absolute path, with `-`/empty mapped to `/etc/zfs/zpool.cache`.
Require `test -f` and `test -s` on the inspected host, never `-e` or `-p`.
No device enumeration on a cold panel. Only these complete suffixes exist:

- `-C P` (the printed **MOS Configuration**, not the host cache contents;
  [the separate cached-config branch needs repeated C](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/cmd/zdb/zdb.c#L8538-L8547)).
- `-u P`, not `-ku`, rewind or checkpoint access.
- `-l L` and `-lu L` on one data member only.
- [Intent and history](#intent-and-history-boundary): `-i D`, then `-ii D`; separately `-h P`.
- [Sharing](#sharing-boundary): `-D P`, `-DD P`; also `-T P`, `-TT P` on 2.2/2.3.
- `-m P`, `-mm P` or [separately confirmed `-mmm P VDEVID`](#single-vdev-reconstruction).
  No pool-wide `-mmm`, uppercase group switch, extra operands, `-L`,
  `-mmmm`, or `--allocated-map`.
- `-dddd P 1`, then `-dddd P READ WRITE [ENABLE_TXG]`. No arbitrary ID,
  range or address. IDs are canonical, distinct decimals obtained from
  `features_for_read`, `features_for_write`, and optional `feature_enabled_txg`
  in that pool's live object directory. Reject an unexpected ID, type,
  entry count, duplicate key, unknown feature GUID or unsupported ZAP layout.
  The second plan needs another confirmation. Disk caches cannot mint IDs.

Re-read the pool GUID and cache before and after each operation. For a
label plan, read **that pool’s** `zpool status -P P`, `-g P` and `-LP P`.
Pair the path with its GUID and resolved spelling in matching kernel trees.
The status NAME column is padded. Cross-check both spellings, in order,
against the untrimmed tab fields from `zpool list -vHP P` and `-vHLP P`.
A trailing space, layout mismatch or unsupported row blocks the read.
The only new status spelling is `-LP`. Only ordinary data leaves in
reviewed `/dev` layouts are eligible. Never accept user-entered paths, file
vdevs, globs, relative components, ambiguous rows, or auxiliary devices.
Check path, GUID and resolved-device uniqueness across **all** data leaves
before filtering, including unsupported paths and offline members. Match
state and indentation in all three status views. Only select ONLINE leaves
with ONLINE or DEGRADED ancestors. Show nonzero READ, WRITE and CKSUM
counters without treating them as a different identity.

An active or pending resilver or rebuild anywhere blocks the whole pool.
Scan auxiliary sections for these markers and `replacing-N` too, but never
count auxiliary rows as data leaves. A completed scan alone is not a veto.
Exclude both sides of a data `spare-N` or `replacing-N` subtree, including
distributed spares, even if both children are ONLINE. A spare can remain
INUSE after resilvering. Show how many leaves remain and why others were
excluded. If none qualify, explain why instead of offering a read.

Linux links must resolve to an admitted disk or partition. In addition to
by-id and mapper, accept `/dev/disk/by-partuuid/` plus lowercase hex in
8-4-4-4-12 groups, as reported by TrueNAS SCALE 25.10. Linux udev uses
`ID_PART_ENTRY_UUID` for this link. Reject all `by-partlabel` links, even
`zfs-` followed by 16 hex digits: partition names are user-settable and
need not be unique. A hot-plugged disk can redirect an existing link.

On OpenZFS 2.1.14, 2.2.2 and 2.3.9, `cmd/zpool/zpool_vdev.c` retains the
supplied path. Linux `zfs_append_partition` adds `-part1` to whole-disk
`/dev/disk/` links, not to links already naming partitions. `zpool_vdev_name`
uses `realpath` for `-L` but can fall back to the input if resolution fails.
An unresolved partition link is not an admitted `-LP` target. But `-LP`
cannot detect a pre-existing symlink collision: a cloned GPT can duplicate
a PARTUUID, and both resolved views can agree on the wrong disk. After the
open, `configSection.valid` in `internal/zfs/evidence.go` requires the pool
name and `pool_guid`, the selected `-g` leaf `guid`, a disk node with that
GUID and a matching `top_guid`. These checks reject unrelated labels, not
a clone carrying the same ZFS identities. They cannot prevent the initial
I/O.

The Linux import search list is not an identity check. Skip arbitrary
partition labels, by-uuid (filesystem or pool identity, not a unique leaf),
by-path (physical location) and by-vdev (site aliases from `69-vdev.rules`
and `vdev_id`). Keep FreeBSD GPT IDs and conventional disk partitions, not
`/dev/diskid/` or `/dev/gpt/`: GEOM providers need not resolve to a separate
disk path and we have no qualified `-LP` mapping for those names.

Use the original `-P` spelling only. Revalidate on confirmation, again in
the runner before launch and after capture; reject drift rather than follow
a replacement. This cannot lock the kernel or pin the fd a separate zdb
process will open.

`dump_label` uses `open64(path, O_RDONLY)` and `pread64` on each source line:
[2.1.14: 4755–4797](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/cmd/zdb/zdb.c#L4755-L4797),
[2.2.2: 5197–5242](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/cmd/zdb/zdb.c#L5197-L5242),
[2.3.9: 5412–5457](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/cmd/zdb/zdb.c#L5412-L5457).
An open can still cause device I/O and Linux block-device cache invalidation
(`zfs_dev_flush`); read-only means no intended pool mutation. The label
printer groups identical copies. 2.1 does not emit the later checksum warning;
2.2/2.3 can report `Bad label cksum` on a printed header. Display that warning,
never infer that every suppressed copy passed verification. Require disjoint
coverage of labels 0–3. Unknown or incomplete structural records are errors.

### MOS versus live topology

A single `-C` unpacks the MOS config object. The sync path writes spare
and L2ARC lists to their own objects (`DMU_POOL_SPARES`, `DMU_POOL_L2CACHE`).
`spa_get_stats` adds them to the live tree used by `zpool`; this is not the
packed nvlist that `dump_config` prints. A data label contains its top-level
subtree. If a producer includes `spares[i]` or `l2cache[i]` arrays beside
`children[i]`, ignore only those auxiliary subtrees. Active `dspare` leaves
remain part of the data tree. Explicit zero ashift is valid only for
non-allocating top-level `hole` or `indirect` slots.

|Upstream|MOS printer|Root write|Separate auxiliary writes / keys|Live stats|Data label and subtree|
|---|---|---|---|---|---|
|2.1.14|[zdb.c:3900–3919](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/cmd/zdb/zdb.c#L3900-L3919)|[spa.c:8681–8697](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/module/zfs/spa.c#L8681-L8697)|[spa.c:9095–9099](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/module/zfs/spa.c#L9095-L9099) [dmu.h:370–374](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/include/sys/dmu.h#L370-L374)|[spa.c:5494–5534](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/module/zfs/spa.c#L5494-L5534)|[vdev_label.c:1791–1798](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/module/zfs/vdev_label.c#L1791-L1798) [spa_config.c:484–521](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/module/zfs/spa_config.c#L484-L521)|
|2.2.2|[zdb.c:4224–4243](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/cmd/zdb/zdb.c#L4224-L4243)|[spa.c:8839–8855](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/module/zfs/spa.c#L8839-L8855)|[spa.c:9259–9263](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/module/zfs/spa.c#L9259-L9263) [dmu.h:371–375](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/include/sys/dmu.h#L371-L375)|[spa.c:5626–5666](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/module/zfs/spa.c#L5626-L5666)|[vdev_label.c:1837–1844](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/module/zfs/vdev_label.c#L1837-L1844) [spa_config.c:487–524](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/module/zfs/spa_config.c#L487-L524)|
|2.3.9|[zdb.c:4435–4454](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/cmd/zdb/zdb.c#L4435-L4454)|[spa.c:10117–10133](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/module/zfs/spa.c#L10117-L10133)|[spa.c:10548–10552](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/module/zfs/spa.c#L10548-L10552) [dmu.h:393–397](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/include/sys/dmu.h#L393-L397)|[spa.c:6633–6673](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/module/zfs/spa.c#L6633-L6673)|[vdev_label.c:1939–1946](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/module/zfs/vdev_label.c#L1939-L1946) [spa_config.c:490–527](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/module/zfs/spa_config.c#L490-L527)|

### Disclosure and storage

| Source fields | Handling |
| --- | --- |
| Inspected host, pool name and GUID, device path, cache path, literal argv | Required for identity/confirmation. Display locally, including the exact path in the command. Cache key hashes host, source build, GUID, mode, arguments and selected member identity. No cached command or device path in these inspection snapshots. The separate pool metadata header below keeps its invocation for the report. |
| Hostname/hostid in zdb, path, devid, serial, physical path, raw nvlist | Drop. The ordinary kernel inventory/status views still show their own device names. |
| Config TXG, vdev kind/ID/GUID/depth, reported ashift, creation TXG, parity, ASIZE, DTL object and removing marker | Typed private snapshot. Show the tree separately from kernel data; never join by row position. Missing leaf ashift is not inherited from a pool default. An indirect vdev is not proof of current physical placement. |
| Label copy group, config TXG and reported bad checksum; ring slot, copies, TXG, timestamp, MMP delay/mask, checkpoint TXG and optional RAIDZ reflow state | Typed snapshot. Show selected and ring observations separately. Validate but do not display `guid_sum` as a pool GUID. |
| MOS feature IDs, reviewed GUIDs, read/write refcounts and enable TXGs | Only typed numbers and known feature identifiers. Retain the source object IDs as provenance, never as authority to execute. |
| Pool metadata (`-P -Lbbbs`) | Retain only aggregate counters, known class and type labels, levels and size buckets. Drop device statistics, progress, object IDs, addresses and unrecognized text. The same allowlist applies to `--record` and the metadata cache. |
| `org.illumos:checksum_salt`, ZAP salts, cryptographic material, BP/DVA text, unknown directory values and diagnostics | Discard at ingress. No raw stdout, stderr, merged PTY tail, record, log or cache entry. A bounded line scratch buffer is cleared after consumption. |

Except for the log, sharing, allocator and dataset census limits below, use a 30-second maximum inspection,
4 MiB stdout and 64 KiB line limit.
Use a dedicated SSH watchdog or sudo PTY for cancellation. Each streaming
inspection refuses recording and replay before launch. Typed snapshots use
the same private cache directory as pool metadata, 0600 exclusive temporary file and atomic
rename. Failed or incomplete reads never replace good evidence. The version
comparison covers upstream 2.1.14, 2.2.2 and 2.3.9, not every vendor patch.

### Intent and history boundary

`E` offers four streaming-only log actions, never meters. Each requires its
own fully visible plan and two Enter presses. Recheck the host/backend,
ZFS build, pool GUID and (for zdb) cache path at plan time and around the read.
For a dataset also check the name, GUID, objset ID and type. Refuse
record/replay and cacheless zdb access. No `-iii`, `-hh`, aliases or `-v`.

| Read | Time ceiling | Stream | Line before trimming | Records |
| --- | ---: | ---: | ---: | --- |
| `-i`, `-ii` | 30 s | 4 MiB | 4 KiB | Refuse over 16,384 |
| `H`: `zpool history P` | 60 s | 64 MiB | 4 KiB | 1,000,000 lines including framing; list newest 16,384 events |
| `I`: `-h P` | 60 s | 64 MiB | 4 KiB | Summarize all, list newest 16,384 |

The smaller timeout wins: `--timeout` (default 30 s) for `H`,
`--zdb-timeout` for zdb. These limits do not bound source
I/O or memory. Discard incomplete reads without showing partial totals or
replacing the previous private snapshot. The sanitized cache still has a
4 MiB ceiling per source. `commands-v1` and `logs-v3` isolate the two
history views from each other and prior history caches. Intent-log keys
are unchanged. Ticket expiry gates planning, refresh and dispatch only,
never the post-read identity and version checks.

* `z`: `-i D` on a filesystem or volume (`P/` for the root, never bare
  `P`). Match the dataset header even if the log BP is a hole. Keep the
  creation TXG, claim TXG, block and record claim sequences, replay
  sequence and flags when printed. A hole says nothing about past writes.
* `Z`: `-ii D` requires a live `-i` on the same source within five minutes.
  Reject changed headers. The record printer already emits type, length,
  TXG and sequence at this level. Check increasing sequences and reconcile
  counts against the ordered nonzero histogram, then keep only the totals
  by type. 2.1 stops at `TX_WRITE2`; 2.2 and 2.3 add four types through
  `TX_CLONE_RANGE`. A checkpoint can suppress parsing. zdb ignores the
  return from `zil_parse`: printed counts need not cover the whole chain.
* `H`: `zpool history P` runs as the login user unless `--sudo` selects
  `sudo -n` up front. Never escalate on failure or print stderr. Require
  the exact `History for 'P':` header, then a host timestamp and nonempty
  command per line. Accept a final blank separator. Only match a fixed
  verb for the printed tool (`zpool` or `zfs`); otherwise use `other`.
  Discard command text immediately. No TXG or zdb cache dependency.
* `I` from the `H` plan or result: `-h P` projects the host wall clock
  (zone unknown), optional TXG and a fixed event category. 2.1 prints dated commands and legacy internal
  events only. 2.2 and 2.3 add named events and ioctl records. Their
  printers allow missing times, but the writers timestamp records.
  Require a date on every event, including cached events, to reject
  unframed continuations. Consume indented input/output nvlists only
  inside the matching ioctl. Never keep command strings, names, values,
  errno or nvlist data. Count all printed events and each fixed category,
  keeping first and last times and first and last available TXGs in print
  order, not clock order. A circular buffer holds only the newest events.
  Say how many older events the list omits. Unknown events map to `other`;
  ambiguous framing fails the read. Strings are unescaped: a newline can
  mimic another event. zdb may skip records, and `-h` gives neither wrap
  state nor the lost-record counter. Treat this
  as a view of printed lines, not a complete or authenticated audit trail.

Both sources use the same ring and whole-stream summaries. Remote reads
use a dedicated SSH connection with an EOF watchdog or, with `--sudo`,
a controlling PTY. The two commands never fall back to each other.

On a large TrueNAS SCALE 25.10 / OpenZFS 2.3.9 pool, `zpool history`
printed 18,613,427 bytes in 169,820 lines in 5 s. The limits leave room
for longer command streams and slower SSH links without moving gigabytes.
`zdb -h` took 29 s locally for 1,100,695,664 bytes, 35,167,380 lines and
1,108,504 dated events. Roughly 34 million lines were indented ioctl data.
The old 256 MiB ceiling took 71 s to reach over SSH. `zpool history -i`
also printed 1,102,286,614 bytes (35,353,120 lines); `-il` printed about
1.13 GB. Neither is an allowed alternative. Charge skipped bodies against
the 64 MiB limit so the internal view fails early on such pools.

| OpenZFS | ZIL printers | Increasing sequence | History printer |
| --- | --- | --- | --- |
| 2.1.14 | [zdb_il.c](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/cmd/zdb/zdb_il.c#L286-L432) | [zil.c](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/module/zfs/zil.c#L431) | [zdb.c](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/cmd/zdb/zdb.c#L2090-L2166) |
| 2.2.2 | [zdb_il.c](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/cmd/zdb/zdb_il.c#L334-L485) | [zil.c](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/module/zfs/zil.c#L535) | [zdb.c](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/cmd/zdb/zdb.c#L2217-L2333) |
| 2.3.9 | [zdb_il.c](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/cmd/zdb/zdb_il.c#L386-L542) | [zil.c](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/module/zfs/zil.c#L561) | [zdb.c](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/cmd/zdb/zdb.c#L2361-L2477) |

### Sharing boundary

`E` displays `dedupratio`, `bcloneused`, `bclonesaved` and `bcloneratio`
from the existing `zpool get -Hp ... all` inventory. There are no additional
property queries for sharing. The selected dataset's referenced and inclusive
compression rows come from `zfs get ... all`. Do not apportion pool savings.

Only `zdb -U CACHE -P` with one of the following complete suffixes crosses
the streaming inspection boundary. Each needs its own preview and double
confirmation. The normal sudo, timeout, cancellation, GUID and cache checks
apply. Compare the inventory build with `zfs version` before and after the
read. Reject unknown release families and unrecognized output. No buffered
`-D`, Record, Replay, alternate paths or additional operands.

- `-D P` on 2.1, 2.2 or 2.3: class and ratio summary. Require a valid
  inventory dedupratio. Even 1.00x does **not** bound table size. On 2.3
  require `dedup_table_size` and refuse any sharing read above 32 MiB:
  opening the pool can load fast-dedup logs even for a BRT query. On
  older versions there is no such cheap measurement. `-D` reads object
  statistics, not entries. It is the explicit preflight, never automatic.
- `-DD P`: aggregate histogram only. Require a successful, nonempty live
  `-D` from the same query and backend in the last five minutes. Recheck
  expiry at dispatch, not after the read. Recheck pool identity, cache,
  version and size limits on the response. Reject over 65,536
  ZAP plus log entries, 32 MiB disk plus log length, or 32 MiB fill.
  Charge each legacy size conservatively as `(truncated + 1) * entries`
  **only for admission**, checking before multiplication. Never display
  this as a measured total. The 2.3 printer supplies total bytes instead.
  Fill means fill count times data block size, not measured RAM. Log
  records can supersede ZAP values. Do not sum them to infer unique data.
- `-T P` and `-TT P` on 2.2 and 2.3 only. Require contiguous vdev ordinals,
  at most 256, and reconcile reported used and saved with the pool summary
  at `-TT`. Explicit empty vdev slots have no measured counters. There is
  no footer or advertised slot count to detect a missing trailing empty slot.

No `-DDD` (optional age walk), four or more D's (entries), `-S`, or three
or more T's (addresses on 2.2). At `-D` even a summary can contain a log
checkpoint key. Validate that line only in bounded scratch, then discard it.
Never retain raw checksums, addresses, object IDs or arbitrary text. Require
ordered checksum and class records, paired logs, the fixed histogram header,
ascending power-of-two bucket floors, Total and the final ratio for nonempty
aggregates.
`libzutil` prints **rounded binary units even with -P**. Preserve those tokens
without rescaling. Zero-block buckets are not printed. Missing classes are
not observations of zero. Cache only typed results (128 KiB maximum), keyed
by host, build, GUID and exact argv. Cached data cannot authorize a read.

**Measurements and product limits.** The Linux 2.2.2 lab at 65,536 entries
produced 220 B at `-D` and 848 B at `-DD` in 1.49 s and 1.48 s (26,936 and
27,776 KiB peak RSS). The conservative disk and fill charges were 15,511,552
and 10,604,544 B. The two 32 MiB ceilings leave more than 2x headroom at
that tested count. One additional entry blocked `-DD`. CORE 2.1.14 with
256 entries produced 771 B at `-DD` in 1.59 s (42,480 KiB RSS). The
2.2.2 `-TT` fixture had one vdev and 64 references. A 64 KiB stdout cap
allows 256 bytes per vdev on average including the header, or all 64 DDT
buckets with class and log headers. Limit each line to 256 bytes during
reads and each invocation to 30 seconds. These limits constrain the reader,
not pool-open I/O or source memory. Active pools can change during a read.

**Producer references.** Paths below are relative to the matching upstream
`zfs-` tag, not the appliance patch level. The 2.1.14 and 2.2.2 fixtures
are lab captures with trailing whitespace stripped. The populated 2.3.9
FDT example is synthetic, derived from the printer, not appliance evidence.

| Version | `cmd/zdb/zdb.c` | Histogram (`lib/libzutil`) | Object names and classes (`module/zfs`) | Inventory (`lib/libzfs/libzfs_pool.c`) |
| --- | --- | --- | --- | --- |
| 2.1.14 | ratios 1929–1947, per-entry 1951–1985, empty/aggregate 2004–2038; no T at 8345–8347 | `zutil_pool.c:35–97`, `zutil_nicenum.c:61–185` | `ddt.c:53–57,253–258`, `ddt_zap.c:159`, `zio_checksum.c:177–198` | 389–397 |
| 2.2.2 | ratios 1989–2008, per-entry 2011–2045, empty/aggregate 2064–2095, BRT 2098–2144, exact numbers 998–1013 | `zutil_pool.c:35–97`, `zutil_nicenum.c:61–185` | `ddt.c:54–58,254–259`, `ddt_zap.c:159`, `zio_checksum.c:177–201`, `brt.c:1063–1093` | 343–350,386–396 |
| 2.3.9 | ratios 1994–2013, paired logs/checkpoint 2016–2065, totals 2078–2111, headers 2130–2165, empty/aggregate and age walk 2168–2200, BRT 2221–2261, exact numbers 931–946 | `zutil_pool.c:37–99`, `zutil_nicenum.c:62–186` | `ddt.c:293–310,625–630,1499–1564`, `ddt_zap.c:249`, `zio_checksum.c:184–208`, `brt.c:900–938` | 379–388,424–434 |

Name templates: `include/sys/dmu.h` lines 376, 377, 399–402 respectively.
For 2.3.9 see `include/sys/ddt.h:46–48`, `include/sys/ddt_impl.h:122–123`,
`module/zfs/ddt_log.c:646–678` for log roles, `module/zfs/spa.c:444–454`
and `module/zfs/ddt_stats.c:183–281` for table size and log accounting.

- **Log pairs (2.3.9).** `cmd/zdb/zdb.c:2016–2051` prints both slots.
  A quota refusal or pruned-block clone can leave a newly configured
  table empty (`module/zfs/ddt.c:1163–1169,1298–1305,2502–2529`,
  `brt.c:1253–1256`). Sync creates the directory even with no entries,
  but skips log creation and the empty-table teardown (`ddt.c:2352–2362,
  2253–2257,2095–2096,2200–2204`). Missing objects leave the initial
  slots intact (`ddt_log.c:549–550,749–760`). Accept two zero objects only
  with no classes, counters or checkpoint and only slot 1 FLUSHING.
  `module/zfs/ddt_log.c:135–139,194–200` creates
  both objects at first append, not one per swap. Lines 749–760 set one
  FLUSHING role before use, 427–430 and 477–491 preserve or exchange it,
  and 669–677 verify it on load. Skipping a flush (`ddt.c:2077–2082`)
  cannot explain a missing peer or two active logs. Reject both shapes.
- **Empty aggregate with pending deletes (2.3.9).** `ddt.c:1332–1347,
  1950–1955,2251–2292` removes the old histogram contribution before
  the ZAP key disappears. `ddt_log.c:736–738` rebuilds log statistics,
  but `ddt_stats.c:113–125,254–281` skips zero-reference keys.
  `cmd/zdb/zdb.c:2093–2104,2160–2181` can therefore print ZAP and log
  counts before `All DDTs are empty`. Each remaining ZAP key needs a
  covering log entry in that table. Show the unflushed footprint, not
  savings. An empty aggregate never authorizes a histogram.

### Single-vdev reconstruction

Only a **current cached** `-m` or `-mm` summary can authorize a separate
`zdb -U CACHE -P -mmm POOL VDEVID`. Select a top-level row, never type a
path, name, GUID or selector. Upstream parses trailing operands with
`strtoull(..., 0)`: emit one unsigned decimal ID, no leading zeroes except
`0` itself. One operand changes the bounds to `[id, id+1)`; further operands
would select individual slabs and are not admitted.

| zdb.c | Operand parsing | Vdev selection |
| --- | --- | --- |
| 2.1.14 | [numeric operands](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/cmd/zdb/zdb.c#L8794-L8804) | [one top-level ID](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/cmd/zdb/zdb.c#L1850-L1873) |
| 2.2.2 | [numeric operands](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/cmd/zdb/zdb.c#L9453-L9463) | [one top-level ID](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/cmd/zdb/zdb.c#L1910-L1933) |
| 2.3.9 | [numeric operands](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/cmd/zdb/zdb.c#L9967-L9977) | [one top-level ID](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/cmd/zdb/zdb.c#L1913-L1936) |

A summary must be from this inventory refresh, at most five minutes old,
with matching host, source build, pool name and GUID, explicit cachefile
and privilege mode. A disk cache is still viewable when older. Re-read the
typed summary before dispatch and reject a missing row, changed capture,
empty member, overflowing sum, **more than 4,096 slabs or more than 512 MiB
of `smp_length`**. Equality is allowed. Show both estimates and the exact
command before the two confirmations. Recheck pool identity and cache as
for other inspections. The response and typed cache must contain just the
selected ID and matching slab count; pool-wide log statistics are separate.

The limits constrain different costs. At 4,096 slabs, 64 MiB allows 16 KiB
per slab before log and indirect overhead. Observed summary and reconstructed
outputs were much smaller per slab. The independent 512 MiB budget bounds
estimated sequential map reads, including on a small but fragmented vdev.
`-mmm` loads and unloads one tree at a time, but can prefetch each complete
map. Pool-open RAM, log reads and live changes remain outside that estimate;
concurrent condensation can abort zdb. Keep stream limits and cancellation
independent. No automatic fallback or retry.

### Allocator limits

All three modes use the existing streaming-only gate and explicit cache.
Even `-m` includes pool-wide log and indirect records, so all three have a
64 MiB output limit. The two smaller tiers retain the 30-second ceiling;
`-mmm` uses `--zdb-timeout` (default 12 h). The byte budget limits the
stream, not the remote process’s address space or I/O. Reject lines over
4 KiB, more than 4,096 vdevs, 131,072 slabs, 65,536 log maps or 65,536
births per capture. Do not preallocate from untrusted counts. These are
product budgets, not filesystem limits. Discard an overrun or incomplete
capture rather than publishing a prefix. Typed allocator cache files have
an independent 64 MiB ceiling.

Keep slab offset, map object, length, allocation, free bytes, reported
fragmentation, unflushed TXG, optional run count and largest run. Aggregate
histogram counts per vdev while decoding. Never store raw lines, physical
extent maps or indirect birth offsets. Keep summary objects, maximum offset,
mapped byte count, mapping count and ordered birth TXGs. Log-map allocation
can print as a negative two’s-complement number: never add it to slab space.
The [epoch contract](docs/ONDISK.md) distinguishes map-derived numbers from
stored histograms. Shift annotates geometry but never overrides actual size.

## Dataset census boundary

`i` → `6` reuses the inspector overlay and streaming-only objset dispatch.
Each command begins with `zdb -U CACHE -P`, optionally prefixed by the
existing `sudo -n` gate. Allow only `-d D`, `-dd D`, `-ddd D`, where D is
the selected filesystem, zvol or snapshot (`P/` for the root filesystem).
No recursive pool verbosity, explicit object IDs, raw list entries, ZIL
mode, or automatic promotion to a BP scan. Block inspector selection and
snapshot dry runs remain independent. Record, replay and buffered Run
cannot launch these templates.

Make one preflight per selected objset. Require the same pool GUID, explicit
cachefile, target name/GUID, objset ID, type, origin and preceding snapshot
identity before and after the command. The count is short-lived in-memory
authority only. Reject an expired count, changed creation TXG or object count,
inconsistent header, overrun, unsupported type, bad framing or truncated
footer. Only successful typed summaries enter the private 0600 cache. Bind
it to host, build, pool/target identities, cache path, options and graph edge.
A cache hit never authorizes another read. Display local time with zone.

Caps per confirmed action: 30 seconds, 4 KiB count output, 12 MiB table
output, 4 KiB logical lines, 65,536 positive object IDs, 64 KiB typed cache.
Linux 2.2.2 lab scale: 50,056 objects, 3,854,983 bytes at `-ddd` (77 bytes
per object); 12 MiB leaves 192 bytes per object at the ceiling including
overhead. The cap bounds input, not source I/O or RAM. Clone verification
can run even at `-d`. Stream each row into known type buckets and discard
it. At `-dd` validate ZIL headers and counts. At `-ddd` also require the full
statistics table and fixed numeric, timestamp or clone BP details. Stop at
the opcode header before any unescaped name or xattr. Never seek a later heading.

Reconcile the positive row count, `dnsize / 512` slots, highest occupied
slot and empty percentage. Treat metadata dnode 0 and negative bookkeeping
IDs separately. `dsize` is reported block charge, not distinct allocation.
Display `dl_used`, `dl_comp`, `dl_uncomp`, then the AVL entry count; old
flat BPObj rows label BP count separately. Unsupported nested legacy output
fails closed. Snapshot merges and clone ancestry make the list graph
non-additive. A live list excludes embedded blocks and is printed only for
an open head livelist. All three instrumented upstream releases have this
path, including 2.1.14. Feature availability alone does not imply a list.

| OpenZFS | Object rows | Field order | Objset path | Untrusted detail |
| --- | --- | --- | --- | --- |
| 2.1.14 | [dsize](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/cmd/zdb/zdb.c#L3426-L3435) | [list fields](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/cmd/zdb/zdb.c#L2879-L2895) | [clone and remap](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/cmd/zdb/zdb.c#L3779-L3795) | [ZIL record before detail](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/cmd/zdb/zdb_il.c#L323-L339) |
| 2.2.2 | [dsize](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/cmd/zdb/zdb.c#L3737-L3746) | [list fields](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/cmd/zdb/zdb.c#L3049-L3065) | [clone and remap](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/cmd/zdb/zdb.c#L4103-L4119) | [ZIL record before detail](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/cmd/zdb/zdb_il.c#L377-L393) |
| 2.3.9 | [dsize](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/cmd/zdb/zdb.c#L3939-L3948) | [list fields](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/cmd/zdb/zdb.c#L3198-L3214) | [clone and remap](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/cmd/zdb/zdb.c#L4305-L4321) | [ZIL record before detail](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/cmd/zdb/zdb_il.c#L432-L448) |

## Object inspection boundary

The [block inspector](docs/ONDISK.md#block-inspector) uses the streaming runner,
not an address reader or a pool-wide block census. `-U CACHE -P` is
mandatory, with optional leading `sudo -n` only under `--sudo`.

- Sizing: `zdb -U CACHE -P -C P` plus `zdb -U CACHE -P -dd D` (filesystem or
  snapshot object table), or `zdb -U CACHE -P -dd D ID…` (scan-derived
  objects or zvol payload 1). One separate confirmation for this plan.
- Full: `zdb -U CACHE -P -dddddbbbbbb D ID…` only, after the successful
  size pass. Require a second reviewed plan and another double Enter.
  Five d’s and six b’s select the full BP grammar; no unbounded full mode,
  `-O`, raw reads, ranges, typed IDs or implicit retry. Use `P/` rather than
  a bare pool to select the root filesystem explicitly. A numeric direct
  child could fall back to an objset ID; refuse ambiguous forms.
- On both supported platforms a regular ZPL inode identifies the DMU
  object. Check mount, device, type, inode, size and ctime (whole seconds)
  against the completed scan and around reads. Reject `.zfs` as any
  component, including a final component. First lstat the mount, then
  lstat every scanned ancestor in depth order before probing descendants.
  Each must still be a directory with the scanned inode and the mount's
  device. The fixed numeric stat probe is not a general `Run` command.
  These are **not atomic**: a checked ancestor may be exchanged before a
  later pathname lookup, and no directory descriptor pins remote resolution.
  Reject incomplete scans, unrecognized platforms, foreign mount entries,
  invalid IDs and unsupported node types. Object IDs are positive and under
  2^48. Never translate `/dev/zvol` inodes. Target a snapshot directly by
  its own name, GUID and objset ID; never transplant a head inode into it.

| OpenZFS | Linux | FreeBSD | Zvol | ZDB |
| --- | --- | --- | --- | --- |
| 2.1.14 | [i_ino](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/module/os/linux/zfs/zfs_znode.c#L608-L610) | [va_nodeid](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/module/os/freebsd/zfs/zfs_vnops_os.c#L2061-L2063) [va_fileid](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/include/os/freebsd/spl/sys/vnode.h#L132-L134) | [object 1](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/include/sys/zvol.h#L32-L33) | [objset dispatch](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/cmd/zdb/zdb.c#L8553-L8563) |
| 2.2.2 | [i_ino](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/module/os/linux/zfs/zfs_znode.c#L622-L624) | [va_nodeid](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/module/os/freebsd/zfs/zfs_vnops_os.c#L2001-L2003) [va_fileid](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/include/os/freebsd/spl/sys/vnode.h#L138-L140) | [object 1](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/include/sys/zvol.h#L32-L33) | [objset dispatch](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/cmd/zdb/zdb.c#L9183-L9193) |
| 2.3.9 | [i_ino](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/module/os/linux/zfs/zfs_znode_os.c#L598-L600) | [va_nodeid](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/module/os/freebsd/zfs/zfs_vnops_os.c#L1906-L1908) [va_fileid](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/include/os/freebsd/spl/sys/vnode.h#L115-L117) | [object 1](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/include/sys/zvol.h#L33-L34) | [objset dispatch](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/cmd/zdb/zdb.c#L9687-L9697) |

`-dd` gives the dnode span, block sizes and levels. Bound the L0 estimate
by span / dblk and round up at each parent level with fan-out iblk / 128.
The 4 GiB thin lab zvol had a 300 MiB span, 19,220 pointers and 4,652,220
output bytes (242 bytes per pointer). Allow 384 bytes per estimated row
plus 2 KiB per object. Refuse estimates over 250,000 pointers or 64 MiB;
these ceilings also apply during streaming. No larger override. Limit
lines to 64 KiB and each confirmed action to 30 seconds across batches.
The separate config decoder has its existing 4 MiB limit. Up to 65,536
eligible candidates, 1,024 selected, 64 IDs per command (well below 8 KiB),
16 batches. Stratify by log2 size, mix all IDs before selection, and take
rounds across strata. Keep the selected folder's own ZAP in the sample.

Use only immediate MOS children joined by GUID to current `zpool status -g`
class sections. Missing, indirect or removing mappings are unresolved.
Verify topology, objset ID, GUIDs and snapshot boundary before and after.
No lock spans the external commands. Validate dnode rows, matching levels,
per-level ordering, root fill and segment coverage. Reject unexpected frames
and discard failed results. Treat generation as unknown where unavailable,
notably encrypted bonus data. Retain reported generations as provenance,
not authority to inspect another object. A cache hit is historical; `r`
requires a new plan and confirmation.

Treat bonus text as untrusted even with `-P`: paths, link targets, xattr
names and directory entries can contain line breaks. Only the single dnode
flags row before maxblkid can establish `SPILL_BLKPTR`. A printed spill
must be immediately followed by the one indirect header for that object.
Never resynchronize on unexpected structural text. Mode, not `target`,
selects skipped objects; their pointers contribute nothing. On 2.1 a flagged
spill is not printed. On 2.1/2.2 a gang copy label can undercount by one;
use the actual DVA count. Older inspector caches are not reused.

A bounded line buffer feeds a typed decoder directly. Drop SA names and
values, paths, symlink text, ZIL descriptions, DVA offsets, cryptographic
material and checksums. No raw stdout, diagnostic excerpts, `--record` or
replay for these reads. The 0600 aggregate cache uses a hashed identity
including host/build, pool and target GUIDs, scope, commands, topology,
snapshot boundary and scan epoch/observations. The typed result records the
creation TXG and capture time. No BRT lookup or per-file savings claim.

## Execution backends

- **Local**: `os/exec` with context cancellation, `LC_ALL=C`, captured
  stdout/stderr/exit code, per-command timeout.
- **SSH**: `--ssh [user@]host` runs the same allowlisted argv on a remote host
  through the system `ssh` binary (BatchMode, argv shell-quoted). This is the
  main way to inspect TrueNAS/QuantaStor without copying the binary there.
  File scans use a separate non-PTY session and an EOF watchdog for the process group.
- **Record**: `--record DIR` tees ordinary commands (argv, stdout, stderr, exit,
  duration, timestamp) into `DIR` with a `manifest.json`.
- **Replay**: `--replay DIR` answers commands from a recording; unknown argv
  is an error. Tests and demos use replay fixtures.

Ordinary queries use the login account. With `--sudo`, only cache tests,
`zdb` and requested command history use `sudo -n` in current views.
The allowlist also accepts `zfs diff`, which has no current caller.

## Inventory queries

The browser loads details on demand. Reports request the fields and
snapshot candidates needed for ranking. Legacy replays can use full listings.

| Data | Command |
| --- | --- |
| ZFS version | `zfs version` (fallback: `modinfo`-free; tolerate failure) |
| Pools | `zpool list -Hp -o name,size,allocated,free,checkpoint,expandsize,fragmentation,capacity,dedupratio,health,guid` |
| Vdev tree + allocation per class | `zpool list -vp` **without** `-H` and `-o` (see quirks below) |
| Pool properties/features | `zpool get -Hp -o name,property all [pool]`, then two explicit value lists |
| Dataset names | `zfs list -H -o name -t filesystem,volume -d 2` for batched discovery |
| Datasets (fs + volumes), all props incl. user props | `zfs get -Hp -o name,property -t filesystem,volume all`, then explicit value lists |
| Snapshots | `zfs list -Hp -t snapshot -s createtxg -o name,guid,createtxg,creation,used,referenced,written,logicalreferenced,compressratio,userrefs,clones,defer_destroy` |
| Bookmarks (legacy replay) | `zfs list -Hp -t bookmark -o name,guid,createtxg,creation` (tolerate unsupported) |
| ARC | arcstats (platform specific) |

Observed `zpool list` quirks (zfs-2.3.9, QuantaStor):

- With `-Hpv -o ...`, vdev rows ignore `-o` and print the default column set
  (10 fields, no altroot) while the pool row honours `-o`.
- With `-H`, every vdev row gets exactly one leading tab regardless of depth,
  so the tree shape is lost.
- Class header rows (`special`, `dedup`, `logs`, `cache`, `spare`) are
  space-padded at column 0 even in `-H` mode.

So the vdev tree comes from `zpool list -vp`: header row gives column order,
indentation is two spaces per level, class headers sit at column 0 with `-`
values, numbers are exact bytes, `-` is not-applicable.

`get -Hp` does not escape value newlines. Query accounting, identities and
other restricted values separately from user properties and free-form native
strings (including mountpoint, share options and pool comments). Report and
TUI use fixed lists. For full reads, including `i`, ask the host for applicable
keys **without values** first. This avoids requesting unsupported properties or
mistaking a line of text for an unset key. `get -Hp -o name,property,source,value`
must then return exactly the requested keys in order, including placeholders,
for every operand. An invalid source continues a text value. On ambiguity,
bisect only the text batch. Pool and dataset reads share at most eight extra
text commands per collection, including the explicit-name fallback. Spend
that budget in batch order so replay makes the same choices. If an already
invalid text batch differs by eight or more lines from the expected count,
skip bisection to avoid re-reading large subtrees. Valid multiline values
never go through this check. Withhold text
for unresolved batches, warn with a count and sample names, and keep the
verified numbers. After a failed dataset batch, re-list within the original
scope. If a named operand vanishes again, validate all surviving blocks.
Intersect the native pool read with the listed pools to tolerate exports.

For more than one pool, discover keys one pool at a time in the pool worker.
OpenZFS 2.2.2 expands `all` using the first pool's user keys only. Append the
sorted union of user keys to each native schema, and discard unset placeholders
from the text results. The pool list's `i` panel and JSON reports use these
properties. Plain reports skip pool property reads. For explicit `zpool get`
operands, 2.2 can report an export as a usage error. Re-list pool names and
require the diagnostic to match the missing operands before retrying survivors.

Old recordings cannot be re-queried. Check the original explicit positions,
including every block in an unscoped fallback. For older `get all` captures,
check native transitions, forward block order after text, and duplicate keys
and blocks. User keys end the native list, except for `feature@` and
`unsupported@` rows after the first pool's user columns (2.2+). Reject an
ambiguous capture with a request to re-record rather than guessing which
rows to remove.
See OpenZFS tags `zfs-2.1.14`, `zfs-2.2.2`, `zfs-2.3.9`: `include/sys/fs/zfs.h`,
`zprop_expand_list`, `zfs_expand_proplist`, `zpool_expand_proplist` in
`lib/libzfs/`, and `zprop_iter_common` in `module/zcommon/zprop_common.c`.
The captures in `testdata/zpool` retain each release's first pool block with
names, GUIDs and paths sanitized. A pre-split recording is not independent
proof against substitution of an entire schema-correct block for a dataset
that disappeared between the two reads. In old `get all` recordings, a user
who can set user properties on a dataset can forge another unset user
property on that same dataset, but not numbers or other datasets.
Re-record with split queries when provenance matters.
For `snapshots`, use the requested dataset name directly without a name scan.
Missing properties are **unknown**, never zero. The model
keeps value + source and distinguishes `-` (not applicable) from absent.

### Friendly names

Display name resolution per dataset, first match wins, raw name always shown
in the info panel:

1. `quantastor:volname` (volumes), `quantastor:sharename` (shares),
   `quantastor:name` (pool-level, inherited — only used for the pool root).
2. Last path component.

`org.truenas:description` and `org.freenas:description` are comments, not
display names. Show non-inherited descriptions when space allows. Properties
retains the raw values and sources, including inherited ones.

QuantaStor snapshot names look like `tvolsnap-<id>_GMT20260511_080100`; parse
the GMT timestamp only for display, ordering always uses `createtxg`.

## Model

- `Pool` → vdev tree with allocation class; root `Dataset`.
- `Dataset` (filesystem | volume): properties, children, snapshots (sorted by
  createtxg), bookmarks, `Origin *Snapshot` for clones.
- `Snapshot`: unique (`used`), `written`, `referenced`, holds (`userrefs`),
  `clones` list, `defer_destroy`.
- Clone graph: origin edges across datasets give "snapshot ancestry": for any
  dataset show its origin chain up to a non-clone and every clone hanging off
  each of its snapshots.

## Analysis

### Space breakdown

Per dataset: `usedbydataset + usedbysnapshots + usedbychildren +
usedbyrefreservation = used`. The bar graph is stacked in that order. Pool
level reconciles `zpool list` allocated vs root dataset `used` (raidz parity,
metadata, reservations, `.reserved` style datasets on QuantaStor) and shows
the gap instead of hiding it.

Compression: display the reported `compressratio`. To calculate physical bytes,
subtract `usedbyrefreservation` for the dataset and its descendants
from `used`, plus `max(0, reservation - used)` for each descendant. The latter
is charged to the parent, not the dataset itself. Cache this sum per dataset
and inventory. Missing inputs or overflow make physical bytes unknown.
Saved bytes = `logicalused - physical`; a negative result is shown as
allocation overhead (e.g. `copies>1` or raidz padding).

### Snapshot reclaim

For one dataset with snapshots `s1..sK` (oldest first by createtxg):

- `unique(i)` = `used` of `si` — freed if only `si` is destroyed.
- `R(i..j)` = bytes freed by destroying `si..sj` together, from
  `zfs destroy -nvp ds@si%sj` → `reclaim\t<bytes>` line.
- Oldest-N curve `C(N) = R(1..N)`. `C(K)` should equal `usedbysnapshots`
  (minus anything pinned by clones); a mismatch is shown.
- Marginal attribution `M(N) = C(N) - C(N-1)` = what snapshot N frees once
  everything older is gone. `Σ M = C(K)`. This answers "which snapshot is
  actually holding the space" far better than `used`.
- "Free X bytes": smallest N with `C(N) >= X`; show the exact range and the
  copyable command `zfs destroy ds@s1%sN` (printed, never run).
- Blockers: a snapshot with `userrefs > 0` or non-empty `clones` cannot be
  destroyed; the curve stops at the first blocker and says why.
- Arbitrary user-marked range `R(i..j)` on demand.

Cost: one ioctl-backed dry run per point. For K > 64 compute the curve at
log/linearly spaced N first, then refine by bisection where `C` jumps by more
than a threshold, so the view becomes useful quickly; exact full curve on
request. Dry runs are cancellable and cached per (dataset, guid range).

### Metadata and special vdev (opt-in zdb tier)

`ncdu-zfs metadata POOL` previews the exact command and reads the newest
successful cache entry for this pool GUID and SSH host, if any. Only `--run`
starts `zdb -U PATH -P -Lbbbs POOL`. This reads every block, can take hours and
usually needs root (`--sudo` adds `sudo -n`). The traversal defaults to a
12-hour timeout; set `--zdb-timeout` to override it. `--from FILE` analyzes
unscaled stdout offline without consulting ZFS or the cache.

Read `zpool get -H -o value cachefile POOL`. Always pin the reported
absolute path (including `/data/zfs/zpool.cache` on the CORE lab). For `-`
or empty use `/etc/zfs/zpool.cache` on both Linux and FreeBSD. This is
`ZPOOL_CACHE` in all three releases. `/boot/zfs/zpool.cache` is FreeBSD's
`ZPOOL_CACHE_BOOT` fallback on open failure, not the default. We do not
choose it automatically. An explicit property pointing there is honored.

- [zfs-2.1.14 zfs.h:852-853](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/include/sys/fs/zfs.h#L852-L853) and [zfs-2.1.14 spa_config.c:70-107](https://github.com/openzfs/zfs/blob/d99134be83753266b5f7a79738aeab5b08db1e35/module/zfs/spa_config.c#L70-L107)
- [zfs-2.2.2 zfs.h:945-946](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/include/sys/fs/zfs.h#L945-L946) and [zfs-2.2.2 spa_config.c:70-109](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/module/zfs/spa_config.c#L70-L109)
- [zfs-2.3.9 zfs.h:994-995](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/include/sys/fs/zfs.h#L994-L995) and [zfs-2.3.9 spa_config.c:71-110](https://github.com/openzfs/zfs/blob/4c0eb7203e5a2b147d1d5e27b5e2a3461a95c1dc/module/zfs/spa_config.c#L71-L110)

Require a regular, nonempty file on the inspected host. Refuse `none`,
missing and empty caches. The check does not guarantee readable or current
contents or pin an inode across the check and open. FreeBSD may still try
its boot fallback if the actual open fails. Explicit `-U` prevents the
OpenZFS 2.3.9 automatic device search. Never try `-e` or probe with zdb.
Strip `SPA_CONFIG_PATH` and `ZDB_*` before execution; remote commands
start with a clean environment containing the remote PATH and `LC_ALL=C`.

- Pool metadata: prefer `Metadata Total` ASIZE (2.2+). Also compute the 2.1
  fallback from Total ASIZE: subtract L0 of `ZFS plain file`, `zvol object`,
  `other uint8[]` and `other uint64[]`. Count `other ZAP` at every level,
  including L0, as OpenZFS does in `dmu_ot`. Subtract the entire
  `other` and `deferred free` rows, which 2.2.2 omits from that total.
  Show `other` separately: it may include BRT and livelist metadata. Rank
  types and levels separately; retain file and volume indirect blocks.
  An unsplit type is L0. A split type can have only indirect blocks when
  all leaves are embedded. Refuse tables without level totals (`-bb`).
- Special-eligible metadata: exclude ZIL and dedicated-class DDT. Include
  `other` and `deferred free` only in the upper bound. Deferred frees can
  come from any allocation class. Show their pending count separately.
- `--run` reads `zpool list -vp POOL` before the walk. Sum ALLOC and SIZE
  across top-level vdevs per class, not mirror children. Keep this snapshot
  with the capture. An absent special class in that listing means none.
  During `zpool remove`, the reported used percentage still includes the
  draining vdev's full size because `-vp` does not identify evacuating vdevs.
  Only offline files fall back to the `zdb -L` class line.
  With `log_spacemap` active, per-metaslab space maps flush lazily and `-L`
  can miss recent changes. On the 16K lab run, zdb reported 156,471,296
  bytes vs 408,285,184 live even after two syncs. With log spacemaps disabled,
  the two measurements agreed at all three thresholds.
- Estimate mirror allocation using `S = 2^ashift` from
  `zpool get -Hp -o value ashift POOL`. Label the assumption of 12 for auto
  (0) or offline input. Per metadata type/level, one copy requires at least
  PSIZE rounded up to S and at most `PSIZE + phys*(S-512)` rounded down to S,
  where `phys = min(Count, PSIZE/512)` limits the effect of embedded leaves.
  Count three copies for MOS types. For dataset metadata use one to three:
  the root policy cannot establish how child datasets or old blocks were
  written. This gives mirror range M without source RAIDZ parity.
- For `special_small_blocks` thresholds 4K through 128K, physical histogram
  bucket B covers `[B, 2B)` in 512-byte steps. For B below threshold, bound
  mirror bytes by `max(P, C*roundup(B,S))` and
  `min(P+C*(S-512), C*roundup(2B-512,S))`, using count C and total PSIZE P.
  Round these bounds inward to whole sectors. At B equal to threshold,
  count only exact fits. The other blocks each consume 512 to B-512 bytes
  of excess above `C*B`.
- Only plain-file L0 data qualifies. The mixed histogram cannot identify
  individual zvol blocks. For the lower bound subtract one metadata copy
  and possible exclusions (including deferred frees), capped for exclusions
  at `min(excluded bytes, excluded count * roundup(T,S))`. Floor at zero.
  Keep the strongest lower bound across increasing thresholds. Cap the
  one-copy high estimate at the sector-rounded upper bound for file L0.
- Before traversal, read `zfs get -Hp -o value -t filesystem -r copies POOL`.
  Multiply only the small-file high estimate by the highest observed value
  (1, 2 or 3). This includes child overrides, not historical settings. Fail
  on missing or invalid readings. Offline input assumes
  `copies=1` and warn that two or three copies can require 2-3x the space.
  Warn on zvol L0, ganging, deduplication and cloning. Add M to the small-file
  range. Divide by 0.75 and round up for usable capacity, then multiply by
  two or three for raw disk. The 25% reserve stops small data spilling into
  metadata headroom; for metadata alone 75% fill is advice, not a limit.
- The sizing view gives ranges because aggregate block statistics cannot
  reliably recover source geometry or historical copy counts.
- OpenZFS 2.1.14, 2.2.2 and 2.3.9 `dump_size_histograms` print all 16
  buckets from 512 B through 16 MiB, with no final totals row. Check each
  cumulative sum, equal physical/logical block counts and the physical
  byte total. Require matching allocated counts and bytes too, except
  that `zdb_count_block` can index past the last ASIZE bin. Warn if the
  missing blocks average at least 32 MiB and the deficit is sector-aligned;
  reject any other mismatch. Embedded BPs contribute to `Total`
  count and LSIZE but not the histogram. Reconcile their counts when printed
  (trimmed captures can omit the non-pointer section).
- Filter lines at ingress, before recording or caching. Keep BP and class
  counters, embedded counts, fixed DMU and zdb type/level rows, totals and
  numeric size buckets. Discard the compressed-byte histogram, ditto and
  indirect-vdev details, `-s` device table and diagnostics. Reject unknown
  table rows. `--record` saves only this grammar and an empty zdb stderr.
- Cache validated results as `zdb-v2-blocks-<utc>-<nonce>.blocks` under
  `$XDG_CACHE_HOME/ncdu-zfs/<pool-guid>/` (fallback `~/.cache`). Publish
  the JSON header last by rename (argv, SSH host if any, UTC start/end,
  duration, exit, ashift, max copies and class counters). Require an absolute
  cache home. Allow symlinked home ancestors but require
  private app and GUID directories (0700) and regular files (0600) within
  an `os.Root`. Ignore corrupt headers. Age starts at capture end. Old
  `zdb-blocks-*.txt` files and their matching headers are ignored, not
  deleted. They can contain raw output. Remove those pairs manually if
  unwanted, then explicitly run a new traversal to populate the cache.
- `zdb -U PATH -d DATASET` header object counts have a separate parser. This report
  does not run per-dataset or dedup commands.

### File scan (opt-in, local or SSH)

Resolve a mounted filesystem with `zfs list -Hp`; verify the absolute path
maps back to the dataset GUID before and after the walk. `uname -s` selects
GNU find `-printf` on Linux (including QuantaStor) or FreeBSD find with
batched `-exec /bin/sh -c` (fixed script: count, `stat -f` numeric rows,
then `printf` NUL-terminated paths from positional arguments). Publish only
successful batches. Retry individual paths on a failed batch. Both use
`-xdev`, never follow symlinks and reject foreign devices.
No helper install. Defer snapshot walks to avoid implicit snapshot mounts.

Stream under `--scan-timeout` (30m) and a two-million-entry cap. Cancel
the find process group, including stat children. A parsed tree with exit 1
or diagnostics is incomplete: display the count and first 4 KiB, never
cache it. Invalid framing, missing root, transport failures, exit >1,
timeout and cap violations are fatal. Charge hard links once, at first sight.
Show apparent (`st_size`), allocated (`st_blocks*512`), items and approximate
ratio (sparse files and TXG lag matter). Keep file/inode counts and a
power-of-two file histogram with recordsize and special_small_blocks for
context. This is a live, non-atomic walk, not a measure of reclaimable space.

## UI

Bubble Tea. ncdu key habits: arrows/`jk`, Enter/`l` descend, `h`/Backspace
up, `n`/`s`/`S`/`C` sort keys, `?` help, `q` quit.

Views:

1. **Pools**: health, size/alloc/free/frag, compress and dedup ratios,
   allocation by class, unaccounted gap.
2. **Datasets** (ncdu list): stacked USED bar, USED, REFER, SNAP, ratio, type.
3. **Info** (`i`): every property with source, grouped; friendly vs raw name.
4. **Snapshots** (`t`): oldest-first list with unique, held (marginal), written,
   refer, holds, clones and reclaim. `r` computes the curve, `h` sorts by held,
   `T` finds minimal N. Space toggles marks; `v` extends a range. Enter measures
   the marked range. `c` previews commands; `y` requests clipboard copy only.
5. **Ancestry** (`o`): origin chain and clones.
   On-demand loads (`t` and `o`) check dataset type, GUID and origin before
   and after listing snapshots, recheck snapshot identities, then read dataset
   identities once more. These separate reads are best-effort, not atomic
   ([#46](https://github.com/gcs8/ncdu-zfs/issues/46),
   [#52](https://github.com/gcs8/ncdu-zfs/issues/52)). Someone with rename
   and promote rights could promote a clone, swap names for the listing,
   swap back and promote the original dataset before the next identity read.
   Shared snapshots retain their identities, so the differences can look like
   routine creation and pruning. One panel can show the wrong snapshots until
   you refresh with `R`. Report numbers are unaffected.
6. **Metadata** (`M`): open cached results for the pool or preview zdb.
   Enter twice confirms a read-only traversal. Esc cancels, `r` previews
   another traversal and `?`/`h` toggles the calculations. Press `p` for
   metadata placement by dataset, Enter for detail and `a` for all rows.
   Only Esc or Ctrl-C cancels a running traversal. Remote zdb uses a
   dedicated SSH connection and an EOF watchdog. With `--sudo`, a
   controlling PTY is required instead, locally and over SSH.
7. **ARC** (`A`): size/target/max, data vs metadata, demand metadata hit rate.
8. **Files** (Enter on `[own data]`, or `f`): show the command, confirm
   once, twice if REFER exceeds 50 GiB or is unknown. Esc cancels. Browse
   by allocated or apparent size. Cache completed trees by dataset GUID
   and scan time in this host session, bounded by the same entry budget.
   Before a new walk, drop cached trees above an estimated 64 MiB total
   (170 bytes per entry, including inspector identity). `R` requests a new walk.

On metadata results, `?` explains the calculations. Unknown values render as `?`, never `0`.

## CLI

```
ncdu-zfs [flags] [pool|dataset]          interactive
ncdu-zfs report [--json] [pool|dataset]  non-interactive summary
ncdu-zfs files [--json] DATASET          largest top-level entries
ncdu-zfs snapshots [--json] [--exact] [--target SIZE] DATASET      reclaim curve report
ncdu-zfs placement [--json] [--detail | --all] POOL
ncdu-zfs metadata [--json] [--run | --from FILE] [--sudo] POOL
flags: --ssh HOST  --sudo  --record DIR  --replay DIR  --timeout DUR  --scan-timeout DUR  --zdb-timeout DUR  --zdb-output-limit SIZE
```

## Layout

```
cmd/ncdu-zfs/        main, flags
internal/runner/     Runner, allowlist, local, ssh, record, replay
internal/zfs/        parsers (pure functions over bytes) + collectors
internal/model/      pools, datasets, snapshots, clone graph, names
internal/analyze/    space, compression, reclaim, metadata, special sizing
internal/block/      block pointers, objects and placement
internal/scan/       file walker
internal/sharing/    deduplication and block cloning
internal/zdbcache/   private inspection cache
internal/ui/         Bubble Tea views
internal/report/     text and JSON reports
testdata/            replay fixtures (synthetic or scrubbed; no private names)
```

## Testing

Use reduced OpenZFS output and synthetic recordings to exercise the parsers,
command allowlist and reclaim calculations. For integration tests, compare
reclaim estimates with known snapshot ranges on a disposable pool. Test
local and SSH execution separately, including cancellation and missing
permissions. Schedule expensive reads only on suitable test systems.
