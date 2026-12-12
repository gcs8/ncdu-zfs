# Installed zdb on imported LAB pools

[Design and safety boundaries](../../docs/ONDISK.md) · [object inspector and meter probes](inspector.md) · observed formats, **not a command allowlist**.

These are serial observations, not simultaneous snapshots or estimates for a customer's pool. Only the two disposable VMs were contacted. No appliance build was inferred from its marketing version. T, L and Q used Linux `zfs version` = `zfs-2.2.2-0ubuntu9.5` (`zfs-kmod-2.2.2-0ubuntu9.4`), `sudo -n` and the default cache. F used FreeBSD `zfs-2.1.14-1` (`zfs-kmod-v2023120100-zfs_f4871096b`), root and `-U /data/zfs/zpool.cache` before pool/dataset flags. Both used the installed `zdb`, **not** binaries from the source checkout. All four reported ONLINE, no checkpoint and multihost off before the run. `P` and `D` are single argv elements, including spaces.

|Key|P|D|LEAF for label reads|
|---|---|---|---|
|T|`tank`|`tank/snaptest2`|first online RAIDZ leaf|
|L|`lab pool`|`lab pool/My Data`|single file leaf|
|Q|synthetic QS-style file pool|its single child filesystem|single file leaf; not a QS appliance|
|F|`Dev-Pool`|`Dev-Pool/ncdu-zfs-lab`|first online mirror leaf|

LEAF came from `zpool status -P P`, never an arbitrary path. No `-U` for label reads. READ and WRITE were **51 and 52 on these pools**, looked up independently in MOS object 1; never bake them into a parser. T object 100 was selected from `-m`. The time is elapsed milliseconds from a monotonic clock on the VM around `timeout -k 2 25 zdb …` including Linux sudo startup, not network time. C locale, separate pipes. No writes to the targets by the harness. Cells: **ms / stdout bytes / stderr bytes / exit** before filtering. `—` = not attempted. Output excerpts below are not full captures.

|ID|Arguments following zdb and any cache option|T|L|Q|F|
|---|---|---:|---:|---:|---:|
|Z01|`-l LEAF`|81.301 / 1794 / 0 / 0|76.903 / 756 / 0 / 0|78.642 / 780 / 0 / 0|27.282 / 1119 / 0 / 0|
|Z02|`-lu LEAF`|71.859 / 10250 / 0 / 0|64.722 / 5238 / 0 / 0|73.294 / 4202 / 0 / 0|29.402 / 9717 / 0 / 0|
|Z03|`-P -C P`|1572.411 / 4362 / 0 / 0|1466.674 / 1049 / 0 / 0|1484.318 / 1078 / 0 / 0|1622.962 / 1522 / 0 / 0|
|Z04|`-P -u P`|1568.695 / 234 / 0 / 0|1469.996 / 234 / 0 / 0|1491.404 / 233 / 0 / 0|1589.363 / 238 / 0 / 0|
|Z05|`-P -M P`|1558.437 / 614 / 0 / 0|1476.754 / 888 / 0 / 0|1479.900 / 817 / 0 / 0|1608.351 / 890 / 0 / 0|
|Z06|`-P -MM P`|1528.416 / 1053 / 0 / 0|1443.310 / 888 / 0 / 0|1458.462 / 817 / 0 / 0|1594.594 / 890 / 0 / 0|
|Z07|`-P -m P`|1542.576 / 21519 / 0 / 0|1452.034 / 4349 / 0 / 0|1450.396 / 3937 / 0 / 0|1592.415 / 19578 / 0 / 0|
|Z08|`-P -mm P`|1551.274 / 29226 / 0 / 0|1487.396 / 9053 / 0 / 0|1441.500 / 7135 / 0 / 0|1611.980 / 55653 / 0 / 0|
|Z09|`-P -mmm P`|1512.639 / 52536 / 0 / 0|1488.188 / 13375 / 0 / 0|1459.023 / 10883 / 0 / 0|2587.663 / 87727 / 0 / 0|
|Z10|`-P -D P`|1530.539 / 19 / 0 / 0|1490.689 / 19 / 0 / 0|1461.506 / 19 / 0 / 0|1598.003 / 19 / 0 / 0|
|Z11|`-P -DD P`|1744.718 / 19 / 0 / 0|1487.619 / 19 / 0 / 0|1457.520 / 19 / 0 / 0|1593.670 / 19 / 0 / 0|
|Z12|`-P -DDD P`|1532.388 / 19 / 0 / 0|1470.954 / 19 / 0 / 0|1485.131 / 19 / 0 / 0|1629.054 / 19 / 0 / 0|
|Z13|`-P -h P`|1565.695 / 41807 / 0 / 0|1472.525 / 3909 / 0 / 0|1466.154 / 5420 / 0 / 0|1591.100 / 21387 / 0 / 0|
|Z14|`-P -ku P`|276.211 / 0 / 96 / 1|145.446 / 0 / 100 / 1|121.426 / 0 / 131 / 1|122.835 / 0 / 100 / 1|
|Z15|`-P -Lbbbs P`|2688.458 / 9647 / 77 / 0|1472.342 / 7806 / 0 / 0|1483.817 / 7759 / 0 / 0|1820.911 / 8608 / 0 / 0|
|Z16|`-P -dddd P 1`|1525.176 / 1562 / 0 / 0|1460.397 / 1563 / 0 / 0|1483.871 / 1564 / 0 / 0|1601.076 / 1770 / 0 / 0|
|Z17|`-P -mmmm P 0 0`|1510.949 / 60970 / 0 / 0|1459.209 / 51239 / 0 / 0|1469.408 / 38991 / 0 / 0|1680.289 / 930994 / 0 / 0|
|Z18|`-P -d D`|1555.848 / 69 / 0 / 0|1453.115 / 68 / 0 / 0|1460.792 / 131 / 0 / 0|1614.607 / 84 / 0 / 0|
|Z19|`-P -dd D`|1569.362 / 1220 / 0 / 0|1457.039 / 1048 / 0 / 0|1444.861 / 1195 / 0 / 0|1641.201 / 1379 / 0 / 0|
|Z20|`-P -ddd D`|1566.936 / 1259 / 0 / 0|1462.750 / 1087 / 0 / 0|1460.807 / 1234 / 0 / 0|1639.984 / 1431 / 0 / 0|
|Z21|`-P -dddd D`|1607.690 / 5614 / 0 / 0|1460.466 / 4832 / 0 / 0|1466.299 / 5478 / 0 / 0|1633.003 / 4446 / 0 / 0|
|Z22|`-P -i D`|1542.167 / 155 / 0 / 0|1450.844 / 68 / 0 / 0|1485.860 / 131 / 0 / 0|1732.545 / 170 / 0 / 0|
|Z23|`-P -T P`|1539.072 / 11 / 0 / 0|1481.949 / 11 / 0 / 0|1451.508 / 11 / 0 / 0|—|
|Z24|`-P -TT P`|1538.059 / 11 / 0 / 0|1471.529 / 11 / 0 / 0|1459.779 / 11 / 0 / 0|—|
|Z25|`-P -TTT P`|1751.016 / 11 / 0 / 0|1462.958 / 11 / 0 / 0|1465.978 / 11 / 0 / 0|—|
|Z26|`-P -TTTT P`|1561.124 / 11 / 0 / 0|1450.267 / 11 / 0 / 0|1445.424 / 11 / 0 / 0|—|
|Z27|`-P -ddd D@s1`|1562.520 / 1178 / 0 / 0|—|—|2618.205 / 1256 / 0 / 0|
|Z28|`-P -dddd P READ WRITE`|1585.164 / 2061 / 0 / 0|1463.055 / 2033 / 0 / 0|1460.110 / 2042 / 0 / 0|1640.196 / 1863 / 0 / 0|
|Z29|`-P -ddddd D 0`|1588.644 / 1709 / 0 / 0|1473.423 / 1580 / 0 / 0|1450.950 / 1673 / 0 / 0|1622.529 / 50040 / 0 / 0|
|Z30|`-P -ii D`|1572.107 / 156 / 0 / 0|1461.583 / 68 / 0 / 0|1471.388 / 131 / 0 / 0|1610.773 / 171 / 0 / 0|
|Z31|`-P -Lbbb D`|1559.601 / 69 / 0 / 0|1460.899 / 68 / 0 / 0|1477.839 / 131 / 0 / 0|1614.309 / 84 / 0 / 0|
|Z32|`-P -dddd P 100`|1570.766 / 609 / 0 / 0|—|—|—|
|Z33|`-P -ddd tank/clone-s2`|1584.670 / 1317 / 0 / 0|—|—|—|
|Z34|`-P -Lb P`|—|1475.973 / 605 / 0 / 0|—|—|
|Z35|`-P -Lbb P`|—|1497.758 / 5033 / 0 / 0|—|—|
|Z36|`-P -Lbbbb P`|—|1480.069 / 22758 / 0 / 0|—|—|

