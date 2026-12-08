#!/bin/sh
# Release prepare hook for nginx-ui.
#
# Runs from the reusable release Action (BeyondandSharp/action-template) after
# preflight.sh, on the tree of the tag being released, and builds the assets the
# Release will publish. It reproduces the artifacts of the original GitHub
# workflow (.github/workflows/build.yml, build / build_app jobs, with the names
# from internal/upgrader/build_info.json) as closely as a single node:22-bookworm
# container allows:
#
#   * app-dist.tar.gz                        -- built frontend (app/dist)
#   * nginx-ui-<NAME>.tar.gz                 -- static binary + README*.md
#   * nginx-ui-<NAME>.tar.gz.digest          -- sha512 (plain hex) of the tarball
#   * nginx-ui-<NAME>.zip / .zip.digest      -- Windows targets only
#   * nginx-ui-agent-linux-amd64             -- standalone agent, raw binary
#   * nginx-ui-agent-linux-arm64             -- standalone agent, raw binary
#   * SHA256SUMS                             -- sha256 of every asset above
#
# Targets whose toolchain cannot be provisioned inside this container are
# skipped, never fatal: linux targets use musl.cc cross toolchains, Windows
# targets use Debian MinGW (arm64: llvm-mingw) and Windows archives need zip.
# The Android (termux), macOS and OpenWrt targets of the original workflow need
# an NDK, a macOS runner and the OpenWrt SDK respectively and are skipped with
# a reason. Minisign signatures are not produced either: release hooks never see
# the private key (and the .minisig files are not needed by the Forgejo
# workflow, which publishes whatever this hook lists).
#
# The hook only fails when it cannot produce any releasable asset at all: a
# broken frontend build, a broken Go toolchain or a completely empty asset list
# is an error, a single unsupported/failed target is not.
#
# Environment (provided by the Action; all optional when run by hand):
#   GITHUB_WORKSPACE       git checkout of the tag            (default: cwd)
#   GITHUB_REPOSITORY      owner/repo, used for logging only
#   FORGEJO_DIR            <repo>/.forgejo, holds scripts/run.mjs
#   RELEASE_TAG            tag being released, e.g. v3.0.9
#   RELEASE_VERSION        tag without the leading v
#   RELEASE_PRERELEASE     true/false, used for logging only
#   RELEASE_SHA            commit the tag points to, used for logging only
#   RELEASE_ASSETS_FILE    file to write the absolute asset paths to
#   RELEASE_TARGETS        comma separated NAME filter (default: all targets)
#   RELEASE_BUILD_JOBS     targets built at the same time (default: 2)
#   RELEASE_PREPARE_KEEP   1/true/yes keeps the build directory for debugging
#   MUSL_CC_BASE_URL       base URL of the musl.cc tarballs
#   RUNNER_TEMP            scratch root (default: /tmp)
#
# Everything this hook produces lives under ${RUNNER_TEMP:-/tmp}/nginx-ui-release
# except for the ignored build inputs it has to touch in the workspace
# (app/dist, node_modules, internal/version/version.gen.go).
set -eu

log()  { printf '%s\n' "$*"; }
info() { printf '[INFO] %s\n' "$*"; }
warn() { printf '[WARN] %s\n' "$*"; }
skip() { printf '[SKIP] %s\n' "$*"; }
die()  { printf '[ERROR] %s\n' "$*" >&2; exit 1; }

# ---------------------------------------------------------------------------
# Environment and scratch directories
# ---------------------------------------------------------------------------

WORKSPACE="${GITHUB_WORKSPACE:-$(pwd)}"
cd "$WORKSPACE" 2>/dev/null || die "cannot enter GITHUB_WORKSPACE: $WORKSPACE"
WORKSPACE="$(pwd)"
if [ ! -f go.mod ] || [ ! -f main.go ]; then
  die "$WORKSPACE is not an nginx-ui checkout (go.mod and main.go are required)"
fi

TAG="${RELEASE_TAG:-}"
VERSION="${RELEASE_VERSION:-}"
if [ -z "$VERSION" ]; then
  VERSION="0.0.0"
  warn "RELEASE_VERSION is empty; using '$VERSION' for the generated version strings"
fi
PRERELEASE="${RELEASE_PRERELEASE:-false}"
REPO="${GITHUB_REPOSITORY:-nginx-ui}"
FORGEJO_DIR="${FORGEJO_DIR:-$WORKSPACE/.forgejo}"

RUNNER_TEMP="${RUNNER_TEMP:-/tmp}"
case "$RUNNER_TEMP" in /*) ;; *) RUNNER_TEMP="$(pwd)/$RUNNER_TEMP" ;; esac
BUILD_ROOT="$RUNNER_TEMP/nginx-ui-release"
TOOLS="$BUILD_ROOT/tools"
ASSETS="$BUILD_ROOT/assets"
WORK="$BUILD_ROOT/work"

ASSETS_FILE="${RELEASE_ASSETS_FILE:-$BUILD_ROOT/release-assets.txt}"
case "$ASSETS_FILE" in /*) ;; *) ASSETS_FILE="$WORKSPACE/$ASSETS_FILE" ;; esac

MUSL_CC_BASE_URL="${MUSL_CC_BASE_URL:-https://musl.cc}"
MUSL_CC_BASE_URL="${MUSL_CC_BASE_URL%/}"
RELEASE_TARGETS="${RELEASE_TARGETS:-}"
RELEASE_TARGETS_NORM=",$(printf '%s' "$RELEASE_TARGETS" | tr -d ' ' | tr ',' ','),"
RELEASE_BUILD_JOBS="${RELEASE_BUILD_JOBS:-2}"
case "$RELEASE_BUILD_JOBS" in
  ''|*[!0-9]*|0) die "RELEASE_BUILD_JOBS must be a positive integer, got '$RELEASE_BUILD_JOBS'" ;;
esac

GO_VERSION_REQUIRED="$(sed -n 's/^go[[:space:]][[:space:]]*\([0-9][0-9.]*\).*/\1/p' go.mod | head -n 1)"
[ -n "$GO_VERSION_REQUIRED" ] || die "cannot read the Go version from go.mod"

