# ncdu-zfs design

`ncdu-zfs` is an ncdu-style terminal browser for ZFS. It answers the questions
`zfs list` makes hard: where pool space actually went, which snapshots hold it,
how many snapshots you would have to destroy to get real space back, how well
data compresses, how much metadata a pool carries and what a special vdev
would need to hold it.

It is a **read-only** tool. It never changes pool or dataset state.

[M6: on-disk evidence](docs/ONDISK.md) catalogs the structures and proposed
views. It does not expand the current command allowlist.

The proposed [F2 setup screen](docs/ONDISK.md#advanced-mode-and-setup-screen)
writes `~/.config/ncdu-zfs/config` only on explicit Save. This is the only
persistent application state besides local caches and explicitly requested
recordings (`--record`). No configuration is written on an SSH peer. `i`
opens an [info overlay](docs/ONDISK.md#block-inspector), never a traversal.
Advanced mode and live meters do not grant zdb consent. The explicit-cache
safety contract below depends on [PR #23](https://github.com/gcs8/ncdu-zfs/pull/23).
Future MOS ZAP, history, intent-log and detailed object modes must refuse
raw `--record` before launch. Their stdout can contain checksum salts, ioctl
payloads, xattr values and symlink targets.

## Targets

| Platform | ZFS | Notes |
| --- | --- | --- |
| TrueNAS SCALE, generic Linux | OpenZFS 2.1 – 2.4 | `/proc/spl/kstat/zfs/arcstats` |
| TrueNAS CORE, FreeBSD 13/14 | OpenZFS 2.1 – 2.2 (FreeBSD base or ports) | `sysctl kstat.zfs.misc.arcstats.*` |
| OSNEXUS QuantaStor 6/7 (Ubuntu) | `zfs-2.3.9+qs` observed | GUID pool/dataset names; friendly names in user props |

One static Go binary per OS/arch (`CGO_ENABLED=0`), `linux/amd64`,
`linux/arm64`, `freebsd/amd64`. No libzfs linkage: all data comes from the
installed `zfs`, `zpool`, `zdb` command-line tools with `-H -p` (scripted,
exact bytes) and `LC_ALL=C`. Do not depend on `-j` JSON output (2.3+ only).

## Safety contract (hard boundary)

All external commands go through one `Runner`. The runner enforces an
allowlist **before** executing anything; a rejected argv is a programming
error and returns an error without running.

Allowed:

- `zfs list`, `zfs get`, `zfs version`, `zfs userspace|groupspace|projectspace`,
  `zfs holds`, `zfs diff` (on explicit user request only).
- `zfs destroy` **only** when a single-dash flag cluster before the target
  contains `n` (dry run) and the argv contains no other subcommand-like
  arguments. `zfs destroy -nvp pool/ds@a%b` is the only form the code builds.
  Anything else is rejected.
- `zpool list`, `zpool get`, `zpool status`, `zpool version`. For meters
  allow `zpool status -t P` and only `zpool iostat FLAGS P 1 1` with
  `-Hpvy`, `-Hpvly`, `-Hpvqy`, `-Hpvry` or `-Hpvwy`. These skip the first
  report and exit after one interval. Keep the original `iostat -v P`
  one-shot. No script flags, arbitrary counts or interval loops.
- `zdb` with read-only inspection flags only (`-b` family, `-L`, `-s`, `-d`
  family on a dataset, `-D` family, `-C`, `-P`). Require leading `-U` with a
  clean absolute cache file path other than `/` and outside `/dev` and `/proc`.
  Permit only `test -f PATH` and `test -s PATH` for cache preflight, without
  sudo. No `-e` discovery, `-F`/`-X` recovery or `-R` raw reads. zdb is **opt-in**: the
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
  This supersedes the initial design's proposed two-second minimum.

The allowlist has a permanent unit test (storage-safety boundary, keep bar
met). The tool also prints, never executes, real destroy commands the user
may choose to copy (clearly labelled).

## Execution backends

- **Local**: `os/exec` with context cancellation, `LC_ALL=C`, captured
  stdout/stderr/exit code, per-command timeout.
- **SSH**: `--ssh [user@]host` runs the same allowlisted argv on a remote host
  through the system `ssh` binary (BatchMode, argv shell-quoted). This is the
  main way to inspect TrueNAS/QuantaStor without copying the binary there.
  File scans use a separate non-PTY session and the same EOF watchdog as zdb.
- **Record**: `--record DIR` tees every command (argv, stdout, stderr, exit,
  duration, timestamp) into `DIR` with a `manifest.json`.
- **Replay**: `--replay DIR` answers commands from a recording; unknown argv
  is an error. Tests and demos use replay fixtures.

Privilege: everything except `zdb` and `zfs diff` works unprivileged on
Linux/FreeBSD/QuantaStor where `/dev/zfs` is readable. Where a command needs
root the UI says so and offers the `sudo -n` prefix only if `--sudo` was given.

## Data collection (cheap tier, always)

| Data | Command |
| --- | --- |
| ZFS version | `zfs version` (fallback: `modinfo`-free; tolerate failure) |
| Pools | `zpool list -Hp -o name,size,allocated,free,checkpoint,expandsize,fragmentation,capacity,dedupratio,health,guid` |
| Vdev tree + allocation per class | `zpool list -vp` **without** `-H` and `-o` (see quirks below) |
| Pool properties/features | `zpool get -Hp -o name,property,source,value all` |
| Dataset names | `zfs list -H -o name -t filesystem,volume` |
| Datasets (fs + volumes), all props incl. user props | `zfs get -Hp -o name,property,source,value -t filesystem,volume all` |
| Snapshots | `zfs list -Hp -t snapshot -s createtxg -o name,guid,createtxg,creation,used,referenced,written,logicalreferenced,compressratio,userrefs,clones,defer_destroy` |
| Bookmarks | `zfs list -Hp -t bookmark -o name,guid,createtxg,creation` (tolerate unsupported) |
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

`zfs get all` is used for datasets because unknown property names in a
`-o` list abort on older releases; `all` is version-robust and also returns
user properties. Put the value last so embedded tabs and newlines survive;
identify rows by name, property and source. A new dataset or pool appearing
between listings must start with its `type` or `size` row, respectively.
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
  `other uint8[]`, `other uint64[]` and `other ZAP`. Subtract the entire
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
  Only offline files and older caches fall back to the `zdb -L` class line.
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
  on missing or invalid readings. Offline input and older captures assume
  `copies=1` and warn that two or three copies can require 2-3x the space.
  Warn on zvol L0, ganging, deduplication and cloning. Add M to the small-file
  range. Divide by 0.75 and round up for usable capacity, then multiply by
  two or three for raw disk. The 25% reserve stops small data spilling into
  metadata headroom; for metadata alone 75% fill is advice, not a limit.
- We dropped a point estimate after testing showed that aggregate block
  statistics cannot reliably recover source geometry or historical copy counts.
- Cache successful raw stdout as `zdb-blocks-<utc>-<nonce>.txt` under
  `$XDG_CACHE_HOME/ncdu-zfs/<pool-guid>/` (fallback `~/.cache`). Publish
  the JSON header last by rename (argv, SSH host if any, UTC start/end,
  duration, exit, ashift, max copies and class counters). Require an absolute
  cache home. Allow symlinked home ancestors but require
  private app and GUID directories (0700) and regular files (0600) within
  an `os.Root`. Ignore corrupt headers. Age starts at capture end.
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
up, `n`/`s`/`C` sort keys, `?` help, `q` quit.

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
6. **Metadata** (`M`): open cached results for the pool or preview zdb.
   Enter twice confirms a read-only traversal. Esc cancels, `r` previews
   another traversal and `?`/`h` toggles the calculations.
   Only Esc or Ctrl-C cancels a running traversal. Remote zdb uses a
   dedicated SSH connection and an EOF watchdog. With `--sudo`, a
   controlling PTY is required instead, locally and over SSH.
7. **ARC** (`A`): size/target/max, data vs metadata, demand metadata hit rate.
8. **Files** (Enter on `[own data]`, or `f`): show the command, confirm
   once, twice if REFER exceeds 50 GiB or is unknown. Esc cancels. Browse
   by allocated or apparent size. Cache completed trees by dataset GUID
   and scan time in this host session, bounded by the same entry budget.
   Before a new walk, drop cached trees above an estimated 64 MiB total
   (130 bytes per entry). `R` requests a new walk.

Every computed figure can show its source command and formula (`?` on the
row / "how" panel). Unknown values render as `?`, never `0`.

## CLI

```
ncdu-zfs [flags] [pool|dataset]          interactive
ncdu-zfs report [--json] [pool|dataset]  non-interactive summary
ncdu-zfs files [--json] DATASET          largest top-level entries
ncdu-zfs snapshots [--json] DATASET      reclaim curve report
ncdu-zfs metadata [--json] [--run | --from FILE] [--sudo] POOL
flags: --ssh HOST  --sudo  --record DIR  --replay DIR  --timeout DUR  --scan-timeout DUR  --zdb-timeout DUR
```

## Layout

```
cmd/ncdu-zfs/        main, flags
internal/runner/     Runner, allowlist, local, ssh, record, replay
internal/zfs/        parsers (pure functions over bytes) + collectors
internal/model/      pools, datasets, snapshots, clone graph, names
internal/analyze/    space, compression, reclaim, metadata, special sizing
internal/scan/       file walker
internal/ui/         Bubble Tea views
internal/report/     text and JSON reports
testdata/            replay fixtures (synthetic or scrubbed; no private names)
```

## Testing

- Parsers: table tests over fixture bytes captured from real systems
  (scrubbed) and the disposable test VM.
- Allowlist: permanent test.
- Reclaim math: unit tests on synthetic curves; integration on the test VM
  with a real pool where expected values are known.
- Real-system checks: test VM (Linux), TrueNAS CORE/FreeBSD, QuantaStor via
  `--ssh` read-only. Live dry runs and zdb only on the test VM unless the owner
  approves otherwise.
