# Evidence parser samples

These are reduced **lab** observations, not executable recordings. Linux
2.2.2 and FreeBSD/CORE 2.1.14 used explicit cachefiles. Modes: `-P -C`,
`-P -u`, `-P -l`, `-P -lu`, `-P -dddd P 1`, then `-P -dddd P READ WRITE TXG`.
Retained the first two ring entries, object headers and feature rows. Removed
machine, path, device, salt, root-pointer and unrelated directory fields.
GUIDs are stable synthetic ordinals within a sample set; guid_sum is also
synthetic. Tests add the 2.3.9 BP and reflow fields from the upstream printer,
not a claimed vendor capture. No production evidence is included.