KEEP_DIR=""
case "${RELEASE_PREPARE_KEEP:-}" in
  1|true|yes) KEEP_DIR=1 ;;
esac

# A fresh assets/work directory per run: stale archives must never leak into the
# Release. The tool cache is intentionally kept between runs.
rm -rf "$ASSETS" "$WORK"
mkdir -p "$TOOLS" "$ASSETS" "$WORK"
mkdir -p "$(dirname "$ASSETS_FILE")"
: > "$ASSETS_FILE"

log "==================================================================="
log " nginx-ui release prepare"
log "   repository:  $REPO"
log "   tag:         ${TAG:-<unset>}  version: $VERSION  prerelease: $PRERELEASE"
log "   commit:      ${RELEASE_SHA:-<unset>}"
log "   workspace:   $WORKSPACE"
log "   build root:  $BUILD_ROOT"
log "   targets:     ${RELEASE_TARGETS:-<all>}"
log "   parallelism: $RELEASE_BUILD_JOBS target(s) at a time"
log "==================================================================="

info "targets that cannot be built in this container are skipped with a reason:"
skip "termux-arm64-v8a (android/arm64): the Android NDK is not available in the release job container"
skip "macos-64 / macos-arm64-v8a (darwin): CGO darwin binaries need a macOS runner"
skip "OpenWrt package feed: building .apk/.ipk packages needs the OpenWrt SDK"
skip "minisign signatures (.minisig): release hooks do not receive the signing key"

# ---------------------------------------------------------------------------
# Generic helpers
# ---------------------------------------------------------------------------

http_get() {
  _hg_url="$1"
  _hg_out="$2"
  rm -f "$_hg_out"
  if command -v curl >/dev/null 2>&1; then
    curl -fL --retry 3 --retry-all-errors --retry-delay 2 --connect-timeout 30 -o "$_hg_out" "$_hg_url" || { rm -f "$_hg_out"; return 1; }
  elif command -v wget >/dev/null 2>&1; then
    wget -q -O "$_hg_out" "$_hg_url" || { rm -f "$_hg_out"; return 1; }
  else
    warn "neither curl nor wget is available"
    return 1
  fi
  [ -s "$_hg_out" ] || { rm -f "$_hg_out"; return 1; }
  return 0
}

# Version comparison for dotted numeric versions: version_ge A B -> A >= B.
version_ge() {
  [ "$(printf '%s\n%s\n' "$2" "$1" | sort -V | tail -n 1)" = "$1" ]
}

# Install extra Debian packages through the Action's ensure-tools helper (which
# knows about APT_PROXY / mirror roots). The bare apt-get path exists only for
# local runs of this hook, where the Action checkout is absent; it is never
# taken in the real release job because scripts/run.mjs is present there.
install_packages() {
  [ "$#" -gt 0 ] || return 1
  # Several targets may need a package at the same time (the MinGW compilers,
  # zip, xz-utils); the package manager takes one lock at a time, so serialize
  # the installs here.
  install_lock="$TOOLS/.install-lock"
  install_waited=0
  while ! mkdir "$install_lock" 2>/dev/null; do
    install_waited=$((install_waited + 1))
    if [ "$install_waited" -gt 900 ]; then
      warn "giving up on the package install lock after 15 minutes; removing $install_lock"
      rm -rf "$install_lock"
      break
    fi
    sleep 1
  done
  install_rc=0
  if [ -f "$FORGEJO_DIR/scripts/run.mjs" ] && command -v node >/dev/null 2>&1; then
    info "ensure-tools: installing $*"
    if RELEASE_JOB_PACKAGES="$*" node "$FORGEJO_DIR/scripts/run.mjs" ensure-tools; then
      install_rc=0
    else
      warn "ensure-tools failed to install: $*"
      install_rc=1
    fi
  elif [ "$(id -u)" = "0" ] && command -v apt-get >/dev/null 2>&1; then
    warn "action ensure-tools is unavailable; falling back to apt-get for: $*"
    if apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "$@"; then
      install_rc=0
    else
      install_rc=$?
    fi
  else
    warn "cannot install packages ($*): no ensure-tools helper and apt-get is not usable"
    install_rc=1
  fi
  rmdir "$install_lock" 2>/dev/null || true
  return "$install_rc"
}

# ---------------------------------------------------------------------------
# Toolchains
# ---------------------------------------------------------------------------

