#!/bin/sh
# Release preflight hook for nginx-ui.
#
# Runs from the reusable release Action (BeyondandSharp/action-template) before
# any Release is created, on the tree of the tag being released. The workflow
# has already checked out that tag; this script is the target repository's own
# "is this tag releasable?" check. Exit 0 = publish, non-zero = refuse
# (a repository variable RELEASE_PRECHECK_OVERRIDE=pass can bypass it).
#
# The release version comes from the tag: the Action derives RELEASE_VERSION
# from it, and prepare.sh writes that version into the tree before building,
# so the Release, the assets and the published images all advertise it. The
# VERSION file is the tree's development default and may lag behind (a tree
# that says 4.0.0 can be released as 0.1.0); scripts/sync-version.sh copies
# whichever version is in effect into app/src/version.json and the Helm chart.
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

# 3. The tree must carry a VERSION file: it is the development default, and
#    prepare.sh overwrites it with the tag's version for the build. A tree
#    whose VERSION differs from the tag is releasable, it just lags behind.
if [ -f VERSION ]; then
  actual=$(head -n 1 VERSION | tr -d '[:space:]' | sed 's/^v//')
  if [ -n "$actual" ] && [ "$actual" = "$version" ]; then
    ok "VERSION = $actual"
  else
    warn "VERSION is '${actual:-<empty>}'; the release is built as '$version' from the tag"
  fi
else
  err "missing VERSION"
fi

# 4. The tagged tree must still contain the inputs the release and image
#    workflows build from; a Release pointing at a tree that cannot produce the
#    images would be advertising something that does not exist.
for path in \
  go.mod go.sum Dockerfile VERSION \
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
