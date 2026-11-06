#!/usr/bin/env bash
# Build every bundled module for one platform. The output layout matches what
# the core expects at runtime:
#
#   <out>/<goos>-<goarch>/<module binary>
#
# Usage: GOOS=linux GOARCH=amd64 build-modules.sh [out_dir]
set -euo pipefail

out="${1:-dist/modules}"
goos="${GOOS:-$(go env GOOS)}"
goarch="${GOARCH:-$(go env GOARCH)}"

modules=(
  nginx-acme-module
  nginx-apply-module
  nginx-control-module
  nginx-dns-module
  nginx-files-module
  nginx-log-module
  nginx-performance-collector
  nginx-reboot-module
  nginx-selfcheck-module
  nginx-terminal-module
)

target="${out}/${goos}-${goarch}"
mkdir -p "$target"

for module in "${modules[@]}"; do
  echo "building ${module} for ${goos}/${goarch}"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
    go build -trimpath -tags=unembed -ldflags "-s -w" \
    -o "${target}/${module}" "./cmd/${module}"
done

echo "modules written to ${target}"
