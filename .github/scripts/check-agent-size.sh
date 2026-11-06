#!/usr/bin/env bash
# Fail when the agent binary exceeds the size budget. The default hard cap is
# 25 MiB; the project target is 20 MiB for a stripped linux/amd64 build.
set -euo pipefail

binary="${1:-}"
if [[ -z "$binary" || ! -f "$binary" ]]; then
  echo "usage: $0 PATH_TO_AGENT_BINARY" >&2
  exit 2
fi

limit="${AGENT_SIZE_LIMIT:-26214400}" # 25 MiB
size="$(stat -c%s "$binary")"

printf 'agent size: %s bytes (limit %s bytes)\n' "$size" "$limit"
if (( size > limit )); then
  echo "agent size guard failed" >&2
  exit 1
fi
echo "agent size guard passed"
