# Allocator parser samples

Selected `zdb -U CACHE -P -mmm POOL` rows from test pools on Linux
2.2.2 and FreeBSD/CORE 2.1.14. Kept the first two slab records from
each vdev and the entire log section. Reduced the declared slab count to
two to match the excerpt. Dropped trailing whitespace.
`linux-removal-m.txt` is the complete `-m` layout (trailing whitespace
removed) from a separate Linux 2.2.2 file-backed test pool after
removing its first top-level member.
The 2.3.9 header, sentinel and two-birth examples are constructed from
`cmd/zdb/zdb.c` in tests, not taken from live 2.3.9 output.
