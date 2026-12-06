#!/usr/bin/env bash
# Build one standalone-agent release and merge it into the local release manifest.
#
# This is the M2 tool used by the controller's "upgrade agent" flow: the
# controller serves agent binaries from a local release directory
# (design/certs-logs-upgrade.md §4.2). The artifact is built exactly like the
# lightweight agent (CGO disabled, trimpath, no VCS stamping, version injected
# with -ldflags), then scripts/agent-manifest.py records its size and sha256 in
# <OUT_DIR>/manifest.json.
#
# Usage:
#   scripts/build-agent-release.sh <version> [arch] [channel]
#
#   version  release version, e.g. v3.0.6+agent.202612051200 (required)
#   arch     GOARCH of the artifact (default: arm64)
#   channel  stable|prerelease|dev (default: stable)
#
# Environment:
#   OUT_DIR           release directory (default: <repo>/dist/agent-releases)
#   GO_BIN            Go toolchain (default: the one pinned in CONTRACT.md §6)
#   RELEASE_FILE_NAME override the artifact file name inside OUT_DIR
#   GOARM             ARM ABI, 5|6|7 (default: 7, only used when arch=arm)
#
# Examples:
#   scripts/build-agent-release.sh v3.0.6+agent.202612051200            # linux/arm64
#   scripts/build-agent-release.sh v3.0.6+agent.202612051200 amd64
#   OUT_DIR=/tmp/releases scripts/build-agent-release.sh v3.0.7+agent.202612060900 amd64 dev
#
# The script is idempotent: rebuilding the same (version, os, arch, variant)
# replaces that manifest entry and keeps entries for other versions/arches.
# Every manifest entry is checked against the file on disk before the manifest
# is written.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
MANIFEST_TOOL="$SCRIPT_DIR/agent-manifest.py"
VERSION_FILE="$REPO_ROOT/cmd/agent/version.go"

# The system Go version does not match the project's, so the checked-in
# toolchain module is used (design/CONTRACT.md §6).
GO_BIN="${GO_BIN:-/root/.go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.4.linux-amd64/bin/go}"

usage() {
  cat <<'EOF'
Usage: build-agent-release.sh <version> [arch] [channel]

Build the standalone nginx-ui agent, compute its sha256/size and merge it into
<OUT_DIR>/manifest.json for controller-driven upgrades.

Arguments:
  version  release version, e.g. v3.0.6+agent.202612051200 (required)
  arch     target GOARCH (default: arm64)
  channel  stable|prerelease|dev (default: stable)

Environment:
  OUT_DIR           release directory (default: <repo>/dist/agent-releases)
  GO_BIN            Go toolchain (default: pinned in CONTRACT.md §6)
  RELEASE_FILE_NAME override the artifact file name inside OUT_DIR
  GOARM             ARM ABI, 5|6|7 (default: 7; only used when arch=arm)
EOF
}

die() {
  echo "!! build-agent-release: $*" >&2
  exit 1
}

if [ "$#" -lt 1 ] || [ "$1" = "-h" ] || [ "$1" = "--help" ]; then
  usage
  exit 1
fi

VERSION="$1"
ARCH="${2:-arm64}"
CHANNEL="${3:-stable}"
if [ "$#" -gt 3 ]; then
  die "unexpected extra arguments: ${*:4}"
fi

# The version is expanded inside the linker flag and compared byte for byte by
# the agent (its --version output must equal the manifest version).
if ! [[ "$VERSION" =~ ^v?[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$ ]]; then
  die "invalid version '$VERSION'; want vX.Y.Z or vX.Y.Z(-pre)?(+build)?"
fi
if [ "${#VERSION}" -gt 64 ]; then
  die "version is longer than 64 characters"
fi
if ! [[ "$ARCH" =~ ^[a-z0-9]+$ ]]; then
  die "invalid arch '$ARCH'"
fi
case "$CHANNEL" in
  stable|prerelease|dev) ;;
  *) die "invalid channel '$CHANNEL'; want stable, prerelease or dev" ;;
esac

# 32-bit ARM artifacts need the ABI variant in both the file name and the
# manifest so a v6 and a v7 build cannot be confused (design §4.2.2).
VARIANT=""
if [ "$ARCH" = "arm" ]; then
  GOARM="${GOARM:-7}"
  case "$GOARM" in
    5|6|7) ;;
    *) die "invalid GOARM '$GOARM'; want 5, 6 or 7" ;;
  esac
  VARIANT="v$GOARM"
fi

