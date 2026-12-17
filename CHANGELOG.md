# Changelog

## [1.0.1](https://github.com/gcs8/ncdu-zfs/releases/tag/v1.0.1) (2026-12-17)

- With `--replay`, live meters (`L`) show the last recorded sample for pool feeds 2 through 9 instead of an empty view. Replay still never polls. Use `A` for a recorded ARC reading.
- With `--replay`, the meter screen no longer shows live polling labels, and losing terminal focus no longer clears it.
- New `testdata/studio` replay with a file walk, a pool user property and recorded I/O and TXG samples. Fixed broken links in the README and guides, updated install notes and added screenshots for the file walk, pool properties, meters, timeline, ancestry, ARC, inspector, pool evidence and placement detail.

## [1.0.0](https://github.com/gcs8/ncdu-zfs/releases/tag/v1.0.0) (2026-12-16)

- First stable release. The code is the same as 1.0.0-rc.6; the README install lines now install stable releases by default.

## [1.0.0-rc.6](https://github.com/gcs8/ncdu-zfs/releases/tag/v1.0.0-rc.6) (2026-12-15)

- Use `--zdb-output-limit SIZE` to change the placement output cap per table or type. The defaults remain 2 GiB, or 8 GiB for zvol trees. `Incomplete` shows the byte cap and how to raise it. For these overruns the JSON and cache `unavailable` message now includes the cap, for example `output limit (67108864 bytes)`.
- `metadata` and `placement` now count `other ZAP` leaves as metadata alongside their indirect blocks. This can increase computed totals, special-class estimates and placement bytes, and change offender rankings. In JSON rankings, `other ZAP (indirect)` becomes `other ZAP`. The JSON `how.metadata` text no longer lists `other ZAP` as excluded. A supplied `Metadata Total` still takes precedence. `report` is unchanged.

## [1.0.0-rc.5](https://github.com/gcs8/ncdu-zfs/releases/tag/v1.0.0-rc.5) (2026-12-15)

- `placement` now ranks datasets by metadata on normal vdevs, summarizes smaller amounts and flags possible spill. Use `--all` for every row or `--detail` for per-type counts. In `M` → `p`, Enter opens a row, Esc returns and `a` toggles all rows. JSON is unchanged.
- Fixed `--zdb-timeout` for placement tables and groups. Each still defaults to three minutes. Incomplete results identify timed-out groups and the limit to raise.
- Durations on screen and in text output are rounded (for example `1.8s` or `1h13m55s`). JSON keeps exact `duration_ns`.
- Added snapshot and special vdev demos, sizing and placement screenshots, and an offline example where `M` then `p` opens a bundled placement result.

## [1.0.0-rc.4](https://github.com/gcs8/ncdu-zfs/releases/tag/v1.0.0-rc.4) (2026-12-15)

