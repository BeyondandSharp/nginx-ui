#!/usr/bin/env bash
# Build every bundled module for one platform. The output layout matches what
# the core expects at runtime:
#
#   <out>/<goos>-<goarch>/<artifact>
#
# Two artifact families are shipped:
#
#   * node modules live in cmd/<artifact> and keep their name (for example
#     cmd/nginx-acme-module -> nginx-acme-module);
#   * controller modules live in cmd/plugins/<dir> and are always named
#     nginx-<dir>-module, so the core resolves them without a separate table
#     (license -> nginx-license-module, geoip -> nginx-geoip-module,
#     notify -> nginx-notify-module, metrics-display ->
#     nginx-metrics-display-module). The installer in
#     api/plugins/bundled_controller.go looks for exactly that name.
#
# Adding a new cmd/plugins/<dir> package is enough for this script and the
# image build to pick it up; no change to the workflow is required.
#
# Usage: GOOS=linux GOARCH=amd64 build-modules.sh [out_dir]
set -euo pipefail

# Keep glob expansion and any tool output deterministic across runners.
export LC_ALL=C

out="${1:-dist/modules}"
goos="${GOOS:-$(go env GOOS)}"
goarch="${GOARCH:-$(go env GOARCH)}"

# Node modules are compiled from cmd/<name>.
modules=(
  nginx-acme-module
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

# Controller modules are compiled from every cmd/plugins/<dir> directory. The
# glob is sorted because LC_ALL=C is set above, so the build order is stable.
shopt -s nullglob
controller_dirs=(cmd/plugins/*/)
shopt -u nullglob
if ((${#controller_dirs[@]} > 0)); then
  for dir in "${controller_dirs[@]}"; do
    name="$(basename "$dir")"
    module="nginx-${name}-module"
    echo "building ${module} for ${goos}/${goarch}"
    CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
      go build -trimpath -tags=unembed -ldflags "-s -w" \
      -o "${target}/${module}" "./cmd/plugins/${name}"
  done
fi

echo "modules written to ${target}"
