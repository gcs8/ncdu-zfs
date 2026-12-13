# Allocator parser samples

Selected `zdb -U CACHE -P -mmm POOL` rows from the disposable Linux
2.2.2 and FreeBSD/CORE 2.1.14 VMs. Kept the first two slab records from
each vdev and the entire log section. Reduced the declared slab count to
two to match the excerpt. Dropped trailing whitespace. No appliance data.
`linux-removal-m.txt` is the complete `-m` layout (trailing whitespace
removed) from a separate disposable Linux 2.2.2 file-backed lab pool after
removing its first top-level member. The pool and files were cleaned up.
The 2.3.9 header, sentinel and two-birth examples are constructed from
`cmd/zdb/zdb.c` in tests, not claimed as live 2.3.9 output.