# The first http(s) entry of GOPROXY without a trailing slash; empty when
# GOPROXY is unset or names only direct/off.
go_module_proxy() {
  _gmp_raw="${GOPROXY:-}"
  [ -n "$_gmp_raw" ] || return 0
  _gmp_ifs="$IFS"
  IFS=','
  for _gmp_item in $_gmp_raw; do
    _gmp_item="${_gmp_item# }"
    _gmp_item="${_gmp_item% }"
    case "$_gmp_item" in
      http://* | https://*)
        IFS="$_gmp_ifs"
        printf '%s' "${_gmp_item%/}"
        return 0
        ;;
    esac
  done
  IFS="$_gmp_ifs"
  return 0
}

setup_go() {
  # Use the Go on PATH when it satisfies go.mod, otherwise download exactly the
  # version go.mod pins (GOTOOLCHAIN=local keeps the go command from trying to
  # fetch a toolchain itself, which would bypass the proxy setup).
  go_candidate="$(command -v go 2>/dev/null || true)"
  if [ -n "$go_candidate" ]; then
    go_have="$(GOTOOLCHAIN=local go version 2>/dev/null | awk '{print $3}' | sed 's/^go//' || true)"
    if [ -n "$go_have" ] && version_ge "$go_have" "$GO_VERSION_REQUIRED"; then
      GO_BIN="$(command -v go)"
      export GOTOOLCHAIN=local
      PATH="$(dirname "$GO_BIN"):$PATH"; export PATH
      info "using Go $go_have (go.mod requires $GO_VERSION_REQUIRED)"
      return 0
    fi
    info "Go on PATH is '${go_have:-unknown}', which does not satisfy go.mod's $GO_VERSION_REQUIRED"
  fi

  go_dir="$TOOLS/go"
  if [ -x "$go_dir/bin/go" ]; then
    go_have="$("$go_dir/bin/go" version 2>/dev/null | awk '{print $3}' | sed 's/^go//' || true)"
    if [ -n "$go_have" ] && version_ge "$go_have" "$GO_VERSION_REQUIRED"; then
      GO_BIN="$go_dir/bin/go"
      export GOTOOLCHAIN=local
      PATH="$go_dir/bin:$PATH"; export PATH
      info "using cached Go $go_have from $go_dir"
      return 0
    fi
  fi

  # The toolchain is published as the module golang.org/toolchain, so a
  # configured GOPROXY serves it like any other module. go.dev is only used
  # when no module proxy is configured.
  go_proxy="$(go_module_proxy)"
  if [ -n "$go_proxy" ]; then
    go_zip="$TOOLS/go-toolchain.zip"
    go_zip_url="${go_proxy}/golang.org/toolchain/@v/v0.0.1-go${GO_VERSION_REQUIRED}.linux-amd64.zip"
    info "downloading Go $GO_VERSION_REQUIRED from $go_zip_url"
    if http_get "$go_zip_url" "$go_zip"; then
      if command -v unzip >/dev/null 2>&1 && unzip -tq "$go_zip" >/dev/null 2>&1; then
        go_extract="$TOOLS/go-extract.$$"
        rm -rf "$go_extract"
        mkdir -p "$go_extract"
        if unzip -q "$go_zip" -d "$go_extract" &&
          [ -x "$go_extract/golang.org/toolchain@v0.0.1-go${GO_VERSION_REQUIRED}.linux-amd64/bin/go" ]; then
          rm -rf "$go_dir"
          mv "$go_extract/golang.org/toolchain@v0.0.1-go${GO_VERSION_REQUIRED}.linux-amd64" "$go_dir"
          rm -rf "$go_extract" "$go_zip"
          GO_BIN="$go_dir/bin/go"
          export GOTOOLCHAIN=local
          PATH="$go_dir/bin:$PATH"; export PATH
          info "using Go $("$GO_BIN" version | awk '{print $3}') from $go_proxy"
          return 0
        fi
        rm -rf "$go_extract"
        warn "the Go toolchain module from $go_proxy does not contain bin/go"
      else
        warn "the Go toolchain download from $go_proxy is not a usable zip (or unzip is missing)"
      fi
      rm -f "$go_zip"
    else
      warn "failed to download $go_zip_url"
    fi
  fi

  go_tar="$TOOLS/go.tar.gz"
  go_url="https://go.dev/dl/go${GO_VERSION_REQUIRED}.linux-amd64.tar.gz"
  info "downloading Go $GO_VERSION_REQUIRED from $go_url"
  http_get "$go_url" "$go_tar" || { warn "failed to download $go_url"; return 1; }
  rm -rf "$go_dir"
  mkdir -p "$go_dir"
  if ! tar -C "$go_dir" -xzf "$go_tar" --strip-components=1; then
    warn "failed to extract the Go toolchain"
    rm -f "$go_tar"
    return 1
  fi
  rm -f "$go_tar"
  [ -x "$go_dir/bin/go" ] || { warn "the Go toolchain does not contain bin/go"; return 1; }
  GO_BIN="$go_dir/bin/go"
  export GOTOOLCHAIN=local
  PATH="$go_dir/bin:$PATH"; export PATH
  info "using downloaded Go $("$GO_BIN" version | awk '{print $3}') from $go_dir"
}

setup_bun() {
  if command -v bun >/dev/null 2>&1; then
    info "using bun $(bun --version) from $(command -v bun)"
    return 0
  fi
  command -v npm >/dev/null 2>&1 || { warn "neither bun nor npm is available"; return 1; }
  info "installing bun@1.4.5 with npm (matches package.json packageManager)"
  if ! npm install -g bun@1.4.5; then
    warn "npm install -g bun@1.4.5 failed"
    return 1
  fi
  command -v bun >/dev/null 2>&1 || { warn "bun is still not on PATH after npm install"; return 1; }
  info "using bun $(bun --version) from $(command -v bun)"
}

