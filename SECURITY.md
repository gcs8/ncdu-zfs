# Security

## Report a vulnerability

Use [GitHub private vulnerability reporting](https://github.com/gcs8/ncdu-zfs/security/advisories/new) (sign in to GitHub, then **Security → Report a vulnerability**). Don't open a public issue or attach a real recording. Include `ncdu-zfs --version`, the OS and OpenZFS version, whether you used SSH or sudo, the steps to reproduce with synthetic names, and what happened.

## What counts as a vulnerability

Report a way to change ZFS state through ncdu-zfs, run an unintended command, bypass a privilege or confirmation check, or expose private data across a permission boundary. For ordinary display errors and unsupported output formats, use [Issues](https://github.com/gcs8/ncdu-zfs/issues) with synthetic examples. If unsure, report privately.

## What read-only means

ncdu-zfs can inspect ZFS state. It cannot delete snapshots, change properties, load keys, import pools or start repairs. This applies to both the browser and CLI, locally and over SSH.

- The [command runner](internal/runner/check.go) checks commands before execution. Some reads, such as `zfs get`, are checked at the subcommand level. Others require specific arguments. It rejects commands outside the allowlist. File walks and [device inspection](internal/runner/inspect.go) use separate, constrained command templates.
- Reclaim uses `zfs destroy -nvp` with one snapshot or range. The runner requires a flag group containing `n` before the target. There is no option to turn off the dry run.
- The **manual** command in a preview or `command_not_executed` in JSON lacks `-n`. It is destructive if run elsewhere. In the preview, `y` asks the terminal to copy it via OSC 52 without a newline. Never pipe it to a shell. Refresh and verify the range independently before acting on an estimate.

Use an ordinary account and trusted system tools. The allowlist constrains what ncdu-zfs requests, not a replacement executable, your SSH configuration or a remote server. Over SSH, the client quotes arguments, uses batch mode, clears forwarding requests and limits concurrency to three commands per destination per process. Separate invocations don't share that limit.

## What read-only does not cover

- The client can write settings, caches (including history summaries) and requested recordings. SSH can create control sockets in a temporary directory. In local mode the client is the storage host. See [Local data](#local-data).
- Cancellation is best-effort. SSH uses watchdogs or a pseudo-terminal for long reads. A lost connection doesn't prove a remote process stopped. Check the host before repeating an interrupted traversal.
- On FreeBSD, `find` runs a [fixed `/bin/sh` batch](internal/runner/walk.go) to call `/usr/bin/stat`. Filenames are arguments, not shell source.

Read-only does not mean zero load. A file scan reads directory entries and file metadata. A `zdb` traversal can occupy disks for hours. The host may also update access times or logs as a result of reads.

## Privileged reads

`zdb` is opt-in. Review the plan before confirming twice in the browser. On the CLI, `metadata --run` and `placement` **start heavy reads without a prompt**. `zdb` requires a verified, nonempty regular pool cache file supplied with `-U`. There is no fallback to device discovery. ncdu-zfs does not create or repair the host's pool cache.

`--sudo` selects noninteractive `sudo -n` for specific reads, not a privileged shell. It covers `zdb`, its `test -f` and `test -s` checks, and explicitly requested `zpool history`. The allowlist also permits `zfs diff`, which the current views don't request. Even a metadata preview can run both privileged cache checks. File walks, reclaim and live meters never use sudo. See [privileges and commands](docs/REFERENCE.md#privileges-and-commands) before granting access.

## Local data

Storage below is **on the machine running ncdu-zfs**, including when you use `--ssh`. ncdu-zfs does not encrypt these files. Treat reports, screenshots, clipboard contents and recordings as private.

| What | Location and contents | Permissions |
| --- | --- | --- |
| Preferences | `$XDG_CONFIG_HOME/ncdu-zfs/config`, normally `~/.config/ncdu-zfs/config`. Only **F2 → s** saves display settings. No credentials or consent. | Requires a user-owned `0700` app directory and `0600` regular file. Invalid settings aren't overwritten. |
| Inspection caches | `$XDG_CACHE_HOME/ncdu-zfs/<pool-guid>/`, normally `~/.cache/ncdu-zfs/<pool-guid>/`. Filtered block statistics, capture headers (including command arguments and cache paths) and inspection summaries can identify hosts, devices, pools and datasets. | App and pool directories must be user-owned `0700`; cache files must be user-owned regular files `0600`. |
| Recordings | Only with `--record DIR`. `manifest.json`, a working `manifest.jsonl` journal and numbered `.stdout` and `.stderr` files. These may contain raw paths, user properties, arguments and diagnostics. | `MkdirAll` requests `0700` for new directories without tightening existing ones. Files use exclusive creation with `0600`. The umask applies to both. Use a fresh path under a private parent, outside any scan. |
| SSH control socket | Temporary `nz-*` directory under the system temporary directory, with `/tmp` as a fallback. Removed on normal close. | Private directory created with `0700`. |

When you run ncdu-zfs as root through `sudo` or `doas`, caches go under root's home regardless of `HOME` or `XDG_CACHE_HOME`. Use `ncdu-zfs --sudo` from your account to keep your own cache.

Completed file scans and reclaim measurements are reused in memory during a session. `--record` separately captures command output, including file listings. Redirected text or JSON follows your shell's permissions, not the cache rules. Use `umask 077` for private exports.

The pool traversal stores filtered block tables, not raw `zdb` output. Detailed streaming inspection and history are disabled in record and replay modes. Ordinary inventory recordings are **not** anonymized. Older `zdb-blocks-*.txt` caches may still contain raw output. Current versions ignore them. Remove those files and their matching `.json` headers if no longer needed.

To clear saved observations, close the program and remove the relevant **local** pool cache directory under `ncdu-zfs` and any recordings you created. Don't remove the storage host's `zpool.cache`.
