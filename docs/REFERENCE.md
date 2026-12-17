# ncdu-zfs reference

[Start here](../README.md) · [Browser](#browser) · [Snapshots](#snapshots) · [Files](#files) · [Setup](#setup) · [Meters](#meters) · [Inspection](INSPECTION.md) · [CLI](#command-line) · [Privileges](#privileges-and-commands) · [Limits](#inspection-limits) · [Troubleshooting](#troubleshooting) · [Performance](#performance)

## Try the screenshots

The screenshots use synthetic pools from the bundled replays. To explore them without ZFS or SSH, use a source checkout or the extracted **Source code** archive, not just the binary archive. Run from the source root. Copy in the release binary or build it with the Go toolchain in [go.mod](../go.mod) using `go build ./cmd/ncdu-zfs`.

```sh
./ncdu-zfs --replay testdata/lab-zfs-2.2.2/report tank
```

Select `snaptest2`, press `t`, then `r`. Look at `s4`: **HELD** is 399.96 MiB, **RECLAIM** is 600.09 MiB. Try `T`, type `500MiB`, then Enter. It takes the oldest four snapshots to reach that target. This recording covers particular queries, not every possible action.

For the special mirror example, use the same v1.0.0 binary or local build:

```sh
./ncdu-zfs --replay testdata/special tank
```

Press `M`, then Enter twice to read the recorded traversal. Try `r` to see the special allocation and previous duration, then Esc to return. Press `p` to open the bundled placement result. Press Enter on `archive` for its type breakdown. Press Esc, then `a` to include `projects`, whose metadata is entirely on special. No `zdb` command runs in replay. The animations pause at selected steps and skip the waits.

For just the block table, run `./ncdu-zfs metadata --from testdata/special/metadata.blocks tank`. This omits the timing and inventory that come with the [full example](../testdata/special/README.md).

For the file walk, pool property and recorded meters, build from this checkout. The v1.0.0 binary shows the meter selector but not the samples.

```sh
go build ./cmd/ncdu-zfs
./ncdu-zfs --replay testdata/studio
```

From the pool list, press `i` for `org.example:purpose` or `f` then Enter for the [file walk](#files). Close the panel with Esc. Enable **Advanced views** and **Live meters** in F2, apply with Enter, then press `L`. Use `2` for transaction groups or `4` for I/O. Both samples come from the [same temporary pool](../testdata/studio/README.md).

## Browser

Start with `./ncdu-zfs`, `./ncdu-zfs tank` or `./ncdu-zfs 'tank/Media Files'`. Use a terminal at least 68 columns by 10 rows. Widen it for extra fields or enlarge it if a command preview doesn't fit.

| Key | From the pool or dataset list |
| --- | --- |
| ↑ ↓ or `k` `j` | Move a row. In panels, scroll. |
| Page Up / Page Down | Move a page. |
| Home / End or `g` / `G` | First / last. |
| Enter, → or `l` | Open a pool or filesystem. A leaf volume opens Properties. `[snapshots]` opens Snapshots. `[own data]` on a filesystem opens Files. |
| ←, `h`, Backspace or Esc | Go up a level. Enter on `..` also goes up. |
| `s` `n` `S` `C` | Sort datasets by used bytes, name, snapshot bytes or compression ratio. Repeat to reverse. Unknowns stay last. |
| `i` | Properties and their sources, or [Info and inspector](INSPECTION.md#block-inspector) if enabled. |
| `o` | Ancestry: clone origins and dependent datasets by snapshot. |
| `A` | Host ARC (ZFS memory cache) from inventory, not continuous polling. |
| `t` / `f` | [Snapshots](#snapshots) / [Files](#files) for the selection. |
| `M` | [Pool metadata and special mirror sizing](INSPECTION.md#pool-metadata). Preview or cached result only. Press `p` for [metadata placement](INSPECTION.md#metadata-placement). |
| `F2` | [Setup](#setup), including optional views. |
| `R` | Refresh inventory and clear session reclaim measurements. Esc cancels a refresh, load or dry run. |
| `?` | Show help. Scroll with movement keys. `?`, Esc or `q` closes help. |
| `q` / Ctrl+C | `q` closes a panel or quits from a list or map. Ctrl+C quits. |

On `..` and the bracketed space rows, inspection keys refer to the **open dataset**. On a pool row, dataset keys refer to its root dataset. Enter on `[refreservation]` shows Properties. In ordinary detail panels, Esc, `q`, ← or Backspace closes the panel. Some panels give `h` a different meaning.

### Reading the numbers

- **Pools:** `ALLOC` is pool allocation. The gap from the root dataset's `USED` isn't a direct measure of parity or metadata. Cache devices and spares show counts and states, not additional capacity. A pool exported during property collection can drop out of the results. Refresh with `R` to check.
- **Datasets:** `USED` includes the dataset's own space, snapshots, children and the amount charged to its refreservation. Don't add parent and child rows. `REFER` includes blocks accessible through this dataset, even if shared. A clone can reference much more than it uses.
- **Compression:** `compressratio` includes descendants. Compare `refcompressratio` for the referenced data. Neither tells you how much deleting a file would free.
- **Properties:** Look for `usedbysnapshots` before starting a file walk. The source column distinguishes local, inherited and default settings. Unknown numbers appear as `?`. A warning about unavailable text means some properties couldn't be read unambiguously.

![Properties for tank/snaptest2, with the USED breakdown, compression, snapshot and layout settings and their sources](images/properties.png)

The `usedbysnapshots` row explains 600.09 MiB of the 650.17 MiB charged to `tank/snaptest2`. The `compression` row shows that it inherited `lz4` from `tank`.

Press `o` on `snaptest` (not `snaptest2`) to see why a clone can block reclaim.

![Ancestry shows tank/clone-s2 under tank/snaptest@s2](images/ancestry.png)

## Snapshots

Press `t` on a dataset or volume. Rows start in creation order. `r` asks ZFS about successively longer ranges starting with the oldest snapshot. The **reclaim curve** is the total for each measured range. A user hold, unknown hold count or dependent clone stops the oldest-first calculation before that snapshot.

![Snapshot dry runs: through s4 the total reaches 600.09 MiB. A user hold blocks s5.](images/snapshots.png)

| Column | Meaning |
| --- | --- |
| UNIQUE | The snapshot's own `used` now. Shared blocks don't count here. |
| RECLAIM | Dry-run bytes for the oldest snapshot through this row, inclusive. Don't add the rows. |
| HELD | Increase in RECLAIM from the preceding chronological row. A gap in sampling leaves this unknown. |
| HOLD / CL | User hold count / whether there are dependent clones. These are blockers, not sizes. |
| WRITTEN / REFER | ZFS `written` and `referenced`, shown when space permits. |

| Key | In Snapshots |
| --- | --- |
| `r` | Measure the curve, or the marked range if one is selected. |
| `x` | Toggle exact mode and recompute. Above 200 unblocked snapshots, `y` confirms switching to exact; `n` or Esc declines. |
| `h` | After measuring, rank by HELD. Press again for chronological order. |
| `T` | Find the shortest oldest-first range meeting a target. Enter submits; Backspace or Ctrl+H deletes a character, Ctrl+U clears, Esc cancels. |
| Space / `u` | Toggle a mark / clear marks and target. |
| `v` then movement, or Shift+↑ / Shift+↓ | Extend a range in chronological order. `v` again ends extension. |
| Enter | Measure one marked contiguous range with a dry run. Disjoint results can't be added. |
| `c` then `y` | After reaching a target or measuring a marked range, `c` previews verification and manual commands. `y` requests clipboard copy of the **destructive** command via OSC 52. Esc closes. Nothing is executed. |

![Command preview showing the verification dry run above the destructive manual command for s1 through s2](images/command.png)

For a `200MiB` target, the replay reaches `s2`. The top command verifies the range. **`y` copies the lower, destructive command**, not the dry run, if the terminal supports OSC 52. Close with Esc.

For `T`, try `500MiB`, `10%` of this dataset's snapshot space or `avail+20G` for an additional 20 GiB. Quotas and reservations can limit the increase in available space. A target search needn't fill the whole curve. `u` then `r` returns to a curve measurement. Use `R` for a fresh inventory before relying on a result.

## Files

Press `f` on a mounted filesystem. Review the `find` command and press Enter. Confirm twice if referenced space exceeds 50 GiB or is unknown. A completed scan can reopen immediately from memory. **`R` inside Files** previews a fresh walk, not an inventory refresh.

Enter, → or `l` descends. Use `..`, ←, `h` or Backspace to go up. `a` switches between allocated and apparent size. Esc or `q` cancels or closes.

- The scan reads metadata, not file contents. It stays on one filesystem, skips the root `.zfs` directory and doesn't follow symlinks. Hard-linked bytes count at the first name visited.
- Use a dataset name, not a path or zvol. It needs a clean absolute mountpoint other than `/`, outside `/dev`, `/proc`, `/sys` and `.zfs`.
- Apparent size is file length. Allocated size reflects storage blocks. Sparse files, compression and directory overhead affect the ratio. It's not a ZFS compression ratio or a reclaim estimate.
- Files can change during the scan. **INCOMPLETE** totals are browsable but not cached. A detected mount change, malformed listing, timeout or more than 2,000,000 entries aborts the scan.

In this replay, `Footage/` uses the most disk space. Press `a` and `scratch.img` moves to the top: the sparse file is 128 MiB long but occupies only 2.01 MiB.

![Synthetic file walk replay sorted by allocated size, with apparent sizes, approximate ratios and directory item counts.](images/files.png)

## Setup

Press F2 from a list. Use ← → for sections and ↑ ↓ for fields. Space toggles or cycles a setting. `+` and `-` adjust values or move a visible dataset column. `d` restores the current section's defaults. **Enter applies for this session; `s` saves locally.** Esc or `q` discards edits.

![F2 Display settings with Advanced views highlighted and Show opt-in zdb checked](images/setup.png)

The check beside **Show opt-in zdb** makes the entry visible. It doesn't authorize a traversal.

Defaults: IEC units, automatic theme, 5-second meter interval, Advanced views, Live meters and Treemap off. You can hide panels, reorder columns, switch to SI display or choose dark, light or monochrome. Units don't change target inputs or JSON. If settings fail validation, the browser disables advanced and `zdb` views at startup. Check [permissions](../SECURITY.md#local-data) or move the invalid file aside.

### Treemap

Enable **Treemap** in F2. It needs no additional reads or Advanced views. Tab switches between the map and list, keeping focus. Use the list for inspection keys.

![Treemap of tank, with snaptest2 selected and five small entries grouped in one tile](images/treemap.png)

Here `snaptest2` is selected and five smaller entries share one tile. Movement follows sort order, not screen position. Enter or → opens a child, or locates a group or bucket in the list. ← goes up. `s`, `n` and `C` keep area based on USED. `S` maps each dataset's own snapshot bytes. Area is approximate. Small rows share a tile, and zero or unknown values stay in the list. A residual accounts for space not explained by the visible rows.

### Advanced views

Enable **Advanced views** in F2, then use these keys from a list.

| Key | What to look for |
| --- | --- |
| `W` | Space waterfall. Read the normal-vdev capacity model, pool ALLOC versus root USED, and dataset USED breakdown as three comparisons. RAIDZ padding and reserved space are estimates. |
| `V` | Vdev topology. Compare each top-level data vdev's utilization with its allocation class's size-weighted average, in percentage points. A separately viewed on-disk configuration stays distinct from the kernel tree. |
| `T` | Snapshot timeline. Dots mark relative creation times. HELD uses existing measurements only. To measure, return to the list and use `t` then `r`. |
| `L` | [Meters](#meters). Also enable **Live meters**. |
| `B` `E` `i` | [Block-size bands, pool evidence and inspector](INSPECTION.md). Require **Show opt-in zdb**, which also controls `M`. |

![Waterfall for tank/snaptest2 with the pool accounting gap and dataset breakdown](images/waterfall.png)

The 142.19 MiB difference between pool ALLOC and root USED is not a parity measurement. The RAIDZ estimate above it uses a geometry model.

![Topology of tank with a normal RAIDZ group, a special mirror and a log device](images/topology.png)

Each class here has just one top-level vdev, so every difference from the class average is zero, even though utilization varies. The disk identifiers belong to the replay's virtual devices.

After measuring reclaim with `t` then `r`, press Esc and `T` from the list to see the same HELD values on the timeline.

![Snapshot timeline for snaptest2 with a hold on s5](images/timeline.png)

### Meters

Press `A` from a list for the host-wide ARC reading from inventory. For interval samples, enable **Advanced views** and **Live meters** in F2, then press `L` from a list. Replay never polls. It can show the last recorded result for pool feeds `2` through `9`. Use `A` for ARC gauges if the recording includes them. One reading cannot give interval hit rates.

![ARC inventory with current size, target, maximum and demand hit rates](images/arc.png)

In live mode, only the visible feed polls. Tab / Shift+Tab cycles feeds, `1` through `9` select directly, ← → selects devices and ↑ ↓ scrolls. `q`, Esc, Backspace or `L` stops and closes. `F2` goes to setup. Help, Ctrl+Z suspension, reported focus loss or an undersized terminal interrupts polling.

![The nine live feeds with ARC selected. Replay is frozen and does not poll.](images/meters.png)

| Key | Feed | Source |
| --- | --- | --- |
| `1` | Host ARC, L2ARC and interval hit rates | `arcstats` |
| `2` | Completed transaction groups (TXGs), dirty bytes at sync and stage durations | `txgs` |
| `3` | Maintenance, errors and device trim status | `zpool status -t POOL` |
| `4` | Operations and bytes per second | `-Hpvy` |
| `5` | Mean total, disk and queue waits | `-Hpvly` |
| `6` | Pending and active queue depths by priority | `-Hpvqy` |
| `7` | Individual and aggregate request sizes | `-Hpvry` |
| `8` | Wait-time histograms | `-Hpvwy` |
| `9` | Cumulative trim counters, not throughput | `iostats` |

One read of `txgs` can contain many completed transaction groups. Here TXG 35 had **12.27 MiB** dirty at sync and took **53.403 ms** to sync. The newest rows appear first.

![Synthetic replay: the recorded TXGs meter shows dirty bytes and time spent in each phase, with trends above the table.](images/meter-txgs.png)

Feeds 4 through 8 run `zpool iostat FLAGS POOL 1 1`, one interval per request. Linux reads `/proc/spl/kstat/zfs/arcstats`, `POOL/txgs` and `POOL/iostats` under the same ZFS directory. FreeBSD uses `sysctl -q` with `kstat.zfs.misc.arcstats`, `kstat.zfs.POOL.txgs` and `kstat.zfs.POOL.misc.iostats`. Dotted pool names are ambiguous for per-pool sysctls.

Set a 1 to 60 second interval in F2. The minimum is 2 seconds for feeds 4 to 6, 10 for histograms and 15 for status. Polls have a 5-second limit or the shorter `--timeout`, and a 2 MiB output cap. Failed queries back off for 60 seconds. `·` marks a gap, not zero activity.

## Command line

Place global flags before the command and command options before the pool or dataset. Quote names with spaces. Omit the command to browse.

```text
ncdu-zfs [flags] [pool|dataset]
ncdu-zfs [flags] report [--json] [pool|dataset]
ncdu-zfs [flags] files [--json] DATASET
ncdu-zfs [flags] snapshots [--json] [--exact] [--target SIZE] DATASET
ncdu-zfs [flags] placement [--json] [--detail | --all] POOL
ncdu-zfs [flags] metadata [--json] [--run | --from FILE] [--sudo] POOL
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--ssh [user@]host` | Local | Use the system SSH client. An SSH config alias can specify a port or identity. |
| `--sudo` | Off | Use `sudo -n` for eligible checks and inspections, not ordinary queries. |
| `--timeout DUR` | `30s` | Per ordinary command, including mount checks. |
| `--scan-timeout DUR` | `30m` | Per file walk. |
| `--zdb-output-limit SIZE` | 2 GiB per table or type, 8 GiB per zvol tree | Override both placement stream limits in the CLI and `M` → `p`. Use a positive byte count or IEC size such as `16GiB`. |
| `--zdb-timeout DUR` | `3m` for placement tables and groups, `12h` otherwise | Per dataset table and per type in `placement` and `M` → `p`. Otherwise per `zdb` command, subject to [shorter limits](#inspection-limits). |
| `--record DIR` / `--replay DIR` | Off | [Capture or reuse command results](#record-and-replay). |
| `--help` / `--version` | Off | Show usage or build version. Try `snapshots --help` or `metadata --help`. |
| `--json` | Text | All report commands: output one JSON object. |
| `--detail` | Off | `placement`: show each dataset and its nonempty or unavailable types, with method notes. |
| `--all` | Off | `placement`: include every dataset in the table. Use instead of `--detail`. |
| `--exact` | Off | `snapshots`: measure all unblocked prefixes instead of sampling long curves. |
| `--target SIZE` | None | `snapshots`: search for the minimum range meeting this size. |
| `--run` | Off | `metadata`: start the pool traversal without a prompt. Elapsed time and any `zdb` estimate go to terminal stderr only. |
| `--from FILE` | None | `metadata`: analyze a local capture offline. |

Use positive durations such as `90s` or `2h`. Put `--json`, `--detail`, `--all`, `--exact`, `--target`, `--run` and `--from` after the relevant subcommand.

### Reports and JSON

```sh
./ncdu-zfs --ssh user@storage report tank/media
./ncdu-zfs report --json tank | jq '.top_by_usedbysnapshots[]? | {name, bytes: .space.usedbysnapshots}'
./ncdu-zfs files --json tank/media
./ncdu-zfs snapshots --target 20GiB --json tank/media
./ncdu-zfs metadata --json tank
```

![Text report scoped to tank/snaptest2, with pool totals and rankings by dataset use, snapshot space and unique snapshot bytes](images/report.png)

The rankings here cover `tank/snaptest2`, but the 4.57 GiB allocated figure covers the entire pool.

`--json` writes one JSON object with byte counts. Use `name` rather than `display` as the CLI operand, especially on QuantaStor where friendly labels can differ from ZFS names. Preserve `null` for unknown values and check optional fields before using them. The filter above uses `jq`.

| Command | What the result covers |
| --- | --- |
| `report` | Top ten by `top_by_used`, `top_by_usedbysnapshots` and `top_snapshots_by_unique` within the selected subtree. `pools` still describes whole pools; `arc` is host-wide. No pools gives an empty `pools` array. Check `warnings` when present. |
| `files` | Starts the walk immediately. `total`, ten largest top-level entries in `top` and regular-file histogram `file_size_upper_bytes`. **Check `incomplete` even on exit 0.** `error_count` counts diagnostic lines; `stderr_sample` can contain paths. |
| `snapshots` | One dataset. `points[].n` counts oldest snapshots, `reclaim` is cumulative, `marginal` is HELD. Inspect `sampled` and any `blocker`. `--exact` requests all unblocked prefixes. `--target` accepts positive bytes or binary sizes such as `1.5GiB`, not percentages. Look for `minimum` to tell whether the target was reached. Never execute `command_not_executed` automatically. |
| `placement` | [Live dataset metadata placement](INSPECTION.md#metadata-placement). Starts heavy reads immediately, except on pools without a special class. Check `partial` even on exit 0. The CLI command excludes `--record` and `--replay`. The browser can [display a bundled result](#try-the-screenshots). |
| `metadata` | Preview or cache by default. Check `source` and `warning` before looking for `metadata` or `sizing`. `--run` starts heavy I/O immediately. `--from FILE` reads an existing capture offline. [Details](INSPECTION.md#pool-metadata) |

### Top-level JSON keys

An omitted key differs from a key with a `null` value. Durations ending in `_ns` are exact nanoseconds. The browser and text reports round metadata and placement times for display.

| Command | Always present | Present when applicable |
| --- | --- | --- |
| `report` | `version`, `pools`, `top_by_used`, `top_by_usedbysnapshots`, `top_snapshots_by_unique`, `arc` | `warnings` |
| `files` | `incomplete`, `error_count`, `stderr_sample`, `dataset`, `guid`, `completed`, `duration_ns`, `total`, `files`, `inodes`, `recordsize`, `special_small_blocks`, `file_size_upper_bytes`, `top` | None |
| `snapshots` | `dataset`, `total`, `sampled`, `points`, `usedbysnapshots`, `gap` | `blocker`, `target`, `minimum`, `command_not_executed` |
| `placement` | `pool`, `special_vdev_ids`, `special_create_txg`, `started_at`, `finished_at`, `duration_ns`, `bytes`, `estimated`, `partial`, `datasets`, `traversal_metadata`, `traversal_finished_at`, `coverage_pct` | `warning` |
| `metadata` | `pool`, `source` | `host`, `command`, `warning`, `cache_age_ns`, `started_at`, `finished_at`, `duration_ns` and analysis fields below |

For `metadata`, `started_at` and `finished_at` are RFC 3339 timestamps for the `zdb` command. `duration_ns` measures that command in nanoseconds, excluding preliminary queries. Missing timing data is omitted, including for `--from`. Older caches still load. Live progress is not part of JSON, recordings or cache files.

When `sudo` or `doas` runs ncdu-zfs as root, all ncdu-zfs caches use `.cache/ncdu-zfs` under root's home, ignoring inherited `HOME` and `XDG_CACHE_HOME`. This includes metadata, census, blocks, evidence and rebuild data. The `metadata` command reports the location on stderr after saving. To keep your own cache, run `ncdu-zfs --sudo metadata --run POOL` from your account. `--sudo` uses `sudo -n`, not `doas`. See [pool metadata](INSPECTION.md#pool-metadata).

`metadata` flattens its analysis into the same object. A preview without a capture has no analysis fields. `metadata` itself is a byte count, not a nested object.

- `computed_metadata` starts with total ASIZE. Subtract all of `other` and `deferred free`, then L0 of `ZFS plain file`, `zvol object`, `other uint8[]` and `other uint64[]`. An unsplit type counts as L0. `other ZAP` is metadata at every level, distinct from `other`. `metadata` uses the printed `Metadata Total` when available.
- Space: `allocated`, `metadata`, `metadata_pct`, `zdb_metadata`, `computed_metadata`, `other_asize`.
- Breakdown: `types_by_asize`, `types_by_blocks`, `levels_by_asize`, `levels_by_blocks`.
- Sizing: `special`, `special_metadata_asize`, `special_metadata_mirror`, `max_copies`, `copies_assumed`, `ashift`, `ashift_assumed`, `sizing`, `how`.
- Optional context: `special_source`, `notes`, `warnings`.

### Placement text

`placement POOL` starts with the live subtotal on normal and special vdevs. If the special creation TXG is known, the report says whether all measured normal metadata predates it. A cached traversal adds a coverage comparison. The table sorts by normal bytes, largest first:

```text
     NORMAL      SPECIAL  NORMAL%  MOSTLY           DATASET
   4.86 MiB          0 B     100%  file indirect  ~ archive
  40.00 KiB    56.00 KiB      42%  other            /
1 dataset entirely on special
```

- `NORMAL%` is the normal share of the dataset's measured total. `<1%` and `>99%` distinguish small nonzero shares from values that would round to 0% or 100%. `MOSTLY` is the type with the most bytes on normal: dnodes, directories, file indirect, zvol indirect or other. `~` marks an estimate. `!` marks a partial row. `?` means unavailable or undefined.
- `SINCE` appears only when some normal bytes were written at or after special creation. It counts those **normal** bytes, not all new metadata. The warning flags possible spill, even if the affected dataset falls below the cutoff.
- The table shows all datasets with at least 100 MiB on normal, filling up to 25 rows with smaller positive amounts. Partial datasets always get a `!` row, even when no bytes could be measured. Only complete datasets contribute to the rollup. Separate counts cover datasets entirely on special and those with no measured metadata on either class. A mix of special and other vdevs gets a row.
- Paths are relative to the pool in the heading. `/` is the pool's root dataset. The table shortens long paths in the middle with `…`, keeping the leaf when it fits. `--all` shows every row, with missing results last. `--detail` shows unshortened relative paths, sampled/eligible object counts and per-type bytes. JSON keeps the full pool-qualified names.
- `Incomplete` groups missing measurements by reason and lists one relative path per line. For a timeout, retry with a larger limit, for example `ncdu-zfs --zdb-timeout 15m placement tank`. This starts a new inspection. Neither text option changes the reads or JSON.

### Placement JSON

`placement --json POOL` returns one object. `started_at` and `finished_at` are RFC 3339 timestamps for the placement run after planning. `duration_ns` spans the run, not the sum of concurrent command times.

- `special_vdev_ids` lists active top-level IDs. Empty means no traversal: `datasets` is empty, `bytes` is `null` and `warning` explains why. `special_create_txg` is the earliest active creation TXG, or `0` if unknown.
- `datasets[]` has `name`, `bytes`, `estimated`, `partial`, `types` and optional `unavailable`. It sorts by descending `bytes.normal`, then name, with missing results last. An unavailable dataset has `types: null`, including datasets that appeared, disappeared or changed identity between listings.
- `types[]` has `type` (`dnodes`, `directories`, `file_indirect`, `zvol_indirect`, `other`), `population`, `sampled`, `bytes`, `estimated` and optional `unavailable`. Counts are exact object counts. `sampled` includes the largest objects [read without extrapolation](INSPECTION.md#metadata-placement). Empty populations are omitted. A failed group has no usable sample (`sampled: 0`). For a stream overrun, `unavailable` includes the cap in bytes, for example `output limit (67108864 bytes)`. For invalid pointer output, `unavailable` identifies the check and, when known, the expected object ID from the table. It never includes raw printer text.
- At every level, `bytes` is `null` when unavailable. Otherwise `total = special + normal + other_vdev` and `normal = normal_before + normal_since + normal_unknown`. `normal_since` includes the boundary. `normal_unknown` holds the normal bytes when the boundary is unknown. `other_vdev` includes unresolved and non-normal, non-special classes. `estimated` applies to the entire split; `false` means exact for the included groups. `partial` means the subtotal omits unavailable groups.
- `traversal_metadata` and `traversal_finished_at` identify the latest cached pool-wide metadata byte count and timestamp, or `null`. `coverage_pct` is `100 * bytes.total / traversal_metadata`, or `null` without both values and a positive denominator. It inherits the live subtotal's estimate and completeness. `warning` can also indicate an unreadable traversal cache.

### Record and replay

```sh
./ncdu-zfs --ssh user@storage --record ./inventory report --json tank
./ncdu-zfs --replay ./inventory report --json tank
```

Use a new private directory. A recording contains command results, not keystrokes. Replay looks up exact argument lists, using the last result for a repeated query. Repeat the original scope and `--sudo` setting. Record `report --json` if you need pool user properties on replay. If a query wasn't captured, replay cannot fetch it live. `--replay` excludes `--record` and `--ssh`.

In a `--record` browser session, press `f` and confirm the scan to capture a file walk, including filenames. For meters, visit each pool feed you need and wait for a sample. Queries accumulate while recording. Replay reads the last matching result when you select a pool feed. It never polls or retries. Missing or failed samples show as unavailable.

Detailed streaming `zdb` inspections and history aren't available with either flag. A pool metadata traversal can be recorded as filtered statistics. Ordinary output can expose private names, paths and property values. See [local storage](../SECURITY.md#local-data).

### Verify a release build

To compare rebuilt archives with `SHA256SUMS`, use a clean Linux checkout of the release tag, the exact Go toolchain in that tag's `go.mod`, GNU tar, gzip and `sha256sum`. Save the published `SHA256SUMS` one directory above the checkout. From the source root:

```sh
bash scripts/package-release.sh "$(git describe --tags --exact-match HEAD)" &&
  (cd dist && sha256sum -c ../../SHA256SUMS)
```

Use a fresh checkout without `dist/`. This procedure is for v0.2.0 onward. The first release was built without visible tags.

CI runs `go test -race -count=1 ./...` with cgo on Linux. Run the same command locally if your environment has a C compiler.

## Privileges and commands

Start without sudo. For SSH, verify the host key and arrange noninteractive login first. Check `ssh -o BatchMode=yes user@storage true` with the same account. A plain `zpool list` over SSH may report `command not found` on appliances such as TrueNAS SCALE; that is expected, because ncdu-zfs appends the standard `sbin` paths for remote queries.

### Commands ncdu-zfs runs

These are the queries the application requests, locally or remotely. Over SSH it also uses `env -i` with the extended `PATH` and `LC_ALL=C`, and fixed `/bin/sh` wrappers for cancellation or terminal checks.

| Feature | Commands on the storage host | Access needed |
| --- | --- | --- |
| Browser, report, properties, ancestry | `zfs version`, `zpool list` including `-vp`, `zpool get`, `zfs list`, `zfs get`, `cat /proc/spl/kstat/zfs/arcstats` or `sysctl -q kstat.zfs.misc.arcstats` | Permission to read ZFS inventory and any desired counters. No sudo. |
| Snapshot estimates | Snapshot listings, `zfs holds -H` for tags where needed, `zfs destroy -nvp` on one snapshot or range | Account must be able to run the dry run. No sudo or live destroy. |
| Files | `zfs list` mount and identity checks, `uname -s`, `find` walk using `-xdev` and Linux `-printf` or FreeBSD shell batches of `/usr/bin/stat` | Directory read and search access. No sudo. |
| Meters and kernel status | `cat` or `sysctl -q` for counters, `zpool status -t POOL`, [finite `zpool iostat` samples](#meters) | Read access to the relevant counters or pool. No sudo. |
| Metadata and on-disk inspection | Pool and dataset queries, `test -f`, `test -s`, fixed [zdb commands](INSPECTION.md); member checks use `zpool status` (`-P`, `-g`, `-LP`) and `zpool list` (`-vHP`, `-vHLP`), file identity checks use `stat -c` or `/usr/bin/stat -f` | Cache and device access, usually root. `--sudo` applies to the cache tests and `zdb`, not inventory. |
| Command history | `zpool history POOL` | Depends on host policy. `--sudo` selects `sudo -n` for this request. No `zdb` cache needed. |

See [the allowlist](../internal/runner/check.go) for accepted forms. It also permits operations such as `zfs diff` that have no current browser action or subcommand.

## Inspection limits

These ceilings apply to [live reads](INSPECTION.md), not the memory or disk I/O of `zdb` itself. Stream limits apply before filtering. A PTY can merge diagnostics into the stream. Cache limits are per file, not a total disk budget. A shorter `--zdb-timeout` still applies to each `zdb` command. `H` uses `--timeout` instead.

| Action | Time ceiling | Stream | Line | Additional limits | Cache |
| --- | --- | --- | --- | --- | --- |
| `M` → `p` / `placement` | `--zdb-timeout` per dataset table and per type (default 3 min), `-C` at most 30 s | `--zdb-output-limit` per table or type (default 2 GiB, 8 GiB for zvol trees), `-C` fixed at 4 MiB | Table 4 KiB, others 64 KiB | The default 2 GiB cap usually stops a table first (roughly 25 to 28 million objects at 76 to 85 bytes per row). Hard ceiling: 32 million objects. [Per-type sample limits](INSPECTION.md#metadata-placement), up to 3 commands at once | 16 MiB each for partial and complete |
| `M` / `metadata --run` (`-Lbbbs`) | `--zdb-timeout` | 4 MiB raw stdout | 64 KiB | Save filtered tables and a separate header | 4 MiB per file on read |
| `E` → `c`, `u`, `l`, `b`, `f` | 30 s | 4 MiB | 64 KiB | Labels on verified members only; feature IDs from the MOS directory | 4 MiB |
| `E` → `z`, `Z` | 30 s | 4 MiB | 4 KiB | 16,384 intent-log records | 4 MiB |
| `E` → `H` | Smaller of 60 s and `--timeout` | 64 MiB | 4 KiB | 1,000,000 lines; retain newest 16,384 events | 4 MiB |
| `E` → `I` | 60 s | 64 MiB | 4 KiB | Retain newest 16,384 events | 4 MiB |
| `E` → `d`, `D`, `t`, `T` | 30 s | 64 KiB | 256 B | `-DD`: 65,536 entries, 32 MiB disk including logs and 32 MiB fill. On 2.3 require `dedup_table_size` ≤ 32 MiB. `-TT`: 256 vdevs | 128 KiB |
| `E` → `1`, `2` | 30 s | 64 MiB | 4 KiB | 4,096 vdevs, 131,072 slabs, 65,536 log maps and 65,536 birth records | 64 MiB |
| `E` → `3` | `--zdb-timeout` | 64 MiB | 4 KiB | One vdev, 4,096 slabs, 512 MiB of map bytes | 64 MiB |
| `i` → Blocks (tabs `2` to `5`) | 30 s per stage across batches | 64 MiB per object stage | 64 KiB | Separate `-C` limit as for `c`; up to 1,024 selected objects in batches of 64, 250,000 pointers | 4 MiB |
| `i` → `6` | 30 s per step | 4 KiB count, 12 MiB detail | 4 KiB | Detail up to 65,536 objects | 64 KiB |

## Troubleshooting

| Message | What to do |
| --- | --- |
| `No ZFS pools found.` | Check `zpool list` on the intended host with the same login. For a VM, check whether the pool belongs to the hypervisor instead. |
| `Dataset changed; press R to refresh` | Refresh and reselect the dataset. Don't use a previous snapshot range without verifying it again. |
| `cachefile=none: zdb device discovery is disabled` | Use the kernel views. ncdu-zfs won't search for devices or repair a cache. |
| `sudo -n could not run test for the cache check; allow test (/usr/bin/test on Linux, /bin/test on FreeBSD) and zdb with NOPASSWD in sudoers, or use a readable cache without --sudo` | Check both [passwordless tests](INSPECTION.md#passwordless-sudo) against the actual pool cache path. They must work without a terminal. |
| `PTY refused by remote sshd; refusing un-cancellable read` | Privileged SSH reads need a pseudo-terminal. Ask the administrator about PTY policy or run locally with appropriate access. |
| `F2: unsafe config (owner only, regular file, 0600 required)` | Check that the [config file](../SECURITY.md#local-data) is yours, regular and mode `0600`. Move an untrusted file aside. |
| `internal history exceeds 64 MiB; use H for command history` | Try `H` instead of `I`. It reads a different history, not a truncated internal log. |
| `command outside read-only allowlist` | Check the operand and path restrictions. If an ordinary supported query fails, report it with a synthetic example. |

## Performance

On a 382 TiB pool with 437 datasets and 4,151 snapshots, the initial inventory loaded in about 3 seconds over SSH. This excludes file walks, dry runs and `zdb`. Latency, permissions and host load affect results.

The browser batches inventory queries and fetches full properties and snapshot lists as needed. A starting dataset sets the initial view, not an access boundary. Ordinary SSH queries reuse a control connection. At most three commands run concurrently per process per destination. Reports use dataset snapshot space to skip candidates that can't enter the top ten.

Above 64 unblocked snapshots a normal curve samples ranges. Use `T` for a target instead of measuring every point. Exact mode can require one dry run per unblocked snapshot. Repeated measurements can reuse session results until `R`.

[Back to quick start](../README.md#quick-start) · [Advanced inspection](INSPECTION.md)