# Build and package the musl cross toolchain for <prefix>. Sets TOOL_BIN_DIR.
musl_toolchain() {
  musl_prefix="$1"
  musl_dir="$TOOLS/musl/$musl_prefix"
  musl_gcc="$musl_dir/bin/$musl_prefix-gcc"
  musl_cxx="$musl_dir/bin/$musl_prefix-g++"

  if [ -x "$musl_gcc" ] && [ -x "$musl_cxx" ]; then
    TOOL_BIN_DIR="$musl_dir/bin"
    return 0
  fi

  musl_tar="$TOOLS/musl/$musl_prefix-cross.tgz"
  musl_url="$MUSL_CC_BASE_URL/$musl_prefix-cross.tgz"
  info "downloading musl toolchain $musl_prefix from $musl_url"
  mkdir -p "$TOOLS/musl"
  rm -rf "$musl_dir"
  if ! http_get "$musl_url" "$musl_tar"; then
    warn "musl toolchain for $musl_prefix is not available at $musl_url"
    return 1
  fi
  # Validate before extracting: a proxy error page is not a tarball.
  if ! tar -tzf "$musl_tar" >/dev/null 2>&1; then
    warn "the musl toolchain download is not a valid gzip tarball: $musl_url"
    rm -f "$musl_tar"
    return 1
  fi
  mkdir -p "$musl_dir"
  if ! tar -C "$musl_dir" -xzf "$musl_tar" --strip-components=1 2>/dev/null; then
    warn "failed to extract the musl toolchain for $musl_prefix"
    rm -f "$musl_tar"
    return 1
  fi
  rm -f "$musl_tar"
  if [ ! -x "$musl_gcc" ] || [ ! -x "$musl_cxx" ]; then
    warn "the musl toolchain for $musl_prefix does not provide $musl_prefix-gcc/g++"
    return 1
  fi
  TOOL_BIN_DIR="$musl_dir/bin"
  return 0
}

ensure_zip() {
  command -v zip >/dev/null 2>&1 && return 0
  if [ ! -f "$TOOLS/.zip-tried" ]; then
    info "installing zip (needed for Windows archives)"
    install_packages zip || warn "could not install zip"
    : > "$TOOLS/.zip-tried"
  fi
  command -v zip >/dev/null 2>&1
}

# Debian MinGW compilers; sets TOOL_CC/TOOL_CXX from PATH.
mingw_toolchain() {
  mingw_arch="$1"
  case "$mingw_arch" in
    amd64)
      mingw_prefix="x86_64-w64-mingw32"
      mingw_pkgs="gcc-mingw-w64-x86-64 g++-mingw-w64-x86-64"
      ;;
    386)
      mingw_prefix="i686-w64-mingw32"
      mingw_pkgs="gcc-mingw-w64-i686 g++-mingw-w64-i686"
      ;;
    *)
      warn "no MinGW toolchain mapping for GOARCH=$mingw_arch"
      return 1
      ;;
  esac

  mingw_cc="$(command -v "$mingw_prefix-gcc" 2>/dev/null || true)"
  mingw_cxx="$(command -v "$mingw_prefix-g++" 2>/dev/null || true)"
  if [ -z "$mingw_cc" ] || [ -z "$mingw_cxx" ] || ! command -v zip >/dev/null 2>&1; then
    if [ ! -f "$TOOLS/.mingw-$mingw_arch-tried" ]; then
      info "installing Windows cross compiler ($mingw_prefix) and zip"
      install_packages zip $mingw_pkgs || warn "package installation failed for: zip $mingw_pkgs"
      : > "$TOOLS/.mingw-$mingw_arch-tried"
    fi
    mingw_cc="$(command -v "$mingw_prefix-gcc" 2>/dev/null || true)"
    mingw_cxx="$(command -v "$mingw_prefix-g++" 2>/dev/null || true)"
  fi
  [ -n "$mingw_cc" ] || { warn "MinGW compiler $mingw_prefix-gcc is not available"; return 1; }
  [ -n "$mingw_cxx" ] || { warn "MinGW compiler $mingw_prefix-g++ is not available"; return 1; }
  ensure_zip || { warn "zip is not available"; return 1; }

  TOOL_BIN_DIR="$(dirname "$mingw_cc")"
  TOOL_CC="$mingw_cc"
  TOOL_CXX="$mingw_cxx"
  return 0
}

