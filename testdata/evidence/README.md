# Evidence parser samples

These are reduced **lab** observations, not executable recordings. Linux
2.2.2 and FreeBSD/CORE 2.1.14 used explicit cachefiles. Modes: `-P -C`,
`-P -u`, `-P -l`, `-P -lu`, `-P -dddd P 1`, then `-P -dddd P READ WRITE TXG`.
Retained the first two ring entries, object headers and feature rows. Removed
machine, path, device, salt, root-pointer and unrelated directory fields.
GUIDs are stable synthetic ordinals within a sample set; guid_sum is also
synthetic. Tests add the 2.3.9 BP and reflow fields from the upstream printer,
not a claimed vendor capture. No production evidence is included.

The `linux-aux-*` pair comes from a separate disposable file-backed 2.2.2
pool with one data member, a hot spare and L2ARC. Neither auxiliary array
appeared in the MOS config or the member label. `linux-hole-config` was
captured after removing those two devices, adding a SLOG, adding another
data member and removing the non-final SLOG. Only selected structural
fields remain; the pool name and numeric identifiers are synthetic. The
label test adapts the file leaf to a disk because the product deliberately
refuses file-device label reads. Nested auxiliary arrays and active dRAID
spares in tests are synthetic compatibility cases, not lab observations.
