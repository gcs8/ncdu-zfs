# Inspecting ZFS on disk

[Quick start](../README.md#quick-start) · [All browser keys](REFERENCE.md#browser) · [Pool metadata](#pool-metadata) · [Block inspector](#block-inspector) · [Pool evidence](#pool-evidence)

Use `zdb` when the inventory can't answer a question about physical layout. For **how much space snapshots would free**, use [Snapshots](REFERENCE.md#snapshots) instead. Block counts, retained lists and the pool histogram can't answer that question.

**A full traversal can cause heavy I/O for hours.** Even a short inspection can use GiB of RAM on the storage host. Output and time limits don't bound peak memory. Plan around other work. An active pool can change during a read. An incomplete or rejected read is not a finding of corruption.

## Before a read

- Start without `--sudo`. In F2, **Show opt-in zdb** makes `M` available. Enable **Advanced views** too for `B`, `E` and the extended `i`. On a treemap, Tab returns to the list.
- A panel can open a timestamped local result instead of a plan. Check the age. `r` requests a fresh plan. Read the displayed target, command and cost. **Enter twice** confirms the displayed step only. Esc cancels. If the plan doesn't fit, enlarge the terminal.
- `--record` and `--replay` disable streaming inspections and history. The `M` traversal uses filtered tables and is separate. Replay doesn't consult live pool captures.

### Cache and access checks

There are two different caches. `zdb` needs the **storage host's pool configuration**. ncdu-zfs separately saves **results on the client** in its [private cache](../SECURITY.md#local-data).

On the storage host, run `zpool get cachefile tank` (substitute your pool). ncdu-zfs uses the reported path. For `-` or an empty value it uses `/etc/zfs/zpool.cache`, even on FreeBSD. It doesn't fall back to `/boot/zfs/zpool.cache`. It checks for a nonempty regular file before passing the path to `zdb -U`. With `cachefile=none`, use the kernel views instead. `E` → `s` and command history don't need a pool cache.

| Storage host | Typical `zdb` | External `test` | Pool cache |
| --- | --- | --- | --- |
| TrueNAS SCALE | `/usr/sbin/zdb` | `/usr/bin/test` | Usually `/data/zfs/zpool.cache` |
| Linux, including Proxmox | `/usr/sbin/zdb` or `/sbin/zdb` | `/usr/bin/test` | Often `/etc/zfs/zpool.cache` |
| FreeBSD | `/usr/sbin/zdb` in base | `/bin/test` | `/etc/zfs/zpool.cache` if unset |
| TrueNAS CORE | Check `/usr/sbin/zdb` | `/bin/test` | Per `zpool get cachefile POOL` |

Check the actual executable paths on the host. `test` may also be a shell builtin. On CORE, updates create new boot environments. Use [the installer](../README.md#install) as root for `/root/bin`, or connect over SSH. Don't rely on changes to system files surviving an upgrade or rollback.

### Passwordless sudo

If device or cache access requires elevation, use `./ncdu-zfs --sudo tank` or `./ncdu-zfs --ssh user@storage --sudo tank`. The program uses `sudo -n`, which won't prompt for a password. It runs both cache tests **even for previews**. Over SSH the tests use a non-PTY connection. Privileged tests under `/etc` must stay within `/etc/zfs/`.

**TrueNAS SCALE:** Go to **Credentials → Users**, select the account with shell access, then choose **Edit → Allowed sudo commands with no password**. For the `M` traversal on `tank`, add these three entries separately and save:

```text
/usr/bin/test -f /data/zfs/zpool.cache
/usr/bin/test -s /data/zfs/zpool.cache
/usr/sbin/zdb -U /data/zfs/zpool.cache -P -Lbbbs tank
```

**Unrestricted `zdb` lets the account read any block**, including data it can't access through filesystem permissions. Don't grant the bare executable or allow all sudo commands. If your appliance can't restrict the arguments, leave the feature off rather than broadening the grant.

**Other Linux or FreeBSD hosts:** Use `visudo` to grant just the commands needed. This Linux example allows the same traversal for `zfsaudit` on `tank`. Substitute the account, actual paths and pool. On FreeBSD, use `/bin/test` for both checks.

```sudoers
zfsaudit ALL=(root) NOPASSWD: /usr/bin/test -f /etc/zfs/zpool.cache
zfsaudit ALL=(root) NOPASSWD: /usr/bin/test -s /etc/zfs/zpool.cache
zfsaudit ALL=(root) NOPASSWD: /usr/sbin/zdb -U /etc/zfs/zpool.cache -P -Lbbbs tank
```

Other actions need their own exact commands. For example, `E` → `c` uses `/usr/sbin/zdb -U /etc/zfs/zpool.cache -P -C tank` with these paths. `E` → `H` uses `zpool history tank` separately. Neither is required for `M`. Avoid wildcards.

Privileged `zdb` and history reads require a pseudo-terminal. SSH uses dedicated connections for these long reads. If cancellation reports a local privileged PID, check that the read has stopped before starting another. See [troubleshooting](REFERENCE.md#troubleshooting) and [read limits](REFERENCE.md#inspection-limits).

## Pool metadata

Use `M` from a pool or dataset to inspect the **whole pool**. Press `r` for a new preview, `?` or `h` on results for calculation details, and `M`, `q`, ← or Backspace to close. Advanced mode separates **Observed** from **Size a special mirror**. Switch with Tab.

```sh
./ncdu-zfs metadata tank                 # Check availability or show a capture
./ncdu-zfs metadata --from testdata/zdb/2.2.2.txt tank
```

The second example runs offline from a source checkout. `--from` needs unscaled traversal output, assumes `ashift=12` and `copies=1`, and excludes `--run`, `--ssh`, `--record` and `--replay`.

Check the special-class allocation in the preview. Run time depends on how much metadata sits outside the special class, not pool size. The allocation includes more than metadata, so it can't predict a finish time. A cached result shows the previous traversal duration when available.

![Recorded M result with metadata totals, mirror sizing and top types, followed by the r preview with special allocation and previous traversal time.](images/metadata.png)

**Only when ready for the full read:** `./ncdu-zfs metadata --run tank` starts immediately. It collects `ashift`, filesystem `copies` settings and `zpool list -vp` class allocations, then runs `zdb -U CACHE -P -Lbbbs POOL`. The class totals are from before the walk, not its completion time.

`M` and the CLI show elapsed time. The CLI redraws only on terminal stderr, including with `--json`. When `zdb` reports progress on a separate stderr stream, you may also see bytes completed, rate and **estimated** time remaining. With `--ssh --sudo` the remote terminal merges streams, so ncdu-zfs discards remote diagnostics before the merge and shows elapsed time only. Progress is never saved.

Use `ncdu-zfs --sudo metadata --run tank` from your own account to keep the result in your cache. The flag uses `sudo -n`, not `doas`. Running the whole program as root with `sudo ncdu-zfs` or `doas ncdu-zfs` puts all ncdu-zfs caches under root's home. After a successful metadata save, ncdu-zfs shows the cache directory. Your next non-root session won't see that result.

| Question | Read this |
| --- | --- |
| How much metadata did the walk find? | Prefer `Metadata Total` when present. The fallback, including on 2.1 output without that total, is computed from allocated bytes by type and level. Count `other ZAP` at every level, including L0. Don't add level rows to type totals. |
| How large a special mirror might I need? | Compare low and high estimates at a threshold of zero for metadata alone, then 4, 8, 16, 32, 64 or 128 KiB for small blocks. The model divides projected use by 0.75 and rounds up for usable capacity. Raw two- and three-way sizes include the mirror copies. These are estimates, not current placement. |
| How many blocks are small? | `B` reads an existing local capture only. Tab cycles bytes, counts and cumulative bytes. LSIZE is logical, PSIZE physical and ASIZE allocated. The marker is the selected dataset's `special_small_blocks` policy on a **pool-wide** distribution. |

## Metadata placement

After adding a special vdev, use `M` then `p` to see which live datasets still have metadata on normal vdevs. Open a cached result or review the commands and press Enter twice. Use ↑/↓ or PgUp/PgDn to scroll the [placement table](REFERENCE.md#placement-text). Enter opens the selected dataset's per-type breakdown without another read. Esc returns to the table. Press `a` to toggle all datasets. `r` prepares a fresh plan. Esc cancels a read or returns from the table to `M`.

**The CLI starts the read immediately.** It can take hours and transfer many GiB over SSH. Elapsed time and datasets done/total appear on terminal stderr, never in the JSON stream. Use Ctrl-C to cancel.

```sh
./ncdu-zfs placement tank
./ncdu-zfs placement --all tank
./ncdu-zfs --zdb-timeout 15m placement --detail tank
./ncdu-zfs --ssh user@storage --sudo placement --json tank
```

By default, `placement` shows the largest contributors on normal vdevs and summarizes the rest. Partial datasets always appear as `!` rows, never in the rollup. Text views and the `Incomplete` list use paths relative to the pool, with `/` for the root dataset. JSON retains the pool name in each path. `--all` lists every dataset. `--detail` shows ASIZE per reference, including copies, with exact sampled/eligible counts. It skips types with zero bytes but preserves failures.

The CLI and browser share the same placement limits. Without `--zdb-timeout`, each dataset table and each type gets three minutes. An explicit duration replaces that default, even if longer. All batches of a type share one deadline. The initial `-C` configuration check still has a 30-second ceiling and can fail first with a very short timeout. Live results name the limit in the `Incomplete` footer. Cached results retain output caps for stream overruns, but not the timeout used for a timed-out read.

The output budget defaults to 2 GiB per dataset table and per type, except 8 GiB per zvol tree. `zdb` prints even the data leaves that placement discards. If `Incomplete` names an output cap, retry with `./ncdu-zfs --zdb-output-limit 16GiB placement tank`. A positive byte count or IEC size replaces both defaults. All batches of a type share one budget. The parser streams the output. Raising this limit does not change the timeout, line length, object count or `-C` limits.

Without a special class there is no dataset traversal. Otherwise ncdu-zfs joins `zpool status -g` to `zdb -U CACHE -P -C POOL` by top-level GUID. It reads each live filesystem and volume with `-P -dd DATASET`, then `-P -dddddbbbbbb DATASET OBJECT...` with IDs from that table. Both use the same `-U CACHE`. The root operand is `POOL/`, never the bare pool name. For numeric-looking direct children such as `tank/123`, placement uses `-P -N -dd POOL/OBJSET` and `-P -N -dddddbbbbbb POOL/OBJSET OBJECT...`. `OBJSET` is the nonzero decimal ID from `zfs list`, not the child name. Both reads check the printed name and ID. The traversal-only sudo entries above do **not** grant these commands.

Live placement is unavailable in record or replay mode. In the browser, `p` can display a complete placement cache bundled with a [replay](REFERENCE.md#try-the-screenshots). Replay computes coverage only after you open the recorded traversal. It never reads your live cache.

![Placement replay: archive has 4.86 MiB of estimated metadata on normal vdevs from before the mirror was added. Projects has 1.27 MiB on special.](images/placement.png)

Press Enter on `archive` to see which types were sampled. Here `file_indirect` is an estimate based on 300 of 512 eligible objects.

![Placement detail for archive with sampled and eligible object counts by type](images/placement-detail.png)

Each `zdb` invocation reopens the pool. Placement batches up to 3,000 IDs, allowing at most 32 KiB for the quoted ID arguments. On a file-backed OpenZFS 2.2.2 test pool, one 64-directory read took 1.54 seconds and one 3,000-directory read took 3.07 seconds. The latter replaced 47 calls within the default three-minute group limit. Times depend on pool layout, load and object sizes.

Read the pool subtotal first, then datasets in descending order of normal metadata ASIZE. **Before** means logical birth TXG below the earliest active special `create_txg`. **Since** includes that TXG. A nonzero value can indicate spill, not proof of a cause. If an active special has no known creation TXG, the split is unknown. Removed, removing, log, dedup-class and unrecognized vdevs are not counted as normal. This describes the current topology, not the history of removed devices.

- Object 0 (dnode blocks) and zvol trees are read in full within [limits](REFERENCE.md#inspection-limits). Directories up to 3,000, multi-level plain files up to 300 and other objects up to 300 are read in full. For larger groups, the largest 300 directories or 30 files or other objects by `-dd` disk charge (`dsize`, lower ID first for ties) are always read. A fixed-seed reservoir samples the remaining 2,700 or 270 slots uniformly without replacement, separately per dataset and type.
- `sampled/eligible` counts objects, not blocks. In an **estimated** group with `k` guaranteed objects, each bucket equals their measured bytes plus the sampled remainder's bytes times `(eligible - k) / (sampled - k)`, rounded to the nearest byte. Any subtotal containing an estimate is estimated. Disk charge is not metadata size, so the remainder can still be skewed. **Exact** means all eligible objects in the stated group, not an atomic pool measurement.
- Every printed DVA contributes its ASIZE, including extra copies, gang and repeated dedup references. Mirror members aren't additional DVAs. Holes, embedded and redacted pointers contribute no allocated bytes. Plain-file, zvol and generic data L0 blocks are excluded as in `metadata`. `other ZAP` leaves and indirect blocks both count. Refresh older placement caches to include the leaves. On encrypted trees with three or more levels, `zdb` can print all pointers but no segments. Placement then requires matching encrypted leaf and indirect MAC fill at every level. Visible spill pointers count with their sampled object. Single-level plain files and their spills are outside the sample; older printers omit spills.
- **Coverage** compares the live subtotal with the latest cached `metadata` traversal for this pool GUID and host. It never launches that traversal. Snapshot-only blocks, pool internals, objset roots and accounting objects with negative IDs are outside the walk. Class allocations also include data and can lag on pools with log spacemaps. Shared references, sampling and different read times can push coverage above 100%.
- A failed table or pointer group is **unavailable**, not zero. A dataset that appears, disappears or changes identity during inspection is also unavailable. Partial subtotals exclude those datasets and groups. A pool identity or topology change invalidates the whole read. The cache stores partial and complete runs separately, with names and summaries only. `M` then `p` opens the more recent result, marked **partial** when incomplete. A later complete run takes precedence.

## Block inspector

Select a filesystem, zvol, snapshot or scanned file or folder and press `i`. Use Tab / Shift+Tab, → / ← or a numbered tab. Scroll with [movement keys](REFERENCE.md#browser). Esc, `q` or `i` cancels an active read or closes the inspector. Use at least 18 terminal rows to confirm a plan.

![Info for tank/snaptest2@s1 shows current dataset properties, not snapshot settings](images/inspector.png)

| Key | Tab | Interpretation |
| --- | --- | --- |
| `1` | Info | Selection and current dataset properties, not saved snapshot settings. No `zdb` read. |
| `2` | Blocks | Payload, indirect blocks and metadata. Current record or volume block size is a comparison, not the observed layout. |
| `3` | Encoding | Block pointer codecs and logical to physical size ratios. |
| `4` | Placement | Top-level vdev classes for data versus metadata. Extra copies are not mirror members. |
| `5` | Age | Birth transaction groups (TXGs), not wall-clock age. Old blocks aren't necessarily shared. |
| `6` | Objects | [Object count and retained lists](#objects). Not available on Files rows. |

After truncation or discard, the block inspector counts holes beyond the current end of the object in both `Holes` and `Pointers`, without adding allocated bytes.

For a new block inspection, open `2`. If cached, `r` requests a new sizing plan. Page Down through **all** commands, then press Enter twice. This checks the topology (`-C`) and sizes objects (`-dd`). Review the selected object IDs and pointer estimate. Press Enter twice again to read the listed pointer batches (`-dddddbbbbbb`).

Files and folders need a complete file scan. A zvol uses payload object 1. Large selections can be sampled by size, up to 1,024 objects. Check the displayed coverage. Results count references in that selection, not exclusive bytes, and aren't extrapolated. Limits include 250,000 pointers and 64 MiB of pointer output. Ambiguous numeric dataset names or a changed identity can also prevent a read. Try a smaller folder or file.

### Objects

Use `i` → `6` on a filesystem, zvol or snapshot. A cached result is for viewing only. Press `r` for a new count plan (`-d`), then Enter twice. Within five minutes, choose `o` for an object table (`-dd`) or `l` for a table with retained-list summaries (`-ddd`). Each step needs separate confirmation. Detailed tables are limited to 65,536 objects, 12 MiB of output and 30 seconds.

The ranking is reported disk size by object type, including payloads. Large objects can use multiple dnode slots. A snapshot deadlist covers the interval from its predecessor. A head's interval starts at its latest snapshot or clone origin. A clone livelist covers the head, not one snapshot interval. Don't sum the lists. A missing summary is not a zero.

## Pool evidence

Press `E` on a pool, dataset or `V` topology. The first page uses kernel inventory for features and checkpoint allocation, without `zdb`. The keys below apply **inside `E`**. Where a flag is listed, the command starts with `zdb -U CACHE -P`. Use `r` for a new plan, Enter twice to run, and Esc, `q` or `E` to cancel or close.

![Pool evidence for tank before a device read. Kernel features are visible but MOS reference counts are unknown.](images/evidence.png)

| Key | Read | Scope |
| --- | --- | --- |
| `s` | `zpool status -t POOL` | Immediate kernel status, including reported scans, removal and device health. No `zdb`. |
| `c` | `-C POOL` | On-disk configuration from the meta object set (MOS). `V` also shows the separately timed tree after viewing it. |
| `u` | `-u POOL` | Selected uberblock, TXG and checkpoint fields. A historical TXG alone doesn't prove an active checkpoint. |
| `l` / `b` | `-l DEVICE` / `-lu DEVICE` | Label groups or uberblock ring for a verified data member. `[` and `]` change member. Ring entries are candidates, not the selected uberblock. |
| `f` | `-dddd POOL 1`, then resolved IDs | Resolve MOS feature objects. Reading their reference counts requires another confirmation. Counts are not bytes. |
| `1` / `2` / `3` | `-m` / `-mm` / `-mmm` | [Metaslabs](#metaslabs), stored histograms or one-vdev reconstruction. |
| `d` / `D` | `-D` / `-DD` | Pool deduplication table (DDT) summary, then reference histogram. |
| `t` / `T` | `-T` / `-TT` | Block cloning totals or per-vdev block reference table (BRT) statistics. |
| `z` / `Z` | `-i` / `-ii` | Selected dataset's intent-log header, then surviving record counts. A missing chain doesn't rule out synchronous writes. |
| `H` | `zpool history POOL` | Command categories and host times. No `zdb`. Requires confirmation. |
| `I` | `-h POOL` | From `H`, plan a separate read of internal events, with TXGs where printed. |

### Metaslabs

Select a top-level vdev with `[` / `]` or ← / →. Use Tab / Shift+Tab for slabs, vdev and pool histograms, log maps and removal summaries. Move through slabs with ↑ ↓, Page Up / Down or Home / End. Each cell is a slab in address order. Occupancy and fragmentation are separate. `·` is zero; `?` is unknown. With pending changes, `F` is flushed only; `U` includes unflushed changes.

For `3`, choose a vdev in a `1` or `2` summary taken since the last inventory refresh and no more than five minutes old. Use `r` and reconfirm if necessary. Reconstruction is limited to one nonempty vdev, at most 4,096 slabs and 512 MiB of map streams. It still reads pool-wide log maps. Return to `1` or `2` for a pool histogram or another vdev.

### Sharing and history limits

- **Sharing:** DDT and BRT numbers apply to the whole pool, not the selected dataset. `D` needs a live `d` summary at most five minutes old, at most 65,536 entries and at most 32 MiB each of disk including log length and fill. `fill` isn't RAM use. Sharing reads require recognized OpenZFS 2.1, 2.2 or 2.3 builds. BRT requires 2.2 or 2.3. On 2.3 the reported dedup table size must be available and no more than 32 MiB.
- **Intent and history:** These readers recognize OpenZFS 2.1.14, 2.2.2 and 2.3.9. `Z` requires a live `z` header no more than five minutes old. On a cache hit, `r` prepares a fresh read.
- **History:** Both views summarize categories and retain the newest 16,384 events. Limits are 64 MiB, 4 KiB per line and 60 seconds, with a shorter `--timeout` for `H` or `--zdb-timeout` for `I` taking precedence. `H` also stops above one million lines. If `I` exceeds its budget, try `H`. A category doesn't prove an operation succeeded.

[Privileges and commands](REFERENCE.md#privileges-and-commands) · [Local data](../SECURITY.md#local-data) · [Implementation notes](../DESIGN.md)
