# Block printer observations

Reduced output from test pools on Linux 2.2.2 and CORE 2.1.14. `quick` and `full` are corresponding `-P -dd`
and `-P -dddddbbbbbb` batches for a temporary directory and four ordinary
files (compressed, tiny, sparse and empty). Removed the separate symlink
frame, root pointer, bonus descriptions, unrelated attributes, paths, key
material and checksums. Replaced every DVA offset with zero, not its vdev or
ASIZE. The other excerpts contain selected pointer rows only, not complete
walks. Synthetic tests cover hostile text, gang and the 2.3.9 redacted
embedded form. The excerpts omit filenames.