- The block inspector now accepts freed holes beyond the end of a truncated file or trimmed volume and includes them in the hole and pointer counts.
- `placement [--json] POOL` and `M` → `p` show metadata on special and normal vdevs by live dataset and type, including how much predates the special class. The report labels estimates, sample sizes and coverage against a cached metadata traversal. [#68](https://github.com/gcs8/ncdu-zfs/issues/68)

## [1.0.0-rc.3](https://github.com/gcs8/ncdu-zfs/releases/tag/v1.0.0-rc.3) (2026-12-15)

- `metadata` and `M` show special-class allocation before a traversal, elapsed time and available `zdb` estimates during it, and timing in results, JSON and cache. Running as root with `sudo` or `doas` puts all ncdu-zfs caches under root's home. Metadata saves show the location. Use `--sudo` from your account to keep your own cache. [#64](https://github.com/gcs8/ncdu-zfs/issues/64)
- `install.sh` installs or updates ncdu-zfs from a GitHub release after checking its SHA-256. Run it again to update. See [Install](README.md#install).

## [1.0.0-rc.2](https://github.com/gcs8/ncdu-zfs/releases/tag/v1.0.0-rc.2) (2026-12-14)

- Pool user properties now come from every pool. On OpenZFS 2.2, `zpool get all` without pool names lists user properties for the first pool only. Press `i` in the pool list to see them; `report --json` includes them in `pools[].user_properties` when set. [#54](https://github.com/gcs8/ncdu-zfs/issues/54)
- On OpenZFS 2.2 and later, a pool exported while it's being read is dropped from the results, as on 2.1, instead of failing the read. [#55](https://github.com/gcs8/ncdu-zfs/issues/55)
- Release candidates are published as pre-releases.

## [1.0.0-rc.1](https://github.com/gcs8/ncdu-zfs/releases/tag/v1.0.0-rc.1) (2026-12-14)

- The pool browser and text report now say `No ZFS pools found.` when the host has no pools. Over SSH the message identifies the host. [#56](https://github.com/gcs8/ncdu-zfs/pull/56)
- `report --json` returns `pools: []` when no pools exist.
- If a dataset disappears between property reads while opening `i` or the inspector, the browser now says `Dataset changed; press R to refresh` instead of silently doing nothing. [#55, item 1](https://github.com/gcs8/ncdu-zfs/issues/55)

## [0.4.1](https://github.com/gcs8/ncdu-zfs/releases/tag/v0.4.1) (2026-12-14)

- Cancel remote meter queries when polling stops.
- Recheck cached snapshot panels and reject detected dataset swaps and clone promotions during loading.
- Separate accounting values from free-form property text so ambiguous rows can't change reported space. Warn when text has to be withheld.
- Validate the full `zdb` block histogram and keep raw traversal output out of new caches and recordings. [Older cache cleanup](SECURITY.md#local-data)

## [0.4.0](https://github.com/gcs8/ncdu-zfs/releases/tag/v0.4.0) (2026-12-14)

- Faster startup and reports on large pools. The browser loads full properties and snapshots on demand. Reports skip datasets that can't affect the top snapshot ranking.
- Run up to three queries or reclaim probes concurrently. Reduce work for sampled curves, large inventories and long recordings.

## [0.3.2](https://github.com/gcs8/ncdu-zfs/releases/tag/v0.3.2) (2026-12-14)

- Summarize long pool histories by category and show the newest 16,384 events within the read limits.

## [0.3.1](https://github.com/gcs8/ncdu-zfs/releases/tag/v0.3.1) (2026-12-13)

- Find ZFS utilities over SSH even when a non-root login lacks `sbin` directories in its search path.
- Use the same sudo setting for `zdb` and its pool cache checks. Recognize TrueNAS SCALE pool members named by partition UUID when inspecting labels.

## [0.3.0](https://github.com/gcs8/ncdu-zfs/releases/tag/v0.3.0) (2026-12-13)

- Added F2 preferences, a treemap, space waterfall, topology, snapshot timeline, block-size bands and optional live meters.
- Added opt-in inspection of block placement, dataset objects, pool configuration, labels, features, metaslabs, deduplication, block cloning, intent logs and history.
- Require an explicit pool cache file for `zdb`. Preserve cancellation and parsing errors during file walks.
- Adopted the MIT license and included third-party notices in release archives.

## [0.2.0](https://github.com/gcs8/ncdu-zfs/releases/tag/v0.2.0) (2026-12-12)

- Added the Files browser and `files` command for one mounted ZFS filesystem, locally or over SSH.
- Made release archives reproducible from both full and shallow tagged checkouts.

## [0.1.0](https://github.com/gcs8/ncdu-zfs/releases/tag/v0.1.0) (2026-12-12)

- First release of the read-only browser and CLI. Browse pools, filesystems, volumes and snapshots locally or over SSH. Print text or JSON reports and record queries for offline replay.
- Measure snapshot reclaim with dry runs, rank snapshots by marginal space and find the smallest oldest-first range that meets a target.
- Added optional pool metadata analysis and special-vdev mirror sizing.
