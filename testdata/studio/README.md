# Studio replay

[Try the screenshots](../../docs/REFERENCE.md#try-the-screenshots) from a source checkout. The file walk, pool property and two meter samples come from one disposable Linux OpenZFS 2.2.2 pool.

We created a single 512 MiB file vdev with `cachefile=none`, `ashift=12`, `compression=lz4` and `atime=off`, then set `org.example:purpose=Video editing` with `zpool set`. We wrote random bytes to the media files, synced after each clip, extended a 2 MiB file to 128 MiB with a hole and wrote repeated text to `timeline.xml`. The file extensions describe the example, not playable media.

`io` is one `zpool iostat -Hpvy POOL 1 1` interval during the writes. `txgs` is a later read of `/proc/spl/kstat/zfs/POOL/txgs` with trailing spaces removed. The inventory and GNU `find` walk followed the final sync. The samples are not simultaneous or a benchmark. We verified that the mount lookup matched before and after the walk, then destroyed the pool and removed its backing file.

As in the [special mirror example](../special/README.md), the manifest keys pool-scoped command output as a single-pool inventory. We renamed the pool, mount and vdev to `studio`, `/studio` and `/vdevs/disk`. The two filesystem lookups share identical output. `walk` retains the NUL-separated records. No host ARC sample or other pool is included.
