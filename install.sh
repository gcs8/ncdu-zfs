#!/bin/sh
# Install or update ncdu-zfs from a GitHub release.
#
#   curl -fsSL https://raw.githubusercontent.com/gcs8/ncdu-zfs/main/install.sh | sh
#   fetch -qo - https://raw.githubusercontent.com/gcs8/ncdu-zfs/main/install.sh | sh
#
# Run it again to update; it never replaces a newer installed version unless
# --version is given. Options (after `sh -s --` when piped):
#   --pre            include release candidates
#   --version V      install exactly V (for example 1.0.0-rc.2)
#   --dir DIR        install into DIR
#
# The archive's SHA-256 must match the release's SHA256SUMS before anything
# from it runs or is installed.
set -eu

repo=gcs8/ncdu-zfs
pre=0
version=
explicit=0
dir=

die() { echo "install.sh: $*" >&2; exit 1; }

usage() {
  cat <<'EOF'
Usage: install.sh [--pre] [--version V] [--dir DIR]
  --pre        include release candidates
  --version V  install exactly V (for example 1.0.0-rc.2)
  --dir DIR    install into DIR
Run it again to update. It never replaces a newer installed version unless
--version is given.
EOF
}

# newer A B: succeed if version A has higher SemVer precedence than B. Numbers
# compare as digit strings (length, then bytes) so awk never reads them as
# floats or exponents.
newer() {
  LC_ALL=C awk -v a="$1" -v b="$2" '
    function num(x, y) {
      if (length(x) != length(y)) return length(x) > length(y) ? 1 : -1
      return (x "" > y "") - (x "" < y "")
    }
    function id(x, y) {
      if (x ~ /^[0-9]+$/ && y ~ /^[0-9]+$/) return num(x, y)
      if (x ~ /^[0-9]+$/) return -1
      if (y ~ /^[0-9]+$/) return 1
      return (x "" > y "") - (x "" < y "")
    }
    function cut(v, part,   k) {
      k = index(v, "-")
      if (k == 0) { part[1] = v; part[2] = ""; return 1 }
      part[1] = substr(v, 1, k - 1); part[2] = substr(v, k + 1); return 2
    }
    BEGIN {
      na = cut(a, A); nb = cut(b, B)
      split(A[1], x, "."); split(B[1], y, ".")
      for (i = 1; i <= 3; i++) if ((c = num(x[i], y[i])) != 0) exit !(c > 0)
      if (na == 1 || nb == 1) exit !(na == 1 && nb > 1)
      n = split(A[2], p, "."); m = split(B[2], q, ".")
      for (i = 1; i <= n && i <= m; i++) if ((c = id(p[i], q[i])) != 0) exit !(c > 0)
      exit !(n > m)
    }'
}

while [ "$#" -gt 0 ]; do
  case $1 in
    --pre) pre=1 ;;
    --version)
      if [ "$#" -lt 2 ] || [ -z "${2#v}" ]; then die "--version needs a value"; fi
      version=${2#v}; explicit=1; shift ;;
    --dir)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then die "--dir needs a value"; fi
      dir=$2; shift ;;
    -h|--help) usage; exit 0 ;;
    *) die "unknown option: $1" ;;
  esac
  shift
done

if command -v curl >/dev/null 2>&1; then
  get() { curl -fsSL --proto '=https' --tlsv1.2 -o "$2" "$1"; }
elif command -v fetch >/dev/null 2>&1; then
  get() { fetch -q -o "$2" "$1"; }
elif command -v wget >/dev/null 2>&1; then
  get() { wget -q -O "$2" "$1"; }
else
  die "need curl, fetch or wget"
fi

case $(uname -sm) in
  'Linux x86_64') platform=linux_amd64 ;;
  'Linux aarch64') platform=linux_arm64 ;;
  'FreeBSD amd64') platform=freebsd_amd64 ;;
  *) die "no build for $(uname -sm)" ;;
esac

if [ -z "$dir" ]; then
  if [ "$(id -u)" -ne 0 ]; then
    dir=$HOME/.local/bin
  elif command -v midclt >/dev/null 2>&1; then
    # TrueNAS: /usr is replaced (SCALE: read-only) on upgrade; /root is kept.
    dir=/root/bin
  else
    dir=/usr/local/bin
  fi
