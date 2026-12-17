# ncdu-zfs

ncdu-zfs is a read-only, ncdu-style terminal browser and command-line tool for ZFS, local or over SSH. Compare datasets and zvols, see what compression saves, and find out why the pool uses more space than your files. Ask ZFS how much a range of snapshots would free without deleting anything.

![Dataset browser: the largest volume uses 1.02 GiB but references only 56 KiB. Its gold bar shows a refreservation.](docs/images/browser.png)

Why does a volume that references 56 KiB use 1.02 GiB? The gold bar shows space ZFS has reserved for it. On the next row, the purple bar shows that snapshots account for most of the space.

[Install](#install) · [Quick start](#quick-start) · [Safety](#is-it-safe) · [Keys and commands](docs/REFERENCE.md) · [What's changed](CHANGELOG.md)

## Where to run it

Builds are available for **Linux amd64/arm64 and FreeBSD amd64 only**. There are no macOS or Windows builds. Run on the storage host, or use `--ssh` from a supported Linux or FreeBSD machine or a Linux installation in WSL. Only the storage host needs ZFS tools.

| Storage host | If running on the host |
| --- | --- |
| TrueNAS SCALE | Install as root to `/root/bin` ([Install](#install)). The appliance manages the rest of the root filesystem: **don't install into `/usr`**, and `/home` doesn't allow running programs. A read-only admin account with shell access works for normal views. Leave sudo off unless you need privileged reads such as opt-in `zdb` inspection. See [privileged reads](docs/INSPECTION.md#passwordless-sudo). |
| TrueNAS CORE | Install as root to `/root/bin` ([Install](#install)), or connect over SSH. |
| QuantaStor | Install to `/usr/local/bin` with `sudo` ([Install](#install)). `qadmin` works for normal views. With `cachefile=none`, live `zdb` views are unavailable. You can still browse and run reports. |
| Proxmox VE | Use Linux amd64 on the node that owns the pool, not inside a guest. A node with no visible pools reports `No ZFS pools found.` |
| Linux | Use the matching Linux build where `zfs list` and `zpool list` work. |
| FreeBSD | Use FreeBSD amd64 with the host's ZFS tools. |

## Install

Paste the line for your system on the machine that will run ncdu-zfs. **Run the same line again to update.** New installs default to the latest stable release. If you already have a release candidate, updates include release candidates until you install a stable version. The script keeps a newer version unless you specify `--version`.

**TrueNAS CORE or FreeBSD, as root.** Works from `csh`. Installs to `/root/bin` on CORE and `/usr/local/bin` on other FreeBSD hosts:

```sh
fetch -qo - https://raw.githubusercontent.com/gcs8/ncdu-zfs/main/install.sh | sh
```

**TrueNAS SCALE, as root.** Installs to `/root/bin`. The second line adds it to root's `zsh` PATH once; open a new shell afterwards:

```sh
curl -fsSL https://raw.githubusercontent.com/gcs8/ncdu-zfs/main/install.sh | sh
grep -qF 'path+=(/root/bin)' /root/.zshrc || echo 'path+=(/root/bin)' >> /root/.zshrc
```

**QuantaStor, as `qadmin`.** Installs to `/usr/local/bin`:

```sh
curl -fsSL https://raw.githubusercontent.com/gcs8/ncdu-zfs/main/install.sh | sudo sh
```

**Proxmox VE or other Linux.** As root, it installs to `/usr/local/bin`. As a normal user, it installs to `~/.local/bin`:

```sh
curl -fsSL https://raw.githubusercontent.com/gcs8/ncdu-zfs/main/install.sh | sh
```

The script picks the build for `uname -sm` and checks the archive against the release's `SHA256SUMS` before running anything from it. It replaces the binary in one step and installs to:

| Run as | Directory |
| --- | --- |
| A normal user | `~/.local/bin` |
| root on TrueNAS | `/root/bin`. TrueNAS keeps it across upgrades, and it doesn't depend on a data pool being unlocked. CORE already has it in root's PATH. On SCALE, add `path+=(/root/bin)` to `/root/.zshrc`. |
| root elsewhere | `/usr/local/bin` |

For an exact version, end the line with `sh -s -- --version 1.0.1` instead of `sh` (keep `sudo` if needed). Use `--dir DIR` to choose another directory or `--pre` to include release candidates.

### Install by hand

Choose the build for the machine **running ncdu-zfs**, not necessarily the storage host. Check with `uname -sm`: Linux `x86_64` means `linux_amd64`, Linux `aarch64` means `linux_arm64`, and FreeBSD `amd64` means `freebsd_amd64`.

Start in an **empty directory**. The archive has **no top-level folder**: it extracts `ncdu-zfs`, `README.md`, `LICENSE` and `THIRD_PARTY_NOTICES.md` here. Use `sh` or `bash`. On CORE with `csh` or `tcsh`, type `sh` first.

This downloads [v1.0.1](https://github.com/gcs8/ncdu-zfs/releases/tag/v1.0.1) on the host, checks its SHA-256 digest and only then extracts and runs it. If you downloaded one archive and `SHA256SUMS` from the same release by hand, omit the lines from `version=` through the first `esac`.

```sh
(
  set -eu
  version=1.0.1
  url="https://github.com/gcs8/ncdu-zfs/releases/download/v$version"
  case $(uname -sm) in
    'Linux x86_64'|'Linux aarch64')
      arch=amd64
      if [ "$(uname -m)" = aarch64 ]; then arch=arm64; fi
      curl -fLO "$url/ncdu-zfs_${version}_linux_${arch}.tar.gz"
      curl -fLO "$url/SHA256SUMS" ;;
    'FreeBSD amd64')
      fetch "$url/ncdu-zfs_${version}_freebsd_amd64.tar.gz"
      fetch "$url/SHA256SUMS" ;;
    *) echo 'No build for this platform'; exit 1 ;;
  esac
  set -- ncdu-zfs_*.tar.gz
  if [ "$#" -ne 1 ] || [ ! -f "$1" ]; then
    echo 'Expected one archive'; exit 1
  fi
  expected=$(awk -v file="$1" '$2 == file {print $1}' SHA256SUMS)
  case $(uname -s) in
    Linux)   actual=$(sha256sum "$1"); actual=${actual%% *} ;;
    FreeBSD) actual=$(sha256 -q "$1") ;;
    *) exit 1 ;;
  esac
  if [ -z "$expected" ] || [ "$actual" != "$expected" ]; then
    echo 'Checksum failed'; exit 1
  fi
  tar -xzf "$1"
  ./ncdu-zfs --version
)
```

Check that the version matches the release. On failure, stop and retry in a new empty directory. Run `./ncdu-zfs` from this directory. No system installation is necessary. The binary archive includes this README but not the images or guides. [Open the illustrated README on GitHub](https://github.com/gcs8/ncdu-zfs/blob/main/README.md) to follow those links.

## Quick start

Use a terminal at least **68 columns × 10 rows**. Pick one command. For SSH, replace `user@storage`, verify and accept the host key first, and set up key-based login. Check that `ssh -o BatchMode=yes user@storage true` returns without prompting. (A plain `zpool list` over SSH may say `command not found` on TrueNAS SCALE; ncdu-zfs adds the `sbin` directories itself.)

```sh
ncdu-zfs                           # Browse local pools
ncdu-zfs --ssh user@storage        # Browse remote pools
ncdu-zfs report                    # Print a summary and exit
```

After an install by hand, use `./ncdu-zfs` from its directory.

![Pools screen with three online pools and details for the selected pool](docs/images/pools.png)

The bottom panel describes the selected pool. Open `tank` to see the datasets pictured above. To find snapshot space, sort by `S`, select a dataset, then press `t` and `r`. Keys are case-sensitive.

| Key | Action |
| --- | --- |
| ↑ ↓ · Enter · ← | Move, open, go up. |
| `i` · `S` | Inspect properties or sort datasets by snapshot space. |
| `t` then `r` | Open Snapshots and measure reclaim with dry runs. |
| `T` then `c` in Snapshots | Enter a target like `200MiB`. Once reached, preview the [commands](docs/REFERENCE.md#snapshots). Nothing is deleted. |
| `f` | Preview a file walk on a mounted filesystem. Press Enter twice if REFER exceeds 50 GiB or is unknown. |
| `R` · F2 · `?` | Refresh inventory from a list, open setup, show help. |
| Esc · `q` | Use Esc to cancel a read, including a running metadata traversal. `q` closes a panel or quits from a list. |

![Synthetic replay: select snaptest2, open snapshots with t, measure reclaim with r, set a 200 MiB target with T and preview the commands with c.](docs/images/reclaim.gif)

Here `s1` and `s2` each show just **56 KiB** of unique data. Together they would free **200.06 MiB** because they share blocks. Read **RECLAIM** for the running total, not the sum of **UNIQUE**. The `keep` hold on `s5` stops the calculation. `?` means unknown, not zero.

[Try this example without ZFS](docs/REFERENCE.md#try-the-screenshots) · [All keys](docs/REFERENCE.md#browser) · [CLI and JSON](docs/REFERENCE.md#command-line) · [Metadata and special vdevs](docs/INSPECTION.md#pool-metadata)

From the pool list, press `i` to see the selected pool's user properties above the root dataset's properties. `report --json` includes them in `pools[].user_properties` when set. Values are strings and can contain private information.

![Synthetic replay: studio has a local pool property, org.example:purpose, set to Video editing. The root dataset's space and compression properties follow.](docs/images/pool-properties.png)

### Live meters (L)

For a live view instead of a one-time report, open **F2** from a list. Turn on **Advanced views** and **Live meters** with Space, apply with Enter, then press **`L`**. Use Tab to switch feeds and `q` to stop. [Meter keys and polling limits](docs/REFERENCE.md#meters)

Press `4` for I/O. In this one-second sample the pool wrote **55.94 MiB/s**. The [studio replay](docs/REFERENCE.md#try-the-screenshots) shows that interval without polling.

![Synthetic replay: the I/O meter shows 806 write operations per second for studio, with a separate row for its file vdev.](docs/images/meter-io.png)

### Special vdevs

Press `M` to see [how much metadata the pool has](docs/INSPECTION.md#pool-metadata) and whether it would fit on a special mirror. Both `metadata` and `placement` count `other ZAP` blocks at every level. Compare the **Meta** row with the small-block thresholds to see how much extra space file data could take.

Press `p` from `M` for [placement by dataset](docs/INSPECTION.md#metadata-placement). Paths are relative to the pool, with `/` for its root dataset. The largest amounts of metadata on normal vdevs come first. `MOSTLY` identifies the type responsible. Press Enter on a row for the breakdown, Esc to return, or `a` to include every dataset.

Adding a special vdev doesn't move existing blocks. Rewriting data gives ZFS a chance to place its metadata on special. If the report shows `SINCE`, some metadata on normal vdevs was written at or after special creation. Check for possible spill.

Both reads are opt-in and can cause hours of heavy `zdb` I/O. The browser opens a cached result or a preview. Press Enter twice to confirm a preview. These CLI commands start the reads immediately:

```sh
ncdu-zfs metadata --run tank
ncdu-zfs placement tank
```

Use `placement --all tank` for every row or `placement --detail tank` for per-type counts. If a group times out, try `ncdu-zfs --zdb-timeout 15m placement tank`. The default is three minutes per dataset table and per type. For an output limit on a large volume, try `ncdu-zfs --zdb-output-limit 16GiB placement tank`. [Reading the table](docs/REFERENCE.md#placement-text)

![Synthetic replay: confirm the traversal, open cached placement with p, inspect archive with Enter and show all datasets with a.](docs/images/special.gif)

## Is it safe?

**ncdu-zfs never deletes data or changes ZFS properties.** A command allowlist enforces this locally and over SSH. The only `destroy` it runs is `zfs destroy -nvp`, where `-n` means dry run. A command you copy and run yourself can delete snapshots.

Read-only work can still cost I/O. Each process runs at most three commands at once per SSH destination. File scans are on demand. `zdb` is opt-in, and a full pool traversal can take hours. You don't need it to browse datasets, check snapshots or use live meters.

By default, on the machine running ncdu-zfs, saved preferences go in `~/.config/ncdu-zfs/`, inspection caches in `~/.cache/ncdu-zfs/` and optional recordings in the directory you give `--record`. Recordings can include private paths and property values. See [local data and permissions](SECURITY.md#local-data) and [which commands run](docs/REFERENCE.md#privileges-and-commands).

## Compatibility and known limits

- Tested on TrueNAS CORE (OpenZFS 2.1.14), Ubuntu (2.2.2), TrueNAS SCALE 25.10 (2.3.9) and QuantaStor. OpenZFS versions before 2.1 are untested.
- Proxmox VE 9.3 with OpenZFS 2.4.4 was checked **only on a host without pools**. Linux arm64 builds are available but untested on hardware.
- A precisely timed rename or clone promotion during a read can show another dataset's snapshots until you press `R`; recheck any range with `zfs destroy -nvp` before acting. [#46](https://github.com/gcs8/ncdu-zfs/issues/46)

[Report a bug](https://github.com/gcs8/ncdu-zfs/issues) · [Report a vulnerability privately](SECURITY.md) · [MIT license](LICENSE) · [Third-party notices](THIRD_PARTY_NOTICES.md)
