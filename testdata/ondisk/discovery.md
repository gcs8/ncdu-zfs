# Linux lab control: direct discovery on an imported pool

[Interpretation and guardrails](../../docs/ONDISK.md#cacheless-discovery) · separate from the [four-pool measurements](README.md).

One new 512 MiB file vdev in an isolated directory below `/var/lib/ncdu-zfs-lab/`, 4 KiB sectors, 4 KiB records, compression and atime off. Created with `cachefile=none`, multihost off. Seeded with 64 MiB. **Only this disposable pool** briefly used a private cache path for a positive control. Copied that current config, restored `none`, synced and waited before the first comparison. No topology change. This does not test a stale spare, multipath or vendor patches.

All traversals used the installed Linux 2.2.2 `zdb [selector] -P -Lbbbs P` while imported, run as root with `LC_ALL=C`, 25 s limit and 2 s kill grace. `D` held only the file vdev. Durations include process startup and, where marked, tracing. Raw streams are not committed.

|Window|Selector|Exit|ms|stdout B|stderr B|BP count|Logical B|Physical B|Allocated B|
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|
|none-default|default (none)|1|48.728|0|63|—|—|—|—|
|normal-with-cache|`-U current`|0|1489.719|7271|0|16480|73058304|67445760|67985408|
|control-copy|`-U copy` (none)|0|1480.149|7271|0|16480|73058304|67445760|67985408|
|search|`-e -p D`|0|1477.764|7271|0|16480|73058304|67445760|67985408|
|writing-search|`-e -p D` traced|0|1948.128|7271|0|16480|73058304|67445760|67985408|
|post-search|`-e -p D` traced|0|1816.509|7271|0|17426|77072384|71324672|71876608|

## Before and after

Each observation compared `zdb -l LEAF` (text after trimming outer whitespace), the maximum printed `txg =` in `zdb -lu LEAF`, SHA-256 over the concatenated first and last 512 KiB (all four label regions including rings), and SHA-256 of every byte of the image. Both ends of each **quiet** interval matched in every field; one digest per interval below.

|Interval|Config TXG|Max uberblock TXG|What ran between observations|
|---|---:|---:|---|
|quiet-before → quiet-after|4 → 4|21 → 21|current private copy and direct discovery|
|writer-synced → post-after|4 → 4|26 → 26|traced direct discovery|

```text
quiet-before   label_text   ffcca65459fbf9fca02d268d52bf8f45418b25c07b2aafd00e5b072682fe1c83
quiet-before   label_bytes  a25e0e8e5111c7a0e62027d3aff0be6bcc147f258a16ecdda474b6f91a1430c4
quiet-before   image        38c6cbb4a30081fb7ee044dd25c6aa09d6803fef21b8c7ec777639f08ae7b80e
writer-synced  label_text   ffcca65459fbf9fca02d268d52bf8f45418b25c07b2aafd00e5b072682fe1c83
writer-synced  label_bytes  077540d0cca5cfe3674f34aeb21f584ffe6aebfaff185e323bc47e2b04aa3abe
writer-synced  image        ff425b2d026a359e482b4d15ae0ea496cad6ed34a07b6a58bce982b93473dc43
```

During the writing window a separate thread overwrote a rotating set of 64 KiB extents and called `fsync` after each. **52 writes completed during the traced invocation**. It still reported the old allocation. After the writer stopped and a pool sync completed, the uberblock TXG and image changed while configuration TXG and `-l` text did not. A label configuration TXG alone cannot prove quiescence.

For each traced walk `strace -f -yy` covered file syscalls, write/writev, pwrite64/pwritev/pwritev2, ftruncate and ioctl. In each trace, four opens mentioning the vdev were read-only; zero matching writable opens or write/truncate/rename/unlink calls. The independent workload was not a child of the tracer. This is evidence against a zdb-originated write on this build, **not** proof that an active disk stays unchanged, nor a guarantee against transient side effects or driver behavior. The workload and trace files were private lab artifacts. Verified the pool GUID, sole leaf and absence of children before teardown, then verified the pool and its directory were gone.
