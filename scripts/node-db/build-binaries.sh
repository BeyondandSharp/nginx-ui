#!/usr/bin/env bash
# Build the linux/amd64 controller, headless agent and node-db module
# artifacts used by the node-db integration environment.
#
# The agent MUST be built with CGO_ENABLED=0. It is deployed to hosts without a
# C toolchain, has to stay statically linked for musl hosts such as Alpine, and
# must stay below the 12 MiB cap enforced by
# .github/scripts/check-agent-size.sh.
#
# The controller imports mattn/go-sqlite3 through CGO, so it is built with
# CGO_ENABLED=1 and is a glibc binary (Debian/Ubuntu compatible). Its unembed
# tag removes the embedded frontend assets, which keeps the integration build
# fast and small. The controller also contains the "nginx-ui node-db" lifecycle
# CLI used by node-db-smoke.sh.
#
# The node-db module is the static, JSON-lines node artifact used on hosts that
# cannot run the glibc controller (the Alpine integration node). It reads the
# node database root and node key from the module environment.
#
# Usage:
#   ./build-binaries.sh [--controller-only|--agent-only|--module-only] [--no-module] [--clean]
#
# Environment:
#   VERSION          version string stamped into both binaries (default: git describe)
#   SKIP_SIZE_GUARD  set to 1 to skip the agent size guard (not recommended)
#
# The script only writes below scripts/node-db/dist and is safe to re-run.

here="$(cd "$(dirname "$0")" && pwd)"
. "$here/common.sh"

build_controller=1
build_agent=1
build_module=1
do_clean=0

while [ $# -gt 0 ]; do
  case "$1" in
    --controller-only) build_agent=0; build_module=0 ;;
    --agent-only) build_controller=0; build_module=0 ;;
    --module-only) build_controller=0; build_agent=0 ;;
    --no-module) build_module=0 ;;
    --clean) do_clean=1 ;;
    -h|--help)
      sed -n '2,31p' "$0"
      exit 0
      ;;
    *)
      die "unknown argument: $1 (see --help)"
      ;;
  esac
  shift
done

setup_go_toolchain
require_cmd file
require_cmd sha256sum

if [ "$do_clean" = "1" ]; then
  log "removing build output directory $DIST_DIR"
  rm -rf "$DIST_DIR"
fi
mkdir -p "$DIST_DIR"

version="${VERSION:-}"
if [ -z "$version" ]; then
  version="$(git -C "$REPO_ROOT" describe --tags --always --dirty 2>/dev/null || true)"
fi
if [ -z "$version" ]; then
  version="dev"
fi
log "version: $version"

controller_out="$DIST_DIR/nginx-ui-linux-amd64"
agent_out="$DIST_DIR/nginx-ui-agent-linux-amd64"
module_out="$DIST_DIR/nginx-nodedb-module-linux-amd64"

print_artifact() {
  local label="$1" path="$2"
  echo
  echo "[$label]"
  echo "  path:   $path"
  echo "  size:   $(file_size "$path") bytes"
  echo "  sha256: $(sha256_file "$path")"
  echo "  type:   $(file -b "$path")"
}

if [ "$build_controller" = "1" ]; then
  log "building controller (GOOS=linux GOARCH=amd64 CGO_ENABLED=1 -tags=unembed)"
  started=$SECONDS
  (
    cd "$REPO_ROOT"
    CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
      -trimpath -tags=unembed \
      -ldflags "-s -w -X main.version=$version" \
      -o "$controller_out" .
  )
  log "controller built in $((SECONDS - started))s"
  print_artifact "controller linux/amd64" "$controller_out"
fi

if [ "$build_agent" = "1" ]; then
  log "building agent (GOOS=linux GOARCH=amd64 CGO_ENABLED=0 -tags=unembed,agent)"
  started=$SECONDS
  (
    cd "$REPO_ROOT"
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
      -trimpath -tags=unembed,agent \
      -ldflags "-s -w -X main.version=$version" \
      -o "$agent_out" ./cmd/agent
  )
  log "agent built in $((SECONDS - started))s"

  agent_type="$(file -b "$agent_out")"
  case "$agent_type" in
    *"statically linked"*) ;;
    *) die "agent is not statically linked; CGO_ENABLED=0 is required (type: $agent_type)" ;;
  esac

  if [ "${SKIP_SIZE_GUARD:-0}" = "1" ]; then
    warn "agent size guard skipped because SKIP_SIZE_GUARD=1"
  else
    bash "$REPO_ROOT/.github/scripts/check-agent-size.sh" "$agent_out"
  fi
  print_artifact "agent linux/amd64 CGO_ENABLED=0" "$agent_out"
fi

if [ "$build_module" = "1" ]; then
  log "building node-db module (GOOS=linux GOARCH=amd64 CGO_ENABLED=0 -tags=unembed)"
  started=$SECONDS
  (
    cd "$REPO_ROOT"
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
      -trimpath -tags=unembed \
      -ldflags "-s -w" \
      -o "$module_out" ./cmd/nginx-nodedb-module
  )
  log "node-db module built in $((SECONDS - started))s"

  module_type="$(file -b "$module_out")"
  case "$module_type" in
    *"statically linked"*) ;;
    *) die "node-db module is not statically linked; CGO_ENABLED=0 is required (type: $module_type)" ;;
  esac
  print_artifact "node-db module linux/amd64 CGO_ENABLED=0" "$module_out"
fi

echo
echo "artifacts: $DIST_DIR"
echo "next:"
echo "  $SCRIPT_DIR/controller-docker.sh up"
echo "  $SCRIPT_DIR/deploy-node.sh deploy"
echo "  $SCRIPT_DIR/node-db-smoke.sh --container nginx-ui-node-db-controller"
echo "  $SCRIPT_DIR/remote-node-db-smoke.sh run"
