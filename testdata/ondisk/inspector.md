# Object inspector and meter observations

[Design](../../docs/ONDISK.md#block-inspector) · [trimmed BP output](blocks.txt) · [pool evidence](README.md).

These 37 additional probes used the same two **disposable** VMs as the pool matrix. Prefix every T invocation with `sudo -n zdb -P` and F with `zdb -U /data/zfs/zpool.cache -P`. Same 25 s deadline plus 2 s grace. Measured VM process elapsed time including the timeout wrapper, not SSH RTT. Counts below are anchored offset/level **lines**, before interpreting hole, embedding, sharing or ASIZE. A zero line count on failed commands means no lines observed, not an empty object. All sizes in bytes. `D` and `O` below mean dataset and operand, not literal option letters.

|ID|VM|Mode|D|O|ms|out|err|exit|BP lines|L0|
|---|---|---|---|---|---:|---:|---:|---:|---:|---:|
|I01|T|`-ddddd`|`tank/small`|`26696`|1562.906|1091|0|0|1|1|
|I02|T|`-dddddd`|`tank/small`|`26696`|1545.902|1119|0|0|1|1|
|I03|T|`-dddddbbbbbb`|`tank/small`|`26696`|1553.025|1197|0|0|1|1|
|I04|T|`-O`|`tank/small`|`d27/f619`|189.899|144|0|0|0|0|
|I05|T|`-vvO`|`tank/small`|`d27/f619`|206.840|748|0|0|1|1|
|I06|T|`-ddddd`|`tank/home/alice`|`2`|1545.313|136464|0|0|961|960|
|I07|T|`-dddddbbbbbb`|`tank/home/alice`|`2`|1555.292|238346|0|0|961|960|
|I08|T|`-ddddd`|`tank/logs`|`2`|1547.631|1653|0|0|5|4|
|I09|T|`-dddddbbbbbb`|`tank/logs`|`2`|1545.805|2167|0|0|5|4|
|I10|T|`-dddddbbbbbb`|`tank/snaptest2`|`3`|1558.614|99209|0|0|401|400|
|I11|T|`-dddddbbbbbb`|`tank/snaptest2@s4`|`3`|183.732|389|39|1|0|0|
|I12|T|`-ddddd`|`tank/vol-thin`|`1`|1593.976|2672240|0|0|19220|19200|
|I13|T|`-dddddbbbbbb`|`tank/vol-thin`|`1`|1613.397|4652220|0|0|19220|19200|
|I14|T|`-ddddd`|`tank/clone-s2`|`2 3`|1552.336|334945|0|0|2404|2400|
|I15|T|`-bbb`|`tank/clone-s2`|`-`|1553.962|69|0|0|0|0|
|I16|F|`-ddddd`|`Dev-Pool/ncdu-zfs-lab`|`129`|1632.509|12811|0|0|81|80|
|I17|F|`-dddddd`|`Dev-Pool/ncdu-zfs-lab`|`129`|1608.137|12856|0|0|81|80|
|I18|F|`-dddddbbbbbb`|`Dev-Pool/ncdu-zfs-lab`|`129`|1597.262|25327|0|0|81|80|
|I19|F|`-O`|`Dev-Pool/ncdu-zfs-lab`|`D`|139.711|0|74|13|0|0|
|I20|F|`-bbb`|`Dev-Pool/ncdu-zfs-lab`|`-`|1639.117|84|0|0|0|0|
|I21|T|`-dd`|`tank/snaptest2@s4`|`-`|1564.301|1225|0|0|0|0|
|I22|T|`-dddddbbbbbb`|`tank/snaptest2@s4`|`3`|208.538|389|39|1|0|0|
|I23|T|`-dd`|`tank/snaptest2@s5`|`-`|1600.582|1136|0|0|0|0|
|I24|T|`-dddddbbbbbb`|`tank/snaptest2@s5`|`3`|1580.764|99212|0|0|401|400|
|I25|T|`-dddddbbbbbb`|`tank/snaptest2`|`3`|1589.872|99209|0|0|401|400|
|I26|T|`-dddddbbbbbb`|`tank/clone-s2`|`2 3`|1565.554|589833|0|0|2404|2400|
|I27|F|`-ddddd`|`Dev-Pool/ncdu-zfs-lab`|`27941`|1595.216|1442|0|0|5|2|
|I28|F|`-dddddbbbbbb`|`Dev-Pool/ncdu-zfs-lab`|`27941`|1596.736|2106|0|0|5|2|
|I29|F|`-O`|`Dev-Pool/ncdu-zfs-lab`|`relative path with space and LF`|97.462|0|102|13|0|0|
|I30|T|`-dddddbbbbbb`|`tank/clone-s2`|`-`|2521.400|599320|0|0|2421|2412|
|I31|T|`-dddddbbbbbb`|`tank/small`|`26033`|1544.164|37133|0|0|1|1|
|I32|T|`-dddddbbbbbb`|`tank/snaptest2@s5`|`-`|1590.061|830871|0|0|419|413|
|I33|T|`-dddddd`|`tank/vol-thin`|`1`|1645.223|2672588|0|0|19220|19200|
|I34|F|`-dddddbbbbbb`|`Dev-Pool/ncdu-zfs-lab`|`-`|1607.736|112972|0|0|1121|1113|
|I35|T|`-dd`|`tank/small`|`26696`|1582.028|216|0|0|0|0|
|I36|T|`-dd`|`tank/vol-thin`|`1`|1576.958|221|0|0|0|0|
|I37|F|`-dd`|`Dev-Pool/ncdu-zfs-lab`|`129`|1604.379|235|0|0|0|0|

## Independently observed inputs

Local `lstat` on regular files (not device-node inodes). ZFS properties queried separately via `zfs list -Hp` / `zfs get -Hp`.

|Case|Object|File size|st_blocks (512 B)|
|---|---:|---:|---:|
|special|26696|4096|9|
|large|2|125829120|245681|
|compressed|2|3488895|241|
|head|3|52428800|102381|
|core|129|10485760|20513|
|sparse|27941|67239936|65|

- T `tank/small`: recordsize 65,536, special_small_blocks 16,384, compression lz4. T `tank/home/alice`: recordsize 131,072. T `tank/logs`: recordsize 1,048,576, compression zstd. T `tank/vol-thin`: volsize 4,294,967,296, volblocksize 16,384. Its highest reported object span was 314,572,800 bytes; never use that as the virtual capacity.
- T `tank/snaptest2` object 3 exists on the head and `@s5`, not `@s4` in this test. Snapshot creation TXGs were 53 and 57 respectively. The repeated head and `@s5` excerpts match at the shown offsets; they do not establish whole-file exclusive ownership. The attempted `@s4` lookup returned 1 twice, even though it produced a dataset header. Revalidate IDs at the selected point in time.
- F used a native AES-256-GCM lab dataset. Its original file was object 129. A private test file with a space and newline in the basename had two 128 KiB extents starting at 0 and 64 MiB, and was removed by matching inode in a `finally` block. Object-level BP output succeeded without supplying any keys; both `-O` attempts returned 13. This does not isolate the effect of the newline. No key or recovery probes. `stat` on one F leaf showed group `operator` and mode `crw-r-----`; the actual test was run as root, not an operator-group privilege test.
- Samples retain the verbatim shape of selected lines **up to** checksum or salt/IV material, then cut the sensitive suffix. No raw object paths from `-d`, data, ACLs, key fields or command history. The `-m` top-vdev IDs are joined to `-C` by top-level ID, not child index within a mirror. The pool matrix and these object probes come from separate captures.

## Meter capability probes

Both VMs returned the TXG header `txg birth state ndirty nread nwritten reads writes otime qtime wtime stime`. Linux read `/proc/spl/kstat/zfs/tank/txgs` and `/proc/spl/kstat/zfs/arcstats`. CORE used `sysctl -q kstat.zfs.Dev-Pool.txgs` and enumerated names below `kstat.zfs.misc.arcstats`. The shared ARC keys seen were `size c mru_size mfu_size metadata_size data_size hits misses l2_hits l2_misses l2_size l2_asize`. `zpool status -g` and `-t` returned output on both. No QuantaStor probe.

The following exact one-interval probes used the installed `zpool iostat FLAGS P 1 1`, under a five-second test deadline. They are **not** newly allowed commands. Each exited 0, stderr empty. Compare the finite interval with the first report from `zpool iostat -Hpv P`, which was since-boot, not a fresh one-second rate.

|FLAGS|Linux T bytes / lines|CORE F bytes / lines|
|---|---:|---:|
|`-Hpvy`|438 / 11|188 / 4|
|`-Hpvwy`|10006 / 353|4140 / 156|
|`-Hpvry`|5236 / 164|2060 / 72|
|`-Hpvqy`|690 / 11|268 / 4|
|`-Hpvly`|636 / 11|268 / 4|