## What a successful exit did not establish

- `-ku` returned 1 and internal error 1026 on every pool without a checkpoint. This is a failed historical-state open, not evidence of damage. No checkpoint was created or reverted. No trial timed out. `-Lbbbs` on T wrote progress to stderr and completed successfully.
- `-P -Lbbb D` returned 0 and a dataset header, **not** a dataset BP census, on all four. `-P -dddd P 100` identified a space-map object and bonus, not an allocation ledger. `-mmmm P 0 0` still dumped pool log maps, including 930,994 stdout bytes on F. `-MM` on T added special, not log. Empty DDT and BRT are not positive-format fixtures. No populated BRT/DDT, nonempty replay log, active removal, checkpoint or RAIDZ expansion was manufactured.
- [Linux](linux.txt) and [CORE](core.txt) are deliberately discontinuous **line excerpts**, each section marked with its row ID. Omitted rows are not zeros. Line ends normalized and trailing blanks stripped; no history commands from other operators, device IDs, keys, DVA checksums, hostnames or inventory dumps. Only harmless Linux creation-history lines are retained. [Discovery controls](discovery.md) used a separate, newly created file pool.

## Kernel cross-check

A separate, later read of `zpool list -vp tank` reported 4,908,699,648 B pool ALLOC, 4,596,498,432 B for top RAIDZ and **312,201,216 B** for the special mirror. `feature@log_spacemap` was active; block cloning enabled with `bcloneused=0`, `bclonesaved=0`, `bcloneratio=1.00`. T Z15 separately reported **344,383,488 B** special. This is a discrepancy across observations, **not proof of its cause**. The live Linux pool kstat directory included `txgs`, `guid`, `state`, `iostats`, `multihost`, `reads`, `dmu_tx_assign` and `objset-0x…`. F also had active log spacemaps; `sysctl -aN kstat.zfs` names included `kstat.zfs.Dev-Pool.txgs`, `kstat.zfs.misc.arcstats`, `kstat.zfs.misc.metaslab_stats` and `kstat.zfs.misc.zil`.