fi

umask 022
tmp=$(mktemp -d "${TMPDIR:-/tmp}/ncdu-zfs-install.XXXXXX")
staged=$dir/.ncdu-zfs.new.$$
trap 'rm -rf "$tmp"; rm -f "$staged"' EXIT
trap 'exit 1' HUP INT TERM

# An installed release candidate keeps following release candidates.
current=
if [ -x "$dir/ncdu-zfs" ]; then
  current=$("$dir/ncdu-zfs" --version 2>/dev/null | awk '{print $2}') || current=
  case $current in v*-*) pre=1 ;; esac
fi

if [ -z "$version" ]; then
  if [ "$pre" = 1 ]; then
    api="https://api.github.com/repos/$repo/releases?per_page=1"
  else
    api=https://api.github.com/repos/$repo/releases/latest
  fi
  get "$api" "$tmp/release.json" || die "could not read the release list"
  # The API may return compact or indented JSON; split fields onto lines.
  version=$(tr '{' ',' < "$tmp/release.json" | tr ',' '\n' |
    sed -n 's/^ *"tag_name": *"v\([^"]*\)".*/\1/p' | head -n 1)
fi
printf '%s\n' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$' ||
  die "unexpected version: '$version'"

if [ "$current" = "v$version" ]; then
  echo "ncdu-zfs v$version is already installed in $dir"
  exit 0
fi
if [ "$explicit" = 0 ] && [ -n "$current" ]; then
  # Keep a newer installed version, or one this script cannot compare.
  if ! printf '%s\n' "$current" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'; then
    echo "ncdu-zfs in $dir reports '$current'; nothing changed. Use --version to replace it."
    exit 0
  fi
  if newer "${current#v}" "$version"; then
    echo "ncdu-zfs $current in $dir is newer than v$version; nothing changed. Use --version to choose a release."
    exit 0
  fi
fi
[ ! -d "$dir/ncdu-zfs" ] || die "$dir/ncdu-zfs is a directory; nothing installed"

archive=ncdu-zfs_${version}_${platform}.tar.gz
url=https://github.com/$repo/releases/download/v$version
get "$url/$archive" "$tmp/$archive" || die "could not download $url/$archive"
get "$url/SHA256SUMS" "$tmp/SHA256SUMS" || die "could not download $url/SHA256SUMS"

expected=$(awk -v f="$archive" '$2 == f {print $1}' "$tmp/SHA256SUMS")
if command -v sha256sum >/dev/null 2>&1; then
  actual=$(sha256sum "$tmp/$archive" | awk '{print $1}')
elif command -v sha256 >/dev/null 2>&1; then
  actual=$(sha256 -q "$tmp/$archive")
elif command -v shasum >/dev/null 2>&1; then
  actual=$(shasum -a 256 "$tmp/$archive" | awk '{print $1}')
else
  die "need sha256sum, sha256 or shasum"
fi
if [ -z "$expected" ] || [ "$actual" != "$expected" ]; then
  die "checksum mismatch for $archive; nothing installed"
fi

mkdir "$tmp/x"
tar -xzf "$tmp/$archive" -C "$tmp/x" ncdu-zfs

# Stage next to the target: same filesystem for an atomic rename, and the
# version check runs from there even if the temp directory is noexec.
mkdir -p "$dir"
cp "$tmp/x/ncdu-zfs" "$staged"
chmod 0755 "$staged"
got=$("$staged" --version | awk '{print $2}')
[ "$got" = "v$version" ] || die "archive reports '$got', expected v$version"
mv -f "$staged" "$dir/ncdu-zfs"

if [ -n "$current" ]; then
  echo "Updated ncdu-zfs $current -> v$version in $dir"
else
  echo "Installed ncdu-zfs v$version in $dir"
fi
case :$PATH: in
  *":$dir:"*) ;;
  *) echo "Note: $dir is not in PATH. Run it as $dir/ncdu-zfs or add $dir to PATH." ;;
esac
