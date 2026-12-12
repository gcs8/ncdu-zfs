# ncdu-zfs

An ncdu-style terminal browser for ZFS: where pool space went, which snapshots
hold it, how many you would need to destroy to get space back, compression,
metadata and special-vdev sizing. Read-only by design.

Targets TrueNAS SCALE, TrueNAS CORE/FreeBSD, generic Linux and OSNEXUS
QuantaStor. Works locally or against a remote box over `--ssh`.

Run `ncdu-zfs [pool|dataset]` to browse. Quote names containing spaces, e.g.
`ncdu-zfs 'tank/Media Files/TV Shows'`. The browser never executes a live
destroy. See [DESIGN.md](DESIGN.md) for the safety contract and roadmap.

Use the arrows or `hjkl` to navigate, `n`/`s`/`S`/`C` to sort, `i` for
properties, `o` for ancestry, `A` for ARC and `t` for snapshots. On `..`,
these panels describe the current dataset. In snapshots, `r` measures reclaim,
`x` toggles exact mode and recomputes, and Esc cancels. `R` refreshes the
inventory; Esc cancels a refresh. Press `?` for help. `q` closes the current
panel or quits from the pool and dataset lists.

## Try it without ZFS

```sh
go build ./cmd/ncdu-zfs
./ncdu-zfs --replay testdata/lab-zfs-2.2.2/report tank/snaptest2
./ncdu-zfs --replay testdata/lab-zfs-2.2.2/report report
./ncdu-zfs --replay testdata/lab-zfs-2.2.2/snaptest2 snapshots --target 200MiB tank/snaptest2
./ncdu-zfs --replay testdata/lab-zfs-2.2.2/churn-exact snapshots --exact --json tank/churn
```

These recordings come from synthetic workloads on an OpenZFS 2.2.2 lab VM.
Omit `--replay` to inspect local ZFS, or use `--ssh user@host` for a remote
system. `--timeout` limits each command (default `30s`). `--record DIR`
captures raw output, including private names and user properties. Keep it
private. Replay never falls back to live commands. The `report` fixture
combines the full lab inventory with the recorded `tank/snaptest2` dry runs.
The other recordings contain only the commands for their target dataset.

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
