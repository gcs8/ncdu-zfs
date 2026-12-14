# Live meter parser excerpts

The test pools are `tank` (Linux OpenZFS 2.2.2) and `Dev-Pool` (CORE
OpenZFS 2.1.14).
Each `##` starts an independent sample. ARC and iostats include selected
counters; txgs has the header and final three rows. `zpool status -t`
leaf identifiers were replaced with disk ordinals. The remaining sections
come from `zpool iostat -Hpvy`, `-Hpvly`, `-Hpvqy`, `-Hpvry`, `-Hpvwy`
with the pool and literal `1 1`. First two rows for tables, first complete
pool for histograms. Retained spacing except trailing whitespace and blank
separators. TXGs and iostat sampled during a small temporary file write,
not a synchronized snapshot.
