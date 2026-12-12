# ncdu-zfs

An ncdu-style terminal browser for ZFS: where pool space went, which snapshots
hold it, how many you would need to destroy to get space back, compression,
metadata and special-vdev sizing. Read-only by design.

Targets TrueNAS SCALE, TrueNAS CORE/FreeBSD, generic Linux and OSNEXUS
QuantaStor. Works locally or against a remote box over `--ssh`.

Status: under construction. See [DESIGN.md](DESIGN.md).