if [ ! -x "$GO_BIN" ]; then
  die "Go toolchain not found or not executable: $GO_BIN (set GO_BIN, see design/CONTRACT.md §6)"
fi
if [ ! -f "$MANIFEST_TOOL" ]; then
  die "manifest tool is missing: $MANIFEST_TOOL"
fi
if ! command -v python3 >/dev/null 2>&1; then
  die "python3 is required to write the release manifest"
fi

if [ -z "${OUT_DIR:-}" ]; then
  OUT_DIR="$REPO_ROOT/dist/agent-releases"
else
  case "$OUT_DIR" in
    /*) ;;
    *) OUT_DIR="$PWD/$OUT_DIR" ;;
  esac
fi
mkdir -p "$OUT_DIR" "$OUT_DIR/notes"

if [ -n "${RELEASE_FILE_NAME:-}" ]; then
  FILE_NAME="$RELEASE_FILE_NAME"
  case "$FILE_NAME" in
    */*|..|.|"") die "RELEASE_FILE_NAME must be a plain file name: '$FILE_NAME'" ;;
  esac
else
  FILE_NAME="nginx-ui-agent-linux-$ARCH"
  if [ -n "$VARIANT" ]; then
    FILE_NAME="$FILE_NAME-$VARIANT"
  fi
fi

COMMIT="$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || true)"
if [ -z "$COMMIT" ]; then
  COMMIT="unknown"
fi
BUILT_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

# M2's agent-upgrade workflow may add optional build metadata variables next to
# agentVersionValue. Inject them only when version.go declares them, so this
# script keeps working before and after that change.
LDFLAGS=(-s -w "-X" "main.agentVersionValue=$VERSION")
if grep -q 'agentBuildCommit' "$VERSION_FILE" 2>/dev/null; then
  LDFLAGS+=("-X" "main.agentBuildCommit=$COMMIT")
fi
if grep -q 'agentBuildTime' "$VERSION_FILE" 2>/dev/null; then
  LDFLAGS+=("-X" "main.agentBuildTime=$BUILT_AT")
fi

TMP_OUT="$OUT_DIR/.$FILE_NAME.tmp-$$"
cleanup() {
  rm -f "$TMP_OUT"
}
trap cleanup EXIT

echo "==> building agent release $VERSION for linux/$ARCH${VARIANT:+ ($VARIANT)}"
echo "    toolchain: $GO_BIN"
echo "    output:    $OUT_DIR/$FILE_NAME"

GO_ENV=(GOTOOLCHAIN=local GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH")
if [ -n "$VARIANT" ]; then
  GO_ENV+=(GOARM="$GOARM")
fi

(
  cd "$REPO_ROOT"
  env "${GO_ENV[@]}" "$GO_BIN" build \
    -trimpath \
    -buildvcs=false \
    -ldflags "${LDFLAGS[*]}" \
    -o "$TMP_OUT" \
    ./cmd/agent
)

if [ ! -f "$TMP_OUT" ]; then
  die "build finished without producing $TMP_OUT"
fi
chmod 0755 "$TMP_OUT"
mv -f "$TMP_OUT" "$OUT_DIR/$FILE_NAME"

BYTES="$(wc -c < "$OUT_DIR/$FILE_NAME" | tr -d '[:space:]')"
SHA256="$(sha256sum "$OUT_DIR/$FILE_NAME" | awk '{print $1}')"

# Let the Python tool re-check the artifact against disk and merge the entry.
python3 "$MANIFEST_TOOL" \
  --dir "$OUT_DIR" \
  --version "$VERSION" \
  --channel "$CHANNEL" \
  --os linux \
  --arch "$ARCH" \
  --variant "$VARIANT" \
  --file "$FILE_NAME" \
  --size "$BYTES" \
  --sha256 "$SHA256" \
  --commit "$COMMIT" \
  --built-at "$BUILT_AT"

HUMAN="$(awk -v bytes="$BYTES" 'BEGIN { printf "%.2f MiB", bytes / 1048576 }')"
printf 'agent release:  %s\n' "$OUT_DIR/$FILE_NAME"
printf 'agent version:  %s\n' "$VERSION"
printf 'target:         linux/%s%s\n' "$ARCH" "${VARIANT:+/$VARIANT}"
printf 'bytes:          %s (%s)\n' "$BYTES" "$HUMAN"
printf 'sha256:         %s\n' "$SHA256"
printf 'commit:         %s\n' "$COMMIT"
printf 'manifest:       %s\n' "$OUT_DIR/manifest.json"
