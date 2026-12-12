# ncdu-zfs design

`ncdu-zfs` is an ncdu-style terminal browser for ZFS. It answers the questions
`zfs list` makes hard: where pool space actually went, which snapshots hold it,
how many snapshots you would have to destroy to get real space back, how well
data compresses, how much metadata a pool carries and what a special vdev
would need to hold it.

It is a **read-only** tool. It never changes pool or dataset state.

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
- `zpool list`, `zpool get`, `zpool status`, `zpool iostat` (bounded, no
  interval loop), `zpool version`.
- `zdb` with read-only inspection flags only (`-b` family, `-L`, `-s`, `-d`
  family on a dataset, `-D` family, `-C`, `-P`). Never `-e` write paths, never
  `-F`/`-X` style recovery flags, never `-R` raw reads. zdb is **opt-in**: the
  UI shows the exact command and an estimate warning and only runs it after an
  explicit key press; results are cached.
- `sysctl -q kstat.zfs.misc.arcstats` (FreeBSD) and plain file reads of
  `/proc/spl/kstat/zfs/*` (Linux).

The allowlist has a permanent unit test (storage-safety boundary, keep bar
met). The tool also prints, never executes, real destroy commands the user
may choose to copy (clearly labelled).

## Execution backends

- **Local**: `os/exec` with context cancellation, `LC_ALL=C`, captured
  stdout/stderr/exit code, per-command timeout.
- **SSH**: `--ssh [user@]host` runs the same allowlisted argv on a remote host
  through the system `ssh` binary (BatchMode, argv shell-quoted). This is the
  main way to inspect TrueNAS/QuantaStor without copying the binary there.
  File scanning is local-only.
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

- `zdb -P -Lbbbs <pool>` (full pool traversal; can take hours, read I/O heavy;
  `-P` prints unscaled numbers; needs root on most systems):
  parse the per-object-type table (Blocks, LSIZE, PSIZE, ASIZE, avg, %Total,
  Type, with per-level rows when `-bbb`) and the "Block Size Histogram".
- Metadata = every type/level except level-0 blocks of `ZFS plain file` and
  `zvol object`. Show metadata total, % of allocated, and the top metadata
  types by ASIZE and by block count ("biggest metadata offenders").
- Special vdev sizing for `special_small_blocks` thresholds
  {metadata-only, 4K, 8K, 16K, 32K, 64K, 128K}: from the histogram, the
  cumulative PSIZE of blocks ≤ threshold rounded to the special vdev ashift,
  plus metadata. Because the histogram does not split data vs metadata, show
  a bounded range `[max(meta, smallblocks), meta + smallblocks]`, then the
  recommended usable capacity at 75% fill (special class spills to normal
  vdevs once `zfs_special_class_metadata_reserve_pct` is hit) and raw disk
  for 2-way and 3-way mirrors. Every number has a "how" panel showing the
  command and the arithmetic.
- Existing special/dedup vdevs: actual allocation from `zpool list -v`.
- Dedup: `zpool status -D` / `zdb -DD` tables when dedup is in use.
- Cheap per-dataset object counts without full traversal: `zdb -d <dataset>`
  header line (`..., N objects`) — still zdb, still opt-in, but fast.

Cache: `$XDG_CACHE_HOME/ncdu-zfs/<pool-guid>/zdb-<kind>-<utc>.txt` plus a
small JSON header (command, txg at start, duration). The UI shows cache age.

### File scan (local only)

ncdu-like walk of a mounted filesystem dataset: per directory apparent size
(`st_size`), allocated (`st_blocks*512`), file and inode counts, small-file
histogram (power-of-two buckets, aligned to `recordsize` and the dataset's
`special_small_blocks`), hard links counted once. Stays on one `st_dev`
(child datasets are separate datasets in the tree), skips `.zfs`. Directory
compression ratio = apparent/allocated, labelled approximate (sparse files,
txg lag in `st_blocks`).

## UI

Bubble Tea. ncdu key habits: arrows/`jk`, Enter/`l` descend, `h`/Backspace
up, `n`/`s`/`C` sort keys, `?` help, `q` quit.

Views:

1. **Pools**: health, size/alloc/free/frag, compress and dedup ratios,
   allocation by class, unaccounted gap.
2. **Datasets** (ncdu list): stacked USED bar, USED, REFER, SNAP, ratio, type.
3. **Info** (`i`): every property with source, grouped; friendly vs raw name.
4. **Snapshots** (`S`): oldest-first list with unique/written/refer/holds/
   clones, reclaim curve column and marginal bar; `r` compute curve, space to
   mark a range, `t` target bytes → minimal N.
5. **Ancestry** (`o`): origin chain and clones.
6. **Metadata** (`M`): zdb tier, cache status, special vdev sizing table.
7. **ARC** (`A`): size/target/max, data vs metadata, demand metadata hit rate.
8. **Files** (`f`): file scan of the dataset mountpoint.

Every computed figure can show its source command and formula (`?` on the
row / "how" panel). Unknown values render as `?`, never `0`.

## CLI

```
ncdu-zfs [flags] [pool|dataset]          interactive
ncdu-zfs report [--json] [pool|dataset]  non-interactive summary
ncdu-zfs snapshots [--json] DATASET      reclaim curve report
flags: --ssh HOST  --sudo  --record DIR  --replay DIR  --timeout DUR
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
