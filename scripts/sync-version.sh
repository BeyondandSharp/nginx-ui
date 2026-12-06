#!/bin/sh
# Copy the version from its single source into the files that have to carry it
# but are not the place to set it.
#
#   app/src/version.json          the version (the only place to set it)
#   charts/nginx-ui/Chart.yaml    version + appVersion (derived)
#
# Usage: scripts/sync-version.sh [--check]
#   --check   report whether the derived files are up to date and exit 1 when
#             they are not, without writing anything
set -eu

cd "$(dirname "$0")/.."

source_file="app/src/version.json"
chart="charts/nginx-ui/Chart.yaml"

version="$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$source_file" | head -n 1)"
if [ -z "$version" ]; then
  echo "[ERROR] no version found in $source_file" >&2
  exit 1
fi

check=0
case "${1:-}" in
  --check) check=1 ;;
  "") ;;
  *) echo "usage: $0 [--check]" >&2; exit 2 ;;
esac

if [ ! -f "$chart" ]; then
  echo "[ERROR] missing $chart" >&2
  exit 1
fi

chart_version="$(sed -n 's/^version:[[:space:]]*//p' "$chart" | head -n 1 | tr -d "\"'")"
chart_appversion="$(sed -n 's/^appVersion:[[:space:]]*//p' "$chart" | head -n 1 | tr -d "\"'")"

if [ "$chart_version" = "$version" ] && [ "$chart_appversion" = "$version" ]; then
  echo "[OK] $chart is at $version"
  exit 0
fi

if [ "$check" -eq 1 ]; then
  echo "[ERROR] $chart has version=$chart_version appVersion=$chart_appversion, expected $version; run scripts/sync-version.sh" >&2
  exit 1
fi

# Write through a temporary file so the script works with every sed flavour.
tmp_file="$chart.tmp.$$"
sed -e "s/^version:.*/version: $version/" -e "s/^appVersion:.*/appVersion: \"$version\"/" "$chart" > "$tmp_file"
mv "$tmp_file" "$chart"
echo "[OK] $chart set to $version"