# llvm-mingw 20231128 from the mstorsjo GitHub release (same as the original
# workflow) provides the arm64 Windows clang cross compiler.
llvm_mingw_toolchain() {
  llvm_dir="$TOOLS/llvm-mingw"
  llvm_cc="$llvm_dir/bin/aarch64-w64-mingw32-clang"
  llvm_cxx="$llvm_dir/bin/aarch64-w64-mingw32-clang++"

  if [ ! -x "$llvm_cc" ]; then
    if ! command -v xz >/dev/null 2>&1 && [ ! -f "$TOOLS/.xz-tried" ]; then
      info "installing xz-utils (needed to extract llvm-mingw)"
      install_packages xz-utils || warn "could not install xz-utils"
      : > "$TOOLS/.xz-tried"
    fi
    command -v xz >/dev/null 2>&1 || { warn "xz is not available; cannot extract llvm-mingw"; return 1; }

    llvm_tar="$TOOLS/llvm-mingw-20231128.tar.xz"
    llvm_url="https://github.com/mstorsjo/llvm-mingw/releases/download/20231128/llvm-mingw-20231128-ucrt-ubuntu-20.04-x86_64.tar.xz"
    info "downloading llvm-mingw 20231128 from GitHub"
    rm -rf "$llvm_dir"
    if ! http_get "$llvm_url" "$llvm_tar"; then
      warn "failed to download llvm-mingw: $llvm_url"
      return 1
    fi
    if ! tar -tJf "$llvm_tar" >/dev/null 2>&1; then
      warn "the llvm-mingw download is not a valid xz tarball"
      rm -f "$llvm_tar"
      return 1
    fi
    mkdir -p "$llvm_dir"
    if ! tar -C "$llvm_dir" -xJf "$llvm_tar" --strip-components=1; then
      warn "failed to extract llvm-mingw"
      rm -f "$llvm_tar"
      return 1
    fi
    rm -f "$llvm_tar"
  fi

  [ -x "$llvm_cc" ] || { warn "llvm-mingw does not provide aarch64-w64-mingw32-clang"; return 1; }
  ensure_zip || { warn "zip is not available"; return 1; }

  TOOL_BIN_DIR="$llvm_dir/bin"
  TOOL_CC="$llvm_cc"
  TOOL_CXX="$llvm_cxx"
  return 0
}

# ---------------------------------------------------------------------------
# Build steps
# ---------------------------------------------------------------------------

build_frontend() {
  info "installing frontend workspaces with bun install --frozen-lockfile"
  if ! bun install --frozen-lockfile; then
    warn "bun install --frozen-lockfile failed"
    return 1
  fi

  # `bun run build` first runs scripts/sync-version.sh, which copies VERSION
  # into app/package.json and the Helm chart, and vite-plugin-build-id then
  # rewrites app/src/version.json (package version plus bumped counters; the
  # build output in app/dist/version.json carries the same values). The tagged
  # checkout must stay pristine, so keep the committed files aside and put
  # them back after the build, whether the build worked or not.
  #
  # The release version is the tag's version, not the tree's VERSION file: that
  # file is the development default and may lag behind (a tree that says 4.0.0
  # can be released as 0.1.0). Writing it here makes the frontend, the chart
  # and the generated version strings agree with the tag; it is restored below
  # like the other generated files.
  version_file_backup=""
  version_source_backup=""
  package_backup=""
  chart_backup=""
  if [ -f VERSION ]; then
    if cp VERSION "$WORK/VERSION.before-build"; then
      version_file_backup="$WORK/VERSION.before-build"
    else
      warn "could not snapshot VERSION"
    fi
  fi
  if [ -f app/src/version.json ]; then
    if cp app/src/version.json "$WORK/version.json.before-build"; then
      version_source_backup="$WORK/version.json.before-build"
    else
      warn "could not snapshot app/src/version.json"
    fi
  fi
  if [ -f app/package.json ]; then
    if cp app/package.json "$WORK/package.json.before-build"; then
      package_backup="$WORK/package.json.before-build"
    else
      warn "could not snapshot app/package.json"
    fi
  fi
  if [ -f charts/nginx-ui/Chart.yaml ]; then
    if cp charts/nginx-ui/Chart.yaml "$WORK/Chart.yaml.before-build"; then
      chart_backup="$WORK/Chart.yaml.before-build"
    else
      warn "could not snapshot charts/nginx-ui/Chart.yaml"
    fi
  fi

  if [ -n "$version_file_backup" ]; then
    if ! printf '%s\n' "$VERSION" > VERSION; then
      warn "could not write VERSION = $VERSION"
    fi
  fi

  info "building the frontend with bun run build"
  rm -rf app/dist
  if ! bun run build; then
    if [ -n "$version_file_backup" ]; then
      cp "$version_file_backup" VERSION || warn "could not restore VERSION"
    fi
    if [ -n "$version_source_backup" ]; then
      cp "$version_source_backup" app/src/version.json || warn "could not restore app/src/version.json"
    fi
    if [ -n "$package_backup" ]; then
      cp "$package_backup" app/package.json || warn "could not restore app/package.json"
    fi
    if [ -n "$chart_backup" ]; then
      cp "$chart_backup" charts/nginx-ui/Chart.yaml || warn "could not restore charts/nginx-ui/Chart.yaml"
    fi
    warn "bun run build failed"
    return 1
  fi
  if [ -n "$version_source_backup" ]; then
    if cp "$version_source_backup" app/src/version.json; then
      info "restored app/src/version.json (app/dist/version.json keeps the built version and counters)"
    else
      warn "could not restore app/src/version.json"
    fi
  fi
  if [ -n "$package_backup" ]; then
    cp "$package_backup" app/package.json || warn "could not restore app/package.json"
  fi
  if [ -n "$chart_backup" ]; then
    cp "$chart_backup" charts/nginx-ui/Chart.yaml || warn "could not restore charts/nginx-ui/Chart.yaml"
  fi
  if [ -n "$version_file_backup" ]; then
    cp "$version_file_backup" VERSION || warn "could not restore VERSION"
  fi
  [ -f app/dist/index.html ] || { warn "app/dist/index.html is missing after the frontend build"; return 1; }
  [ -d app/dist/assets ] || { warn "app/dist/assets is missing after the frontend build"; return 1; }

  readme_rc=0
  for readme in README*.md; do
    [ -e "$readme" ] || continue
    cp "$readme" app/dist/ || readme_rc=1
  done
  [ "$readme_rc" -eq 0 ] || { warn "could not copy README*.md into app/dist"; return 1; }

  if ! tar -C app/dist -czf "$ASSETS/app-dist.tar.gz" .; then
    warn "failed to create app-dist.tar.gz"
    return 1
  fi
  fe_listing="$(tar -tzf "$ASSETS/app-dist.tar.gz")" || { warn "cannot list app-dist.tar.gz"; return 1; }
  printf '%s\n' "$fe_listing" | grep -qx './index.html' || { warn "app-dist.tar.gz does not contain ./index.html"; return 1; }
  printf '%s\n' "$fe_listing" | grep -q '^\./assets/' || { warn "app-dist.tar.gz does not contain ./assets/"; return 1; }
  printf '%s\n' "$fe_listing" | grep -q '^\./README.*\.md$' || { warn "app-dist.tar.gz does not contain ./README*.md"; return 1; }
  info "app-dist.tar.gz ready ($(wc -c < "$ASSETS/app-dist.tar.gz" | tr -d '[:space:]') bytes)"
  return 0
}

