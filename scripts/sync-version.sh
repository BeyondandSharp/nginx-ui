#!/bin/sh
# Copy the version from its single source into the files that have to carry it
# but are not the place to set it.
#
#   VERSION                       the version number, and the only place to set it
#   app/package.json              "version" (vite-plugin-build-id copies it into
#                                 app/src/version.json on every build)
#   charts/nginx-ui/Chart.yaml    version + appVersion
#
# Usage: scripts/sync-version.sh [--check]
#   --check   report whether the derived files are up to date and exit 1 when
#             they are not, without writing anything
set -eu

cd "$(dirname "$0")/.."

source_file="VERSION"
package_file="app/package.json"
chart="charts/nginx-ui/Chart.yaml"

if [ ! -f "$source_file" ]; then
  echo "[ERROR] missing $source_file" >&2
  exit 1
fi
# The file holds nothing but the version number; tolerate a trailing newline,
# surrounding blanks and a leading "v".
version="$(head -n 1 "$source_file" | tr -d '[:space:]' | sed 's/^v//')"
if [ -z "$version" ]; then
  echo "[ERROR] $source_file is empty" >&2
  exit 1
fi

check=0
case "${1:-}" in
  --check) check=1 ;;
  "") ;;
  *) echo "usage: $0 [--check]" >&2; exit 2 ;;
esac

for required in "$package_file" "$chart"; do
  if [ ! -f "$required" ]; then
    echo "[ERROR] missing $required" >&2
    exit 1
  fi
done

# The first "version" field of app/package.json is the package's own version.
package_version="$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$package_file" | head -n 1)"
chart_version="$(sed -n 's/^version:[[:space:]]*//p' "$chart" | head -n 1 | tr -d "\"'")"
chart_appversion="$(sed -n 's/^appVersion:[[:space:]]*//p' "$chart" | head -n 1 | tr -d "\"'")"

package_ok=0
chart_ok=0
[ "$package_version" = "$version" ] && package_ok=1
[ "$chart_version" = "$version" ] && [ "$chart_appversion" = "$version" ] && chart_ok=1

if [ "$package_ok" -eq 1 ] && [ "$chart_ok" -eq 1 ]; then
  echo "[OK] $package_file and $chart are at $version"
  exit 0
fi

if [ "$check" -eq 1 ]; then
  [ "$package_ok" -eq 1 ] || echo "[ERROR] $package_file has version=${package_version:-<none>}, expected $version" >&2
  [ "$chart_ok" -eq 1 ] || echo "[ERROR] $chart has version=$chart_version appVersion=$chart_appversion, expected $version" >&2
  echo "        run scripts/sync-version.sh" >&2
  exit 1
fi

# Write through temporary files so the script works with every sed flavour.
if [ "$package_ok" -ne 1 ]; then
  tmp_file="$package_file.tmp.$$"
  if [ -n "$package_version" ]; then
    sed "s/\"version\"[[:space:]]*:[[:space:]]*\"[^\"]*\"/\"version\": \"$version\"/" "$package_file" > "$tmp_file"
  else
    # No version field yet: add one right after the package name.
    sed "/^[[:space:]]*\"name\"[[:space:]]*:/a\\  \"version\": \"$version\"," "$package_file" > "$tmp_file"
  fi
  mv "$tmp_file" "$package_file"
  package_version="$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$package_file" | head -n 1)"
  if [ "$package_version" != "$version" ]; then
    echo "[ERROR] could not set the version in $package_file" >&2
    exit 1
  fi
  echo "[OK] $package_file set to $version"
fi

if [ "$chart_ok" -ne 1 ]; then
  tmp_file="$chart.tmp.$$"
  sed -e "s/^version:.*/version: $version/" -e "s/^appVersion:.*/appVersion: \"$version\"/" "$chart" > "$tmp_file"
  mv "$tmp_file" "$chart"
  echo "[OK] $chart set to $version"
fi
