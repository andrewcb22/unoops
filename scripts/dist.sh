#!/usr/bin/env bash
# Builds every release file into dist/. Usage: scripts/dist.sh <version>
set -euo pipefail
version=$1
cd "$(dirname "$0")/.."
rm -rf dist
mkdir dist
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do
  os=${target%/*} arch=${target#*/}
  exe=unoops
  if [[ $os == windows ]]; then exe=unoops.exe; fi
  work=$(mktemp -d)
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$work/$exe" .
  cp LICENSE README.md "$work/"
  if [[ $os == windows ]]; then
    (cd "$work" && zip -q - "$exe" LICENSE README.md) >"dist/unoops_${os}_${arch}.zip"
  else
    tar -czf "dist/unoops_${os}_${arch}.tar.gz" -C "$work" "$exe" LICENSE README.md
  fi
  rm -rf "$work"
done
cd dist
sha256sum unoops_* >checksums.txt
cat checksums.txt