generate_version() {
  info "downloading Go modules"
  if ! "$GO_BIN" mod download; then
    warn "go mod download failed"
    return 1
  fi
  # cmd/version/generate.go reads app/dist/version.json (or app/src/version.json)
  # and writes the gitignored internal/version/version.gen.go.
  info "generating internal/version/version.gen.go from app/dist/version.json"
  if ! "$GO_BIN" generate cmd/version/generate.go; then
    warn "go generate cmd/version/generate.go failed"
    return 1
  fi
  [ -f internal/version/version.gen.go ] || { warn "internal/version/version.gen.go was not generated"; return 1; }
  info "generated version $VERSION ($(grep -o 'Version = "[^"]*"' internal/version/version.gen.go || true))"
  return 0
}

build_agent() {
  agent_version_value="v${VERSION}+agent.$(date -u +%Y%m%d%H%M)"
  agent_commit="$(git rev-parse --short HEAD 2>/dev/null || true)"
  [ -n "$agent_commit" ] || agent_commit="unknown"
  agent_built_at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  agent_ldflags="-s -w -X main.agentVersionValue=$agent_version_value -X main.agentBuildCommit=$agent_commit -X main.agentBuildTime=$agent_built_at"

  info "standalone agent version: $agent_version_value (commit $agent_commit)"
  for agent_arch in amd64 arm64; do
    agent_out="$ASSETS/nginx-ui-agent-linux-$agent_arch"
    info "building standalone agent for linux/$agent_arch"
    if ! ( cd "$WORKSPACE" && env CGO_ENABLED=0 GOTOOLCHAIN=local GOOS=linux GOARCH="$agent_arch" \
      "$GO_BIN" build -trimpath -buildvcs=false -ldflags "$agent_ldflags" -o "$agent_out" ./cmd/agent ); then
      warn "failed to build the standalone agent for linux/$agent_arch"
      return 1
    fi
    [ -s "$agent_out" ] || { warn "the standalone agent binary is empty: $agent_out"; return 1; }
    chmod 0755 "$agent_out"
  done
  return 0
}

# Build, archive and digest one target. Return codes: 0 built, 1 toolchain
# (or an equivalent precondition) unavailable, 2 build/archive failure.
build_target() {
  target_name="$1"
  target_goos="$2"
  target_goarch="$3"
  target_goarm="$4"
  target_prefix="$5"
  target_kind="$6"

  target_binary="nginx-ui"
  [ "$target_goos" = "windows" ] && target_binary="nginx-ui.exe"
  target_dist="$WORK/dist-$target_name"

  TOOL_BIN_DIR=""
  TOOL_CC=""
  TOOL_CXX=""
  case "$target_kind" in
    musl)
      if ! musl_toolchain "$target_prefix"; then
        skip "$target_name: musl cross toolchain '$target_prefix' is unavailable (see [WARN] above)"
        return 1
      fi
      TOOL_CC="$TOOL_BIN_DIR/$target_prefix-gcc"
      TOOL_CXX="$TOOL_BIN_DIR/$target_prefix-g++"
      target_ldflags="-w --extldflags '-static'"
      ;;
    mingw)
      if ! mingw_toolchain "$target_goarch"; then
        skip "$target_name: MinGW cross compiler for $target_goarch is unavailable (see [WARN] above)"
        return 1
      fi
      target_ldflags="-w"
      ;;
    llvmmingw)
      if ! llvm_mingw_toolchain; then
        skip "$target_name: llvm-mingw cross compiler is unavailable (see [WARN] above)"
        return 1
      fi
      target_ldflags="-w"
      ;;
    *)
      warn "unknown toolchain kind '$target_kind' for $target_name"
      return 2
      ;;
  esac

  rm -rf "$target_dist"
  mkdir -p "$target_dist"
  target_build_time="$(date +%s)"
  info "building $target_name ($target_goos/$target_goarch${target_goarm:+/v$target_goarm}) with CC=$TOOL_CC"
  if ! (
    cd "$WORKSPACE"
    export CGO_ENABLED=1 GOTOOLCHAIN=local GOOS="$target_goos" GOARCH="$target_goarch" CC="$TOOL_CC" CXX="$TOOL_CXX"
    if [ -n "$target_goarm" ]; then export GOARM="$target_goarm"; fi
    if [ -n "$TOOL_BIN_DIR" ]; then PATH="$TOOL_BIN_DIR:$PATH"; export PATH; fi
    "$GO_BIN" build -trimpath -tags=jsoniter \
      -ldflags "$target_ldflags -X 'github.com/0xJacky/Nginx-UI/settings.buildTime=$target_build_time'" \
      -o "$target_dist/$target_binary" main.go
  ); then
    warn "$target_name: go build failed"
    return 2
  fi
  [ -s "$target_dist/$target_binary" ] || { warn "$target_name: go build produced no $target_binary"; return 2; }

  readme_rc=0
  for readme in README*.md; do
    [ -e "$readme" ] || continue
    cp "$readme" "$target_dist/" || readme_rc=1
  done
  [ "$readme_rc" -eq 0 ] || { warn "$target_name: could not copy README*.md into the archive"; return 2; }

  target_targz="$ASSETS/nginx-ui-$target_name.tar.gz"
  if ! ( cd "$target_dist" && find . -mindepth 1 -printf '%P\n' | tar --no-recursion -zcf "$target_targz" -T - ); then
    warn "$target_name: failed to create nginx-ui-$target_name.tar.gz"
    return 2
  fi
  if ! tar -tzf "$target_targz" | grep -qx "$target_binary"; then
    warn "$target_name: the archive does not contain $target_binary"
    return 2
  fi
  if ! tar -tzf "$target_targz" | grep -q '^README.*\.md$'; then
    warn "$target_name: the archive does not contain README*.md"
    return 2
  fi
  if ! sha512sum "$target_targz" | awk '{print $1}' > "$target_targz.digest"; then
    warn "$target_name: failed to write the sha512 digest"
    return 2
  fi

  if [ "$target_goos" = "windows" ]; then
    target_zip="$ASSETS/nginx-ui-$target_name.zip"
    if ! ( cd "$target_dist" && zip -q -r "$target_zip" . ); then
      warn "$target_name: failed to create nginx-ui-$target_name.zip"
      return 2
    fi
    if ! sha512sum "$target_zip" | awk '{print $1}' > "$target_zip.digest"; then
      warn "$target_name: failed to write the zip sha512 digest"
      return 2
    fi
  fi

  info "packaged $target_name"
  return 0
}

