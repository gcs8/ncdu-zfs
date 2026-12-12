#!/usr/bin/env bash
# Run from a clean checkout with GNU tar and gzip. Refuse stale output.
set -euo pipefail
export LC_ALL=C CGO_ENABLED=0 GOTOOLCHAIN=local
umask 022
[[ $# == 1 ]] || { echo 'Usage: package-release.sh TAG | --dry-run' >&2; exit 1; }
revision=$(git rev-parse HEAD)
if [[ $1 == --dry-run ]]; then
  tag="v0.0.0-dry-run.${revision:0:12}"
else
  tag=$1
  [[ $tag =~ ^v[0-9][A-Za-z0-9.+_-]*$ ]] || { echo 'Invalid version tag' >&2; exit 1; }
  [[ $(git describe --exact-match --tags HEAD) == "$tag" ]] || {
    echo "Expected tag $tag at HEAD; fetch the tag before packaging" >&2
    exit 1
  }
fi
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
  # Go recognizes v0 and v1 tags for this module path. Check its own stamp,
  # not just the independent --version string set by -X.
  if [[ $tag == v[01].* && $1 != --dry-run ]]; then
    module_version=$(go version -m "$stage/ncdu-zfs" | awk '$1 == "mod" {print $3}')
    [[ $module_version == "$tag" ]] || { echo "Go stamped $module_version, expected $tag" >&2; exit 1; }
  fi
  archive="dist/ncdu-zfs_${tag#v}_${target/\//_}.tar.gz"
  tar --format=ustar --mtime="@$epoch" --owner=0 --group=0 --numeric-owner \
    --mode='u+rwX,go+rX,go-w' -C "$stage" -cf - "${files[@]}" | gzip -n > "$archive"
done
(cd dist && sha256sum ncdu-zfs_*.tar.gz > SHA256SUMS && sha256sum -c SHA256SUMS)
