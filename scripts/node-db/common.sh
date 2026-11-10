#!/usr/bin/env bash
# Shared helpers for the node-db integration environment scripts.
#
# Sourcing this file only defines constants and functions; it never modifies
# the repository and never runs destructive commands.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
DIST_DIR="$SCRIPT_DIR/dist"
DATA_ROOT="$SCRIPT_DIR/data"

# Cached Go toolchain: go.mod requires Go 1.27.3 while the system Go may
# differ, and automatic toolchain download is disabled in this environment.
GO_TOOLCHAIN_DIR="${GO_TOOLCHAIN_DIR:-/root/.go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.3.linux-amd64/bin}"

# Hard cap enforced by .github/scripts/check-agent-size.sh (12 MiB).
AGENT_SIZE_LIMIT_BYTES="12582912"

log() { echo "[node-db] $*"; }
warn() { echo "[node-db] WARN: $*" >&2; }
die() { echo "[node-db] ERROR: $*" >&2; exit 1; }

require_cmd() {
  command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"
}

file_size() { stat -c '%s' "$1"; }

sha256_file() { sha256sum "$1" | cut -d' ' -f1; }

setup_go_toolchain() {
  if [ -x "$GO_TOOLCHAIN_DIR/go" ]; then
    PATH="$GO_TOOLCHAIN_DIR:$PATH"
    export PATH
  else
    warn "cached Go toolchain not found at $GO_TOOLCHAIN_DIR; falling back to go from PATH"
  fi
  export GOTOOLCHAIN=local
  export GOWORK=off
  require_cmd go
  log "go: $(go version) (GOTOOLCHAIN=local GOWORK=off)"
}

port_in_use_local() {
  local port="$1"
  if command -v ss >/dev/null 2>&1; then
    ss -lnt 2>/dev/null | grep -q ":$port " && return 0
    return 1
  fi
  if command -v netstat >/dev/null 2>&1; then
    netstat -lnt 2>/dev/null | grep -q ":$port " && return 0
    return 1
  fi
  warn "neither ss nor netstat is available; cannot check local port $port"
  return 1
}

wait_for_http_ok() {
  local url="$1" timeout_s="${2:-60}" i code
  i=0
  while [ "$i" -lt "$timeout_s" ]; do
    code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "$url" 2>/dev/null || true)"
    if [ "$code" = "200" ]; then
      return 0
    fi
    sleep 1
    i=$((i + 1))
  done
  return 1
}

tail_file() {
  local file="$1" lines="${2:-20}"
  if [ -f "$file" ]; then
    tail -n "$lines" "$file"
  else
    echo "(no log file at $file)"
  fi
}
