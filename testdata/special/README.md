# Special mirror example

This is a separate synthetic `tank` from the snapshot example. See [Try the screenshots](../../docs/REFERENCE.md#try-the-screenshots) for playback. Run `python3 docs/screenshots.py` from the source root to rebuild the images offline with the versions listed in that script.

On Linux with OpenZFS 2.2.2, we used a temporary file-backed pool with a two-way 1 GiB mirror, `ashift=12`, `recordsize=16K`, compression and atime off. We wrote 1,024 files in `archive`, synced the pool, added a two-way 256 MiB special mirror, then wrote 256 files in `projects` and synced again. Each directory held 16 files alternating between 64 KiB and 4 KiB of nonzero bytes. That gives `archive` more than 300 multi-block files, so the report shows both sampled and exact counts.

We saved the filtered traversal from `--record DIR metadata --run POOL` and the complete cache from `placement --json POOL`, then destroyed the temporary pool. `metadata.blocks` is the filtered table, not the CLI summary. The manifest pairs it with the recorded timing, class counters and a minimal inventory from `zpool list`, `zfs list`, `zfs get` and `zfs version`. The pool and paths were renamed, the sudo prefix removed and the scoped inventory keyed as a single-pool replay. The counts and durations are from the reads, not a performance prediction.

`placement-<pool GUID>.json` is the corresponding complete placement cache, not the CLI JSON or a stream of object dumps. The browser checks the recorded pool name and looks up the file by GUID inside the replay directory. `--record` does not collect it automatically. Only combine results from the same pool and topology. Do not publish private recordings or caches.
