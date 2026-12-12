# ncdu-zfs

An ncdu-style terminal browser for ZFS: where pool space went, which snapshots
hold it, how many you would need to destroy to get space back, compression,
metadata and special-vdev sizing. Read-only by design.

Targets TrueNAS SCALE, TrueNAS CORE/FreeBSD, generic Linux and OSNEXUS
QuantaStor. Works locally or against a remote box over `--ssh`.

M1 provides `report` and `snapshots`. The interactive browser is planned for
M2. See [DESIGN.md](DESIGN.md) for the safety contract and roadmap.

## Try it without ZFS

```sh
go build ./cmd/ncdu-zfs
./ncdu-zfs --replay testdata/lab-zfs-2.2.2/report report
./ncdu-zfs --replay testdata/lab-zfs-2.2.2/snaptest2 snapshots --target 200MiB tank/snaptest2
./ncdu-zfs --replay testdata/lab-zfs-2.2.2/churn-exact snapshots --exact --json tank/churn
```

These recordings come from synthetic workloads on an OpenZFS 2.2.2 lab VM.
Omit `--replay` to inspect local ZFS, or use `--ssh user@host` for a remote
system. `--timeout` limits each command (default `30s`). `--record DIR`
captures raw output, including private names and user properties. Keep it
private. Replay never falls back to live commands.

`report [--json] [pool|dataset]` ranks datasets within the selected subtree.
Pool totals and ARC stats still refer to the pool and host, respectively.
Unknown numbers appear as `?` in text or `null` in JSON.

`snapshots [--json] [--exact] [--target SIZE] DATASET` uses only dry runs.
It stops before held or cloned snapshots. Above 64 unblocked snapshots it
samples unless you specify `--exact`. A target in bytes or IEC units asks
for the smallest oldest-first range that reaches it. The suggested destroy
command is **not executed**. Recheck the dataset and range before acting:
recordings and live measurements can go stale.

Developer note: run `go test -race -count=1 ./...` locally with cgo; the CI runner lacks a C compiler.
