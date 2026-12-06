#!/bin/sh
# Release preflight hook for nginx-ui.
#
# Runs from the reusable release Action (BeyondandSharp/action-template) before
# any Release is created, on the tree of the tag being released. The workflow
# has already checked out that tag; this script is the target repository's own
# "is this tag releasable?" check. Exit 0 = publish, non-zero = refuse
# (a repository variable RELEASE_PRECHECK_OVERRIDE=pass can bypass it).
#
# nginx-ui keeps the version in three places (app/package.json,
# charts/nginx-ui/Chart.yaml and app/src/version.json); they must all agree
# with the tag, otherwise the Release and the published images would advertise
# different versions.
set -eu

cd "${GITHUB_WORKSPACE:-$(pwd)}"

version="${RELEASE_VERSION:-}"
tag="${RELEASE_TAG:-}"
expected_sha="${RELEASE_SHA:-}"

errors=0
ok()   { echo "[OK] $*"; }
err()  { echo "[ERROR] $*"; errors=$((errors + 1)); }
warn() { echo "[WARN] $*"; }

# This hook is executed by the release Action; running it by hand without the
# Action-provided environment cannot decide anything useful.
if [ -z "$version" ] || [ -z "$tag" ]; then
  echo "[ERROR] RELEASE_TAG / RELEASE_VERSION are not set: this hook must run from the release Action" >&2
  exit 1
fi

echo "[preflight] tag=$tag version=$version prerelease=${RELEASE_PRERELEASE:-false}"

# 1. The tag is the single source of truth for the release name. Reject a
#    tag/version mismatch instead of publishing a Release under a surprising
#    name.
case "$tag" in
  "v$version"|"$version") ok "tag and version agree: $tag <-> $version" ;;
  *) err "tag '$tag' does not match version '$version' (expected v$version or $version)" ;;
esac

# 2. The workspace must be exactly the tagged commit (the generic Action checks
#    this too; the check is repeated here so the hook is meaningful standalone).
if [ -n "$expected_sha" ]; then
  head_sha=$(git rev-parse HEAD 2>/dev/null || true)
  if [ "$head_sha" = "$expected_sha" ]; then
    ok "HEAD = $expected_sha (the tagged commit)"
  else
    err "HEAD (${head_sha:-<unknown>}) is not the commit tag $tag points to ($expected_sha)"
  fi
else
  warn "RELEASE_SHA is not set; skipping HEAD check"
fi

# 3. Every version file in the tagged tree must advertise the release version.
#    Values are extracted with sed so the hook needs no node/jq at runtime.

# app/package.json — the first "version" field of the root object.
if [ -f app/package.json ]; then
  actual=$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' app/package.json | head -n 1)
  if [ "$actual" = "$version" ]; then
    ok "app/package.json version = $actual"
  else
    err "app/package.json version is '${actual:-<not found>}', expected '$version'"
  fi
else
  err "missing app/package.json"
fi

# charts/nginx-ui/Chart.yaml — both the chart version and appVersion.
if [ -f charts/nginx-ui/Chart.yaml ]; then
  chart_version=$(sed -n 's/^version:[[:space:]]*//p' charts/nginx-ui/Chart.yaml | head -n 1 | tr -d "\"'")
  if [ "$chart_version" = "$version" ]; then
    ok "charts/nginx-ui/Chart.yaml version = $chart_version"
  else
    err "charts/nginx-ui/Chart.yaml version is '${chart_version:-<not found>}', expected '$version'"
  fi

  chart_appversion=$(sed -n 's/^appVersion:[[:space:]]*//p' charts/nginx-ui/Chart.yaml | head -n 1 | tr -d "\"'")
  if [ "$chart_appversion" = "$version" ]; then
    ok "charts/nginx-ui/Chart.yaml appVersion = $chart_appversion"
  else
    err "charts/nginx-ui/Chart.yaml appVersion is '${chart_appversion:-<not found>}', expected '$version'"
  fi
else
  err "missing charts/nginx-ui/Chart.yaml"
fi

# app/src/version.json — the first "version" field of the root object.
if [ -f app/src/version.json ]; then
  actual=$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' app/src/version.json | head -n 1)
  if [ "$actual" = "$version" ]; then
    ok "app/src/version.json version = $actual"
  else
    err "app/src/version.json version is '${actual:-<not found>}', expected '$version'"
  fi
else
  err "missing app/src/version.json"
fi

# 4. The tagged tree must still contain the inputs the release and image
#    workflows build from; a Release pointing at a tree that cannot produce the
#    images would be advertising something that does not exist.
for path in \
  go.mod go.sum Dockerfile \
  app/package.json app/src/version.json charts/nginx-ui/Chart.yaml \
  cmd/agent/main.go scripts/build-agent-release.sh \
  Dockerfile.alpine Dockerfile.trixie \
  .forgejo/workflows/docker-publish.yml \
  .forgejo/workflows/docker-publish-manual.yml \
  .forgejo/workflows/release.yml \
  .forgejo/workflows/release-manual.yml \
  .forgejo/release/preflight.sh \
  .forgejo/release/prepare.sh
do
  if [ -e "$path" ]; then
    ok "present $path"
  else
    err "missing $path (the tagged tree is not releasable)"
  fi
done

echo
if [ "$errors" -ne 0 ]; then
  echo "[ERROR] preflight failed: $errors check(s) did not pass" >&2
  echo "        To bypass temporarily: repository variable RELEASE_PRECHECK_OVERRIDE=pass (not recommended long-term)" >&2
  exit 1
fi
echo "[OK] preflight passed"