target_selected() {
  [ -z "$RELEASE_TARGETS" ] && return 0
  case "$RELEASE_TARGETS_NORM" in
    *",$1,"*) return 0 ;;
    *) return 1 ;;
  esac
}

# The target table: NAME|GOOS|GOARCH|GOARM|CC prefix|toolchain kind.
# NAMEs are the ones from internal/upgrader/build_info.json.
write_target_table() {
  cat > "$WORK/targets.txt" <<'TARGETS'
linux-64|linux|amd64||x86_64-linux-musl|musl
linux-32|linux|386||i686-linux-musl|musl
linux-arm64-v8a|linux|arm64||aarch64-linux-musl|musl
linux-arm32-v7a|linux|arm|7|armv7l-linux-musleabihf|musl
linux-arm32-v6|linux|arm|6|armv5l-linux-musleabihf|musl
linux-arm32-v5|linux|arm|5|arm-linux-musleabi|musl
linux-riscv64|linux|riscv64||riscv64-linux-musl|musl
linux-loong64|linux|loong64||loongarch64-linux-musl|musl
linux-mips64le|linux|mips64le||mips64el-linux-musl|musl
linux-mips64|linux|mips64||mips64-linux-musl|musl
linux-mips32le|linux|mipsle||mipsel-linux-musl|musl
linux-mips32|linux|mips||mips-linux-musl|musl
windows-64|windows|amd64||x86_64-w64-mingw32|mingw
windows-32|windows|386||i686-w64-mingw32|mingw
windows-arm64-v8a|windows|arm64||aarch64-w64-mingw32|llvmmingw
TARGETS
}

validate_target_filter() {
  [ -n "$RELEASE_TARGETS" ] || return 0
  known_targets=""
  while IFS='|' read -r known_name known_rest; do
    [ -n "$known_name" ] || continue
    known_targets="$known_targets $known_name"
  done < "$WORK/targets.txt"
  for wanted in $(printf '%s' "$RELEASE_TARGETS" | tr ',' ' '); do
    case " $known_targets " in
      *" $wanted "*) ;;
      *) die "unknown RELEASE_TARGETS entry '$wanted'; known targets:$known_targets" ;;
    esac
  done
}

