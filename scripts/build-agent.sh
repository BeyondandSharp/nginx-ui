#!/usr/bin/env bash
# Build the standalone nginx-ui agent (./cmd/agent).
#
# The agent is the single static binary used by lightweight nodes: it keeps no
# database and only serves the protocol-2 node APIs. This script pins the Go
# toolchain required by design/CONTRACT.md §6, cross-compiles with CGO_ENABLED=0,
# injects the version with -ldflags and prints the artifact digest so callers
# (dev-docker.sh, CI) can record exactly what they deployed.
#
# Usage: scripts/build-agent.sh --version <version> [--os <os>] [--arch <arch>] [--out <path>]
#        [--commit <sha>] [--built-at <timestamp>]
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

# The system Go version does not match the project's, so the checked-in
# toolchain module is used (design/CONTRACT.md §6). GO_BIN may be overridden
# for tooling experiments, but the default is the supported toolchain.
GO_BIN="${GO_BIN:-/root/.go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.4.linux-amd64/bin/go}"

OS="linux"
ARCH="amd64"
VERSION=""
OUT=""
COMMIT=""
BUILT_AT=""

usage() {
  cat <<'EOF'
Usage: build-agent.sh --version <version> [--os <os>] [--arch <arch>] [--out <path>]
                       [--commit <sha>] [--built-at <timestamp>]

Build the standalone nginx-ui agent from ./cmd/agent.

Options:
  --os       target GOOS (default: linux)
  --arch     target GOARCH (default: amd64)
  --version  version injected into main.agentVersionValue (required)
  --out      output path (default: <repo>/dist/nginx-ui-agent-<os>-<arch>, with .exe on windows)
  --commit   short git commit injected into main.agentBuildCommit (optional)
  --built-at RFC3339 UTC timestamp injected into main.agentBuildTime (optional)
  -h, --help show this help and exit

Environment:
  GO_BIN     Go toolchain to use (default: the toolchain pinned in CONTRACT.md §6)
  GOARM      ARM ABI, 5|6|7 (passed through when --arch arm)
EOF
}

require_value() {
  if [ "$#" -lt 2 ] || [ -z "$2" ]; then
    echo "missing value for $1" >&2
    usage >&2
    exit 2
  fi
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --os)
      require_value "$@"
      OS="$2"
      shift 2
      ;;
    --arch)
      require_value "$@"
      ARCH="$2"
      shift 2
      ;;
    --version)
      require_value "$@"
      VERSION="$2"
      shift 2
      ;;
    --out)
      require_value "$@"
      OUT="$2"
      shift 2
      ;;
    --commit)
      require_value "$@"
      COMMIT="$2"
      shift 2
      ;;
    --built-at)
      require_value "$@"
      BUILT_AT="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [ -z "$VERSION" ]; then
  echo "--version is required" >&2
  usage >&2
  exit 2
fi
# The version is expanded inside the linker flag, so it must not break the
# argument or the ldflags quoting.
case "$VERSION" in
  *[[:space:]]*|*\'*|*\"*)
    echo "--version must not contain whitespace or quotes: $VERSION" >&2
    exit 2
    ;;
esac

case "$COMMIT" in
  *[[:space:]]*)
    echo "--commit must not contain whitespace: $COMMIT" >&2
    exit 2
    ;;
esac
case "$BUILT_AT" in
  *[[:space:]]*)
    echo "--built-at must not contain whitespace: $BUILT_AT" >&2
    exit 2
    ;;
esac

if [ -z "$OS" ] || [ -z "$ARCH" ]; then
  echo "--os and --arch must not be empty" >&2
  exit 2
fi

if [ ! -x "$GO_BIN" ]; then
  echo "Go toolchain not found or not executable: $GO_BIN" >&2
  echo "Set GO_BIN to the toolchain required by design/CONTRACT.md §6." >&2
  exit 1
fi

if [ -z "$OUT" ]; then
  OUT="$REPO_ROOT/dist/nginx-ui-agent-$OS-$ARCH"
  if [ "$OS" = "windows" ]; then
    OUT="$OUT.exe"
  fi
fi

# The build runs from the repository root, so anchor a relative --out to the
# caller's working directory before changing into the repository.
case "$OUT" in
  /*) ;;
  *) OUT="$PWD/$OUT" ;;
esac

OUT_DIR="$(dirname "$OUT")"
mkdir -p "$OUT_DIR"

echo "==> building nginx-ui-agent $VERSION for $OS/$ARCH"
echo "    toolchain: $GO_BIN"
echo "    output:    $OUT"

# -trimpath and -buildvcs=false keep the binary reproducible from a plain source
# tree; -s -w strips the symbol table. CGO_ENABLED=0 keeps the agent static, as
# required for lightweight nodes. Build metadata is injected only when
# cmd/agent/version.go declares the corresponding variables.
LDFLAGS=(-s -w "-X" "main.agentVersionValue=$VERSION")
if [ -n "$COMMIT" ] && grep -q 'agentBuildCommit' "$REPO_ROOT/cmd/agent/version.go" 2>/dev/null; then
  LDFLAGS+=("-X" "main.agentBuildCommit=$COMMIT")
fi
if [ -n "$BUILT_AT" ] && grep -q 'agentBuildTime' "$REPO_ROOT/cmd/agent/version.go" 2>/dev/null; then
  LDFLAGS+=("-X" "main.agentBuildTime=$BUILT_AT")
fi

(
  cd "$REPO_ROOT"
  GOTOOLCHAIN=local GOWORK=off CGO_ENABLED=0 GOOS="$OS" GOARCH="$ARCH" \
    "$GO_BIN" build \
    -trimpath \
    -buildvcs=false \
    -ldflags "${LDFLAGS[*]}" \
    -o "$OUT" \
    ./cmd/agent
)

if [ ! -f "$OUT" ]; then
  echo "build finished without producing $OUT" >&2
  exit 1
fi
chmod +x "$OUT" 2>/dev/null || true

BYTES="$(wc -c < "$OUT" | tr -d '[:space:]')"
SHA256="$(sha256sum "$OUT" | awk '{print $1}')"
HUMAN="$(awk -v bytes="$BYTES" 'BEGIN { printf "%.2f MiB", bytes / 1048576 }')"

printf 'agent binary:  %s\n' "$OUT"
printf 'agent version: %s\n' "$VERSION"
printf 'target:        %s/%s\n' "$OS" "$ARCH"
printf 'bytes:         %s (%s)\n' "$BYTES" "$HUMAN"
printf 'sha256:        %s\n' "$SHA256"
