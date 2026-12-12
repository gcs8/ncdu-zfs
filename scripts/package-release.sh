#!/usr/bin/env bash
# Run from a clean checkout with GNU tar and gzip. Refuse stale output.
set -euo pipefail
export LC_ALL=C CGO_ENABLED=0 GOTOOLCHAIN=local
umask 022
tag=${1:?expected a version tag}
[[ $tag =~ ^v[0-9][A-Za-z0-9.+_-]*$ ]] || { echo 'Invalid version tag' >&2; exit 1; }
[[ $(go env GOVERSION) == "$(awk '$1 == "toolchain" {print $2}' go.mod)" ]]
status=$(git status --porcelain)
[[ -z $status ]] || { echo 'Dirty checkout' >&2; exit 1; }
epoch=$(git log -1 --format=%ct)
mkdir dist
stage=$(mktemp -d dist/stage.XXXXXXXX)
trap 'rm -rf -- "$stage"' EXIT
files=(ncdu-zfs README.md)
if [[ -f LICENSE ]]; then files+=(LICENSE); fi
cp "${files[@]:1}" "$stage/"
for target in linux/amd64 linux/arm64 freebsd/amd64; do
  GOOS=${target%/*} GOARCH=${target#*/} go build -mod=readonly -trimpath -buildvcs=true \
    -ldflags "-s -w -X main.version=$tag -buildid=" -o "$stage/ncdu-zfs" ./cmd/ncdu-zfs
  archive="dist/ncdu-zfs_${tag#v}_${target/\//_}.tar.gz"
  tar --format=ustar --mtime="@$epoch" --owner=0 --group=0 --numeric-owner \
    --mode='u+rwX,go+rX,go-w' -C "$stage" -cf - "${files[@]}" | gzip -n > "$archive"
done
(cd dist && sha256sum ncdu-zfs_*.tar.gz > SHA256SUMS && sha256sum -c SHA256SUMS)
