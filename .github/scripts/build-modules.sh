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
#     nginx-metrics-display-module, nginx-management ->
#     nginx-nginx-management-module, log-store -> nginx-log-store-module,
#     backup -> nginx-backup-module, host-mode -> nginx-host-mode-module,
#     users-ext -> nginx-users-ext-module, dns-controller ->
#     nginx-dns-controller-module).
#     The installer in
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
  nginx-geolite-module
  nginx-agent-upgrade-module
  nginx-backup-node-module
  nginx-metrics-history-module
  nginx-log-module
  nginx-log-index-module
  nginx-performance-collector
  nginx-reboot-module
  nginx-selfcheck-module
  nginx-logrotate-module
  nginx-terminal-module
  nginx-management-node-module
  nginx-cert-store-node-module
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
    cgo=0
    ldflags="-s -w"
    # The cert-store, acme-controller, nginx-management, log-store, backup,
    # users-ext, dns-controller and nodes artifacts serve the core SQLite
    # database from their own process, so gorm's
    # CGO-backed SQLite driver must be linked. The release job installs a musl cross compiler and
    # exports CC plus static linker flags for the core; the same toolchain links
    # these artifacts, and the static link keeps them runnable inside the
    # Debian-based image. A developer build uses the ambient C compiler instead.
    if [[ "$name" == "cert-store" || "$name" == "acme-controller" || "$name" == "nginx-management" || "$name" == "backup" || "$name" == "users-ext" || "$name" == "dns-controller" || "$name" == "nodes" ]]; then
      cgo=1
      if [[ "${CC:-}" == *musl* ]]; then
        ldflags="-s -w -extldflags '-static'"
      fi
    fi
    echo "building ${module} for ${goos}/${goarch} (CGO_ENABLED=${cgo})"
    CGO_ENABLED="$cgo" GOOS="$goos" GOARCH="$goarch" \
      go build -trimpath -tags=unembed -ldflags "$ldflags" \
      -o "${target}/${module}" "./cmd/plugins/${name}"
  done
fi

echo "modules written to ${target}"
