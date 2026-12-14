# ncdu-zfs

An ncdu-style terminal browser for ZFS: where pool space went, which snapshots
hold it, how many you would need to destroy to get space back, compression,
metadata and special-vdev sizing. Read-only by design.

Targets TrueNAS SCALE, TrueNAS CORE/FreeBSD, generic Linux and OSNEXUS
QuantaStor. Works locally or against a remote box over `--ssh`.

## Install

Download the archive for your system and `SHA256SUMS` from the same
[release](https://github.com/gcs8/ncdu-zfs/releases). The targets are
`linux_amd64`, `linux_arm64` and `freebsd_amd64`. For example, from an empty
working directory with GitHub CLI authenticated to this private repository:

```sh
set -e
tag=v0.1.0 # replace with the release you want
archive="ncdu-zfs_${tag#v}_linux_amd64.tar.gz"
gh release download "$tag" -R gcs8/ncdu-zfs -p "$archive" -p SHA256SUMS
awk -v file="$archive" '$2 == file' SHA256SUMS | sha256sum -c -
tar -xzf "$archive"
./ncdu-zfs --version
```

On FreeBSD or TrueNAS CORE, choose `freebsd_amd64`. If `sha256sum` is not
available, compare `sha256 -q "$archive"` with the matching entry in
`SHA256SUMS` before extracting. TrueNAS is an appliance: only the owner
should decide whether to copy the binary to `/root` or `/usr/local/bin`.
You can instead run the browser elsewhere and use `--ssh` without installing
anything on the storage host.

### Verify a release build

Go stamps the module version from Git tags. On Linux with GNU tar, gzip and
`sha256sum`, use a clean clone, the exact Go toolchain named in `go.mod`,
and the same tag as the release. From an empty directory:

```sh
set -e
repo=gcs8/ncdu-zfs
tag=$(gh release view -R "$repo" --json tagName --jq .tagName)
gh release download "$tag" -R "$repo" -p SHA256SUMS
if [ "$tag" = v0.1.0 ]; then
  # Historical exception: the first release was built without visible tags.
  git clone --no-tags "https://github.com/$repo.git" source
  git -C source checkout --detach e71f06ff83dbb7e04c7cab84da93753336cb8914
else
  git clone --branch "$tag" --single-branch "https://github.com/$repo.git" source
fi
(cd source && bash scripts/package-release.sh "$tag")
(cd source/dist && sha256sum -c ../../SHA256SUMS)
```

`bash scripts/package-release.sh --dry-run` builds a preview for the current
commit without requiring a tag. Its hashes are not release checksums.

## Usage quick start

```sh
./ncdu-zfs 'tank/Media Files'
./ncdu-zfs report --json tank
./ncdu-zfs --ssh user@storage files --json tank/home
./ncdu-zfs snapshots --target 20GiB 'tank/Media Files'
./ncdu-zfs --ssh user@storage report tank
./ncdu-zfs --record ./inventory report tank
./ncdu-zfs --replay ./inventory report tank
```

`./ncdu-zfs metadata tank` previews the command or shows cached results.
**`./ncdu-zfs metadata --run tank` runs `zdb`, reads every block and may
load the pool for hours.** Schedule it deliberately. If privileged access is
required, `--sudo` opts into non-interactive `sudo -n`. Keep recordings
private: they include raw names and user properties.

Old `zdb-blocks-*.txt` caches may contain raw output. The browser and CLI
ignore them. You can delete those files and their matching `.json` headers
from `$XDG_CACHE_HOME/ncdu-zfs/<pool-guid>/` (normally under `~/.cache`).

Run `ncdu-zfs [pool|dataset]` to browse. Quote names containing spaces, e.g.
`ncdu-zfs 'tank/Media Files/TV Shows'`. The browser never executes a live
destroy. See [DESIGN.md](DESIGN.md) for the safety contract and roadmap.

Use the arrows or `hjkl` to navigate, `n`/`s`/`S`/`C` to sort, `i` for
properties, `o` for ancestry, `A` for ARC and `t` for snapshots. On `..`,
these panels describe the current dataset. In snapshots, `r` measures reclaim,
`x` toggles exact mode and recomputes, and Esc cancels. `R` refreshes the
inventory; Esc cancels a refresh. Press `?` for help. `q` closes the current
panel or quits from the pool and dataset lists.

## Advanced views (F2)

From a pool or dataset list, press **F2**. Use ↑/↓ to select a setting,
←/→ to jump sections, Space to change a setting and +/− to adjust a
value or move a visible dataset column. `d` resets the current section. Enter applies for this session;
Esc discards. Only `s` saves. The local JSON file is
`$XDG_CONFIG_HOME/ncdu-zfs/config` (normally `~/.config/ncdu-zfs/config`).
It is never written to an SSH peer. The app requires an owner-only 0700
app directory and 0600 regular file. Invalid settings disable advanced
views and zdb entry points and are not overwritten. Move the bad file
aside yourself to start fresh. Live meters are off by default.

Enable Advanced views for the following shortcuts. Hide panels individually
or turn off zdb visibility to hide `M`, `B` and `E`. Visibility never grants
consent to run a command. IEC/SI affects browser sizes, not JSON or inputs.

| Key | Evidence |
| --- | --- |
| `W` | Space waterfall: normal-class capacity model, pool vs root, then the selected dataset's USED partition. |
| `V` | Kernel vdev tree with widths, health, class, SIZE, ALLOC and percentage-point deviation from the size-weighted class usage. No leaf error counters or per-vdev ashift are inferred. Cache and spares are not capacity peers. |
| `T` | Snapshot timeline. The dot marks relative creation time. HELD comes only from adjacent prefixes already measured in this session. Unknowns and sampled gaps stay `?`. Refresh clears those measurements. |
| `B` | Existing local pool capture only. Tab cycles bytes, counts and cumulative bytes for physical, logical and allocated sizes. The marker is the selected dataset's current small-block policy, not proof of placement. Replay never consults the host cache. |
| `M` | Observed first, then Tab for **Size a special mirror**. The 2.1 residual stays labelled computed. The classic combined layout remains the default. |

### Dataset treemap

Turn on **Treemap** in F2 to replace the dataset list. It is off by default
and needs neither Advanced views nor extra reads. Press Tab to switch back
and forth without losing your place. Use the list for inspection keys.

- ↑/↓ or `k`/`j` moves through tiles in sort order. Enter or → opens a
  child. Backspace or ← returns to the parent. Enter on a bucket or an
  `N smaller` group takes you to the corresponding list row.
- `s`, `n` and `C` size tiles by USED, sorting by usage, name or compression.
  `S` sizes and sorts by each dataset's own snapshot bytes. Repeat to reverse.
- USED counts immediate children once, plus the parent's own data, snapshots
  and refreservation. A residual accounts for bytes not explained by visible
  rows. Zero and unknown sizes stay in the list. Areas are approximate:
  tiles reserve room for labels, and small rows share a tile.

### Block inspector (`i`)

With F2 **Advanced views** and **Show opt-in zdb** enabled, `i` opens
Info on a dataset, zvol, snapshot or scanned Files row. The dataset
properties are still there. With advanced views off the original bindings
are unchanged. No extra columns, no automatic zdb reads.

1. Press Tab or `2` to review sizing. A cache hit instead opens the saved
   observation. `r` always returns to a plan. Review all commands with
   Page Down. Two presses of Enter authorize the displayed topology and
   object-size reads, not the pointer walk.
2. Check the selected object IDs, coverage and pointer estimate. Press
   Enter twice again for the listed full-printer batches. Esc cancels;
   Esc again, `q` or `i` returns to the original selection.
3. Use Tab, Shift+Tab or `1`–`5` for Info, Blocks, Encoding, Placement and
   Age. Scroll within a page using the normal arrow/page keys.

Blocks counts references, **not owned or reclaimable bytes**. L0 is file
or volume data. Indirect levels, directory ZAPs and spill blocks are
separate. Gaps are conservative: birth-zero holes may be omitted. The
current recordsize or volblocksize is a comparison, not the observed
layout. Encoding uses each pointer's codec and LSIZE/PSIZE ratio.
Placement joins actual DVA top IDs, separating data from metadata.
Copies aren't mirror members. Neither the BP dedup flag nor an old birth
proves ownership. BRT sharing remains unknown. Age uses transaction groups,
not wall time, and compares L0 bytes against the newest snapshot TXG.

A folder needs a completed Files scan. The directory itself counts as
metadata. Hard links count once, nested mounts and symlinks aren't followed.
A filesystem or snapshot uses a bounded object-table pass and inspects
selected payload and directory objects, not arbitrary internal ZAPs or a
pool traversal. More than 1,024 eligible objects triggers a deterministic
size-stratified sample. Totals describe that sample only. Above the hard
limits, use a smaller subtree or file. See [scope and limits](DESIGN.md#object-inspection-boundary).

### Dataset evidence (`i` → `6`)

With Advanced views and Show opt-in zdb enabled, select a filesystem,
zvol or snapshot and open **Objects**. Files and folders keep their existing
five tabs. No background zdb requests. The page opens the newest matching
local result, or prepares a count plan. `r` prepares a fresh count.

1. Review `-d`, then press Enter twice. This reports the selected objset's
   creation TXG, referenced bytes and object count. Even this read can
   verify a clone's entire livelist and abort on a mismatch.
2. Press `o` for the `-dd` object table or `l` for the `-ddd` table with
   list summaries. Each plan needs its own two Enter presses. Esc cancels.
   Scroll with the arrow or page keys. Changing focus or resizing disarms.
3. Read the ranking as **reported dsize by object type**. Plain files and
   zvol data are included, not classified as metadata. Object 0 and
   negative accounting IDs are separate. Slots and objects need not match:
   large dnodes occupy multiple slots.

For a snapshot, the interval starts at its predecessor and ends at the
selected snapshot. For a head, it starts at its latest snapshot or clone
origin. Inspect another snapshot to see its own interval. A modern deadlist
can have zero bytes and several TXG keys. Missing remap or live summaries
are not zeros. A clone livelist is head-wide, not a snapshot delta.
**Do not sum these lists or treat them as reclaim.** The Snapshots view's
`r` dry runs remain the reclaim measurement. A previously measured oldest
prefix is shown separately when available.

Reads are bounded to 65,536 ordinary objects, 12 MiB of table output and
30 seconds. Counts expire after five minutes. `o` (`-dd`) can read through
an active ZIL. If `l` (`-ddd`) encounters a record that can print names or
xattrs, retry after a TXG sync or inspect a snapshot. See the [reader contract](DESIGN.md#dataset-census-boundary).

### Pool evidence (E)

Enable **Advanced views** and **Show opt-in zdb** in F2. `E` on a pool,
dataset or topology opens the selected pool’s kernel feature matrix and
checkpoint allocation. Opening it never starts zdb. Choose a source:

| Key | Observation |
| --- | --- |
| `s` | Current kernel `zpool status -t`: scan, checkpoint, removal, mappings and device health when reported. No zdb. |
| `c` | `-C` MOS configuration via the pinned pool cache. `V` also shows this separate, timestamped tree after viewing it. |
| `u` | `-u` selected uberblock, TXG, timestamp, MMP and checkpoint fields. A checkpoint TXG alone does not prove an active checkpoint. |
| `l` | `-l` label groups for one verified data device. Choose another member with `[` or `]`. |
| `b` | `-lu` includes the selected device's uberblock ring. These are candidates, not the selected pool uberblock. |
| `f` | `-dddd` on MOS object 1 resolves the read, write and optional enable-TXG ZAP IDs. Review and confirm the resolved command separately. Zero references and missing counts are distinct; neither is a byte value. |
| `z` / `Z` | Selected dataset intent-log header, then counts from a separate read. |
| `H` | Command history: host time and category, no TXGs. |
| `I` after `H` | Internal events via `zdb -h`, including TXGs where printed. |
| `d` / `D` | `-D` dedup table classes and sizes, then `-DD` reference histogram. |
| `t` / `T` | `-T` block cloning totals or `-TT` per vdev, on 2.2 and 2.3. |
| `1` | `-m` slab geometry, flushed space maps, log maps and removal summaries. |
| `2` | `-mm` also reads stored free-region histograms and fragmentation. |
| `3` | From a fresh `1` or `2` result, plan `-mmm` for the selected top-level vdev only. |

Review the exact command on screen. **Enter twice** confirms only that
command. Resize, blur or any other key disarms the plan. Esc cancels. `r`
requests a fresh plan, not a traversal. A cache hit shows the timestamp;
counts require fresh object-ID resolution even when loading a cached matrix.
Only sanitized fields go to the private local cache. Treat command previews,
GUIDs and screenshots as sensitive. `--record` and `--replay` disable the
history and streaming zdb actions. No key loading, discovery, fallback to a backup cache, or
checkpoint open. `cachefile=none` leaves the kernel views available.

See the [execution and disclosure contract](DESIGN.md#pool-evidence-boundary).

### Intent log and pool history (E → z, Z, H or I)

`z` shows the selected filesystem or volume's claim and replay fields.
If the header is cached, press `r` for a new plan. Within five minutes of
reading a live header, press `Z` to plan a separate read of surviving record
counts. A missing chain does not mean there were no synchronous writes.

`H` previews `zpool history POOL` as the login user. If permission is
denied, restart with `--sudo` to use `sudo -n zpool history POOL` instead.
No automatic retry or `-i`/`-l` flags. From the `H` plan or result, `I`
previews `zdb -U CACHE -P -h POOL` for internal events and available TXGs.
Each read needs **Enter twice**. `H` does not require a zdb cache file.

Both reads stop at 64 MiB, 4 KiB per line or 60 seconds. A shorter
`--timeout` (default 30 seconds) applies to `H`, `--zdb-timeout` to `I`.
`H` also stops above 1,000,000 lines. On a large SCALE 25.10 / OpenZFS
2.3.9 pool, command history took 5 s for 18,613,427 bytes (169,820 lines).
Internal history took 29 s locally for 1,100,695,664 bytes (35,167,380
lines), mostly ioctl details. Use `H` if `I` exceeds the limit.

Each view summarizes all printed events by category, then lists the last
16,384 events, newest first. Each has a separate 4 MiB sanitized cache.
An incomplete read never replaces a good result. Times are local to the
source, with no time zone in the output.
History can wrap or omit records; counts of lost events are unknown.
A category is not proof that an operation succeeded. No command text,
property values or ioctl payloads are saved.
Unrecognized framing (including some multiline values) stops the read.
See [limits and supported builds](DESIGN.md#intent-and-history-boundary).

### Sharing (E → d, D, t or T)

The opening screen uses inventory only. Dedup and block cloning are pool
figures. The two compression rows compare the selected dataset's referenced
and inclusive measurements. `?` means unknown, not zero savings. OpenZFS
2.1 has no block-cloning statistics.

Press `d` for the dedup table summary. Review the command and press Enter
twice. `disk` is physical space and `fill` is a block-fill measure, **not
RAM use**. On 2.1 and 2.2 these are truncated bytes per entry. On 2.3
they are total bytes. A fast-dedup log may overlap the ZAP table.

From a fresh summary press `D` for the aggregate histogram. A cached summary
needs `r` and a new confirmation first. Bucket 4 covers 4 through 7 references.
Read allocated and referenced blocks, logical size, physical size and disk
size side by side. These quantities are rounded by ZFS, even with `-P`.
On 2.2 and 2.3 press `t` for the block reference table (BRT) or `T` for
per-vdev reference counts, used and saved bytes. No address lists.

Each read opens the pool and can use GiB of RAM on the source. The histogram
requires a live summary no older than five minutes, at most 65,536 entries,
and at most 32 MiB each for disk including log length and for fill. On 2.3
all sharing reads require a reported table size at or below 32 MiB. See
[limits and producer versions](DESIGN.md#sharing-boundary).

### Metaslabs (E → 1 or 2, then optionally 3)

Use `[` / `]` to switch top-level vdevs. `Tab` / `Shift+Tab` cycle through
the slab table, vdev and pool histograms, log maps and removal evidence.
Move through slabs with the arrows, Page Up/Down, Home or End. Each cell
represents one slab in address order, not a position on a platter. The
brackets mark the focused slab. `·` means zero, `░▒▓█` mark increasing
quarters, and `?` means unknown. The two rows show occupancy and
fragmentation independently. At narrow widths the footer gives the focused
slab’s range, map length, segment count and largest free run.

**Read the epoch labels before comparing values.** With pending log changes,
`F` means flushed only (map allocation, free space, occupancy and reconstructed
runs); `U` includes unflushed changes (stored histogram and fragmentation).
The stored and reconstructed histograms use separate scales and report slab
coverage. A missing histogram is not a count of zero. A bucket starts at its
printed size and ends just below twice that size. Pool counts include all
reported allocation classes. The unflushed TXG is a transaction number.

Map length is stream length, not backing allocation. Size is free plus map
allocation; a missing map object contributes zero allocation. dRAID can use
less than the nominal `1 << shift`. The 2.3.9 header supplies the shift;
on older output a separately viewed `c` capture can provide a reference.
These printers do not report allocator weight. Log and removal pages show
counts and birth TXGs, never extent mappings. This is not the current kernel
free tree or a leak check.

For reconstruction, open `1` or `2`, choose a vdev with `[` or `]`,
then press `3`. A saved summary older than five minutes or from before the
latest inventory refresh is display-only. Press `r` on the summary and
confirm a new read. The plan shows the selected ID, slab count and total
space-map bytes. No deep read above 4,096 slabs or 512 MiB of map data,
or on an empty vdev. The reconstructed view has no pool histogram: return
to `1` or `2` for pool coverage or to select another vdev.

Even a scoped read opens the pool and can use substantial source RAM.
`-mmm` loads each selected slab’s ranges and still reads pool-wide log
maps. The summary estimates map bytes, not elapsed time or a hard I/O cap.
Live changes can abort zdb. `--zdb-timeout` bounds deep reads.
See [limits and source](DESIGN.md#single-vdev-reconstruction).

### Live meters (L)

Enable **Advanced views** and **Live meters** in F2. Return to the pool or
dataset list, select the pool and press `L`. Only the visible source polls.
Tab or Shift+Tab cycles sources; `1` through `9` select directly. Use ←/→
for devices and ↑/↓ to scroll. `q` or Esc stops polling. Help, setup,
Ctrl+Z, focus loss (on terminals reporting it), and insufficient display
space cancel the current subscription. Replay never polls.

| Key | Reading | Source |
| --- | --- | --- |
| 1 | Host ARC, target, min/max, MRU/MFU, data/metadata, L2ARC and interval hit rates | `arcstats` |
| 2 | Completed TXGs, dirty bytes at sync, open/quiesce/wait/sync durations | Pool `txgs` |
| 3 | Reported scrub, resilver, removal, rebuild, errors and leaf trim status | `zpool status -t P` |
| 4 | Pool and vdev operations and bytes per second | `-Hpvy` |
| 5 | Mean total, disk and queue waits (ms) | `-Hpvly` |
| 6 | Sampled pending/active depth by priority, not a histogram | `-Hpvqy` |
| 7 | Request-size buckets, individual vs aggregate | `-Hpvry` |
| 8 | Wait buckets, inclusive upper bound in ns, total vs disk vs queues | `-Hpvwy` |
| 9 | Cumulative trim bytes written, skipped and failed, not throughput | Pool `iostats` |

Keys 4–8 run exactly `zpool iostat FLAGS P 1 1`: `-y` omits the initial
lifetime report, leaving one one-second sample, not a continuing process.
Do not add total and disk waits. Zero histogram bins are hidden. Time series
show the newest sample on the right; hit rates use a fixed 0–100% scale,
other trends scale to their visible peak. `·` is a gap; `?` means unknown.
A missing counter, counter reset or idle interval is not a 0% hit rate.

Refresh is 1–60 seconds (default 5). Throughput, latency and queue queries
already wait one second, so their minimum start interval is 2 seconds.
Status has a 15-second minimum and histograms 10 seconds. Only committed
TXGs enter the history. A failed poll keeps the last good gauges marked
stale and breaks the rate baseline. Slow ticks are skipped; failures back off for
60 seconds. The runner bounds each request to 5 seconds or a shorter CLI
timeout and 2 MiB combined output. No meter invokes sudo, zdb, a file scan
or a reclaim probe. `--ssh` launches an SSH client per query but reuses the
existing ControlMaster socket. This opens a channel, not a new login while
the master lives. `--record` writes every query; limit recording sessions.

Linux and QuantaStor use `/proc/spl/kstat/zfs/arcstats` and the pool’s
`txgs` and `iostats` under that same directory. FreeBSD uses
`sysctl -q` on `kstat.zfs.misc.arcstats`, `kstat.zfs.P.txgs` and
`kstat.zfs.P.misc.iostats`. Dotted pool names are ambiguous in sysctl keys.
Unsupported feeds are unavailable rather than replaced with another source.

### Reading the waterfall

These are three related comparisons, **not one subtraction chain**:

1. For normal vdevs sum leaf SIZE once and compare with top-level SIZE.
   Mirrors contribute one top SIZE, not one per copy. For direct leaves
   with reserved ends use the pool SIZE only when all capacity is normal.
   For RAIDZ model a 128 KiB record at the reported pool ashift. With `w`
   columns, `p` parity columns and sector size `s`, use `d = 131072 / s`
   data sectors, `q = p × ceil(d / (w − p))` parity sectors, and `n = d + q`
   rounded up to a multiple of `p + 1`. Padding is `n − d − q`. Scale the
   parity and padding shares by `SIZE / n`. The ZFS fixed-point capacity
   estimate is `floor(SIZE / 512) × floor(131072 / (n × s / 512))`.
   For the resulting normal-class sum `D`, show the stock slop **model**
   `max(min(D >> 5, 128 GiB), min(D / 2, 128 MiB))`. This assumes no
   embedded-log discount or nonallocating space. Actual geometry, expansion,
   sharing, tunables and record mix can differ. Unknown geometry stays unknown.
   See [RAIDZ](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/module/zfs/vdev_raidz.c#L1561-L1575),
   [deflation](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/module/zfs/vdev.c#L1922-L1928)
   and [slop](https://github.com/openzfs/zfs/blob/494aaaed89cb9fe9f2da3b6c6f465a4bc9f6a7e1/module/zfs/spa_misc.c#L1818-L1844).
2. The signed gap is `pool ALLOC − root USED`. Neither parity nor slop
   can be isolated from that difference. Inventory commands are not atomic.
3. `USED = usedbydataset + usedbysnapshots + usedbychildren + usedbyrefreservation`
   plus any displayed residual. Never subtract reservation settings again.
   The lab's thick volume used 57,344 bytes itself and 1,092,558,848 bytes
   through refreservation, for 1,092,616,192 bytes total.

## Browse files

Open a filesystem and press Enter on `[own data]`, or press `f` on the
filesystem. Check the displayed command before confirming. Press Enter twice
when referenced space exceeds 50 GiB or is unknown. Esc cancels. Use Enter
to descend, `..` or Left to go up, `a` to rank by apparent instead of
allocated size, and `R` to preview a fresh scan. Completed walks are cached
in this browser session by dataset GUID with their scan time.

`ncdu-zfs files DATASET` prints totals and the ten largest top-level entries.
`--json` adds exact bytes and an apparent-size histogram of regular files.
Names use Go-style escapes for control characters, backslashes and invalid
UTF-8. `--record` stores raw paths, so keep recordings private and outside
the scanned tree.

The walk reads metadata, not file contents. It requires a mounted filesystem
with an absolute mountpoint other than `/`, never uses sudo, skips root `.zfs`
and child datasets, and does not follow symlinks. Hard-linked bytes count
at the first name visited. Apparent/allocated is approximate: holes,
compression, directory blocks and delayed accounting all affect it. It is
not a reclaim estimate. The walk is live, not atomic. Unreadable paths or
vanished files can leave **INCOMPLETE** totals. You can browse them, but the
browser never caches them. Check `incomplete` in JSON even on success:
`error_count` counts diagnostic lines, `stderr_sample` holds up to 4 KiB.
A changed mount, malformed listing, timeout (`--scan-timeout`, default 30m)
or more than two million entries aborts the scan. `--timeout` still applies
to ordinary queries, including mount checks.

## Pool metadata (opt-in)

Press `M` on a pool or from a dataset. An existing capture for this pool GUID
and host opens with its age. Otherwise the browser shows the exact `zdb`
command and allocated size. A traversal is read-only but can generate heavy
I/O for hours. **Press Enter twice to start**; Esc cancels. If the host
requires root, start the browser with `--sudo`. Even a preview then runs
`sudo -n test -f CACHE` and `sudo -n test -s CACHE` so it can check a
root-only cache directory. This applies to all zdb views and the CLI.

For least-privilege sudoers, grant `NOPASSWD` for both the exact zdb
commands you need and the two `test` commands with your pool's cache path.
On TrueNAS SCALE these are `/usr/sbin/zdb` and `/usr/bin/test` with
`/data/zfs/zpool.cache`. On FreeBSD check for `/usr/local/sbin/zdb` or
`/sbin/zdb` and `/bin/test`. For privileged checks under `/etc/`, only
`/etc/zfs/` paths are allowed. A failed check blocks zdb.

Privileged zdb and command history require a PTY. Without `--sudo`,
both use a separate SSH connection and stop when its input closes.
Esc or Ctrl-C cancels a traversal. If local sudo has not exited after
five seconds, the browser reports its PID so you can check whether the
read is still running.

Use `?` or `h` for the calculations and `r` to preview a new traversal.
Results include the special allocation at capture time, top metadata types
and levels, and bounded mirror sizes. Widen the terminal to see raw disk
requirements. `i` on a dataset shows its layout and copies settings.

For offline inspection without ZFS:

```sh
./ncdu-zfs metadata --from testdata/zdb/2.2.2.txt tank
```

## Snapshot reclaim

`UNIQUE` is ZFS `used` for a snapshot. `HELD` is the additional space it
frees once all older snapshots are gone. Press `r` to measure prefixes and
`h` to rank by held bytes. Unknown marginals stay `?` across sampling gaps.
Holds and clones stop a prefix; hold tags and clone names explain why.

- `T` finds the smallest oldest-first prefix by bisection. Enter `500MiB`,
  `10%` of snapshot space, or `avail+20G` for 20 GiB more space. The last
  form targets that many reclaimable bytes; quotas and reservations can
  keep actual AVAIL from growing by the full amount.
- Space toggles individual marks. In chronological order, press `v` and
  move, or use Shift+Up/Down. Enter measures one contiguous range with a
  single dry run. Disjoint ranges are not added together. `u` clears marks.
- After a successful measurement, `c` previews the verify and destroy
  commands. `y` requests OSC 52 clipboard copy of the manual command without
  a newline. If unsupported, select the text instead. **The browser never
  executes that command.** Verify the range again before taking action.
- `x` asks before exact mode above 200 snapshots. Adaptive progress shows
  an upper bound. Esc cancels; `R` clears session estimates and measurements
  and refreshes inventory.

## Try it without ZFS

```sh
go build ./cmd/ncdu-zfs
./ncdu-zfs --replay testdata/lab-zfs-2.2.2/report tank/snaptest2
./ncdu-zfs --replay testdata/lab-zfs-2.2.2/report report
./ncdu-zfs --replay testdata/lab-zfs-2.2.2/snaptest2 snapshots --target 200MiB tank/snaptest2
./ncdu-zfs --replay testdata/lab-zfs-2.2.2/churn-exact snapshots --exact --json tank/churn
```

These recordings come from synthetic workloads on an OpenZFS 2.2.2 lab VM.
Omit `--replay` to inspect local ZFS, or use `--ssh user@host` for a remote
system. `--timeout` limits ordinary queries (default `30s`);
`--zdb-timeout` limits traversals independently (default `12h`). `--record DIR`
captures raw output, including private names and user properties. Keep it
private. Replay never falls back to live commands. The `report` fixture
combines the lab inventory with `tank/snaptest2` prefixes, its hold tags
and the `s2%s4` range. Try `t`, `T`, `500MiB`, Enter, then `c`.
The other recordings contain only the commands for their target dataset.

`report [--json] [pool|dataset]` ranks datasets within the selected subtree.
Pool totals and ARC stats still refer to the pool and host, respectively.
Unknown numbers appear as `?` in text or `null` in JSON.

`snapshots [--json] [--exact] [--target SIZE] DATASET` uses only dry runs.
It stops before held or cloned snapshots. Above 64 unblocked snapshots it
samples unless you specify `--exact`. A target in bytes or IEC units asks
for the smallest oldest-first range that reaches it. The suggested destroy
command is **not executed**. Recheck the dataset and range before acting:
recordings and live measurements can go stale.

Public CI runs `go test -race -count=1 ./...` with cgo. For private builds, run it locally because the private runner lacks a C compiler.

## License

ncdu-zfs is licensed under the [MIT License](LICENSE). Release archives also
include [third-party notices](THIRD_PARTY_NOTICES.md) for the Go standard
library and the modules used by the three release targets.

After changing dependencies or the Go toolchain, regenerate the notices with
`bash scripts/third-party-notices.sh > THIRD_PARTY_NOTICES.md`. CI checks the
result. Missing licenses or unrecognized license text require review.
