#!/usr/bin/env bash
# Exercise the release packager in two disposable, local-only checkouts.
set -euo pipefail
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
sha=$(git rev-parse HEAD)
# Use a major version compatible with the unsuffixed path in go.mod.
tag=v0.0.0-test

git clone -q --no-local --no-tags "$PWD" "$work/full"
(
  cd "$work/full"
  git remote remove origin
  [[ $(git rev-parse HEAD) == "$sha" && $(git rev-parse --is-shallow-repository) == false ]]
  if bash scripts/package-release.sh "$tag" 2>/dev/null; then
    echo 'Packaged a release without the tag' >&2
    exit 1
  fi
  git -c user.name=CI -c user.email=ci@example.invalid tag --no-sign -a "$tag" -m 'Local reproducibility test'
  if bash scripts/package-release.sh v9.9.9-mismatch 2>/dev/null; then
    echo 'Packaged a release with the wrong tag' >&2
    exit 1
  fi
  bash scripts/package-release.sh "$tag"
)

git clone -q --no-local --depth 1 --branch "$tag" "$work/full" "$work/shallow"
(
  cd "$work/shallow"
  [[ $(git rev-parse HEAD) == "$sha" && $(git rev-parse --is-shallow-repository) == true ]]
  bash scripts/package-release.sh "$tag"
)
cmp "$work/full/dist/SHA256SUMS" "$work/shallow/dist/SHA256SUMS"
cat "$work/full/dist/SHA256SUMS"