build_targets() {
  targets_built=0
  targets_skipped=0
  targets_failed=0
  targets_total=0
  mkdir -p "$WORK/logs"
  : > "$WORK/results.txt"
  batch_pids=""
  batch_names=""
  batch_size=0

  # Report one finished target: its status line, the lines that explain a skip
  # or a warning, and the tail of its log when it failed.
  report_target() {
    report_name="$1"
    report_rc="$2"
    report_log="$WORK/logs/$report_name.log"
    case "$report_rc" in
      0) report_status=built ;;
      1) report_status=skipped ;;
      *) report_status=failed ;;
    esac
    log "==> $report_name: $report_status"
    if [ -f "$report_log" ]; then
      grep -E '^\[(SKIP|WARN|ERROR)\]' "$report_log" || true
      if [ "$report_rc" -ne 0 ] && [ "$report_rc" -ne 1 ]; then
        log "    --- tail of $report_log ---"
        tail -n 20 "$report_log" | sed 's/^/    /'
      fi
    fi
    printf '%s|%s|%s\n' "$report_name" "$report_rc" "$report_status" >> "$WORK/results.txt"
  }

  # Wait for the targets started since the last call.
  collect_batch() {
    for collect_index in $batch_pids; do
      collect_pid="${collect_index%%:*}"
      collect_name="${collect_index#*:}"
      if wait "$collect_pid"; then
        collect_rc=0
      else
        collect_rc=$?
      fi
      report_target "$collect_name" "$collect_rc"
    done
    batch_pids=""
    batch_size=0
  }

  while IFS='|' read -r t_name t_goos t_goarch t_goarm t_prefix t_kind; do
    [ -n "$t_name" ] || continue
    if ! target_selected "$t_name"; then
      info "not selected: $t_name"
      continue
    fi
    targets_total=$((targets_total + 1))
    # Each target runs in its own subshell with its own log; nothing they share
    # (the Go module and build caches, the toolchain directories, the asset
    # names) is written concurrently. Package installs are serialized in
    # install_packages.
    ( build_target "$t_name" "$t_goos" "$t_goarch" "$t_goarm" "$t_prefix" "$t_kind" ) \
      > "$WORK/logs/$t_name.log" 2>&1 &
    batch_pids="$batch_pids $!:$t_name"
    batch_size=$((batch_size + 1))
    if [ "$batch_size" -ge "$RELEASE_BUILD_JOBS" ]; then
      collect_batch
    fi
  done < "$WORK/targets.txt"

  if [ "$batch_size" -gt 0 ]; then
    collect_batch
  fi

  while IFS='|' read -r r_name r_rc r_status; do
    [ -n "$r_name" ] || continue
    case "$r_status" in
      built) targets_built=$((targets_built + 1)) ;;
      skipped) targets_skipped=$((targets_skipped + 1)) ;;
      *) targets_failed=$((targets_failed + 1)) ;;
    esac
  done < "$WORK/results.txt"

  info "target summary: $targets_built built, $targets_skipped skipped, $targets_failed failed (of $targets_total selected)"
  [ "$targets_failed" -eq 0 ] || warn "some targets failed to build; the rest of the release assets are still produced"
  return 0
}

# Write SHA256SUMS for every asset and list the absolute asset paths.
finalize_assets() {
  asset_list="$WORK/asset-list.txt"
  if ! ( cd "$ASSETS" && find . -maxdepth 1 -type f ! -name SHA256SUMS -printf '%f\n' | LC_ALL=C sort > "$asset_list" ); then
    warn "failed to enumerate the built assets"
    return 1
  fi
  asset_count="$(wc -l < "$asset_list" | tr -d '[:space:]')"
  [ "$asset_count" -gt 0 ] || { warn "no release asset was produced"; return 1; }

  if ! ( cd "$ASSETS" && while IFS= read -r asset_name; do sha256sum "$asset_name"; done < "$asset_list" > SHA256SUMS ); then
    warn "failed to write SHA256SUMS"
    return 1
  fi

  : > "$ASSETS_FILE"
  while IFS= read -r asset_name; do
    [ -f "$ASSETS/$asset_name" ] && printf '%s\n' "$ASSETS/$asset_name" >> "$ASSETS_FILE"
  done < "$asset_list"
  printf '%s\n' "$ASSETS/SHA256SUMS" >> "$ASSETS_FILE"

  while IFS= read -r asset_path; do
    [ -f "$asset_path" ] || { warn "listed asset is not a regular file: $asset_path"; return 1; }
  done < "$ASSETS_FILE"

  info "wrote $(wc -l < "$ASSETS_FILE" | tr -d '[:space:]') asset paths to $ASSETS_FILE"
  info "release assets in $ASSETS:"
  while IFS= read -r asset_path; do
    printf '  %s\n' "$(basename "$asset_path")"
  done < "$ASSETS_FILE"
  return 0
}

# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------

info "step 1/6: Go toolchain (go.mod requires $GO_VERSION_REQUIRED)"
setup_go || die "failed to provision the Go toolchain"

info "step 2/6: bun toolchain"
setup_bun || die "failed to provision bun"

info "step 3/6: frontend build"
build_frontend || die "frontend build failed; nothing to publish"

info "step 4/6: generated version"
generate_version || die "failed to generate internal/version/version.gen.go"

info "step 5/6: standalone agent binaries"
build_agent || die "failed to build the standalone agent binaries"

info "step 6/6: release targets"
write_target_table
validate_target_filter
build_targets

finalize_assets || die "failed to write the release asset list"

if [ -z "$KEEP_DIR" ]; then
  rm -rf "$WORK"
else
  info "keeping the build directory (RELEASE_PREPARE_KEEP=1): $BUILD_ROOT"
fi

log "==================================================================="
info "release prepare completed: version $VERSION, $(wc -l < "$ASSETS_FILE" | tr -d '[:space:]') assets"
log "==================================================================="
