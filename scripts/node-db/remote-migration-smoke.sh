#!/usr/bin/env bash
# Remote leg of the node-db migration smoke test.
#
# Copies the metadata-only archive and the static node-db module to the
# integration node, then drives the module over stdin JSON with
# NGINX_UI_NODE_DB_ROOT / NGINX_UI_NODE_KEY / NGINX_UI_NODE_DB_KEY:
#
#   nginx.import -> nginx.verify -> certs.import -> certs.verify
#   nginx.import (idempotent) -> certs.import (idempotent)
#   certs.import (with-secrets archive, material check)
#   db.status (integrity)
#
# It also greps the remote node database for plaintext private-key markers and
# repeats verify-import locally against the same archive.
#
# The existing nginx-ui agent on port 9001 is never touched.
#
# Usage:
#   ./remote-migration-smoke.sh [run] [options]
#
# Options:
#   --remote USER@HOST       ssh target (default root@192.168.2.30)
#   --dir PATH               remote directory (default /opt/nginx-ui-test/migration)
#   --node-key KEY           node key (default 7)
#   --archive FILE           metadata-only archive (default data/exports/node7-local.json)
#   --secrets-archive FILE   with-secrets archive (default data/exports/node7-secrets.json)
#   --binary PATH            static module binary (default dist/nginx-nodedb-module-linux-amd64)
#   --local-data-dir DIR     local import data dir for the final verify-import (default data/import-local)
#   --reset                  remove remote module-data/<node-key> first
#   --keep-secrets           keep the secrets archive locally and remotely
#   --no-build               do not build the module when the binary is missing
#   -h|--help
#
# Environment: REMOTE, REMOTE_DIR, NODE_KEY, ARCHIVE, SECRETS_ARCHIVE, BIN,
# LOCAL_DATA_DIR.
#
# Safety: only <dir>/{bin,etc,archives,module-data} on the remote and
# scripts/node-db/data locally are written. The only recursive remote removal is
# <dir>/module-data/<node-key> under --reset. The module reports failures as
# {"ok":false,...} with exit status 0, so responses are checked for "ok":true.

here="$(cd "$(dirname "$0")" && pwd)"
. "$here/common.sh"

action="run"
remote="${REMOTE:-root@192.168.2.30}"
remote_dir="${REMOTE_DIR:-/opt/nginx-ui-test/migration}"
node_key="${NODE_KEY:-7}"
local_archive="${ARCHIVE:-$DATA_ROOT/exports/node7-local.json}"
secrets_archive="${SECRETS_ARCHIVE:-$DATA_ROOT/exports/node7-secrets.json}"
binary="${BIN:-$DIST_DIR/nginx-nodedb-module-linux-amd64}"
local_data_dir="${LOCAL_DATA_DIR:-$DATA_ROOT/import-local}"
do_reset=0
keep_secrets=0
no_build=0

while [ $# -gt 0 ]; do
  case "$1" in
    run) action="run" ;;
    --remote) [ $# -ge 2 ] || die "missing value for --remote"; shift; remote="$1" ;;
    --dir) [ $# -ge 2 ] || die "missing value for --dir"; shift; remote_dir="$1" ;;
    --node-key) [ $# -ge 2 ] || die "missing value for --node-key"; shift; node_key="$1" ;;
    --archive) [ $# -ge 2 ] || die "missing value for --archive"; shift; local_archive="$1" ;;
    --secrets-archive) [ $# -ge 2 ] || die "missing value for --secrets-archive"; shift; secrets_archive="$1" ;;
    --binary) [ $# -ge 2 ] || die "missing value for --binary"; shift; binary="$1" ;;
    --local-data-dir) [ $# -ge 2 ] || die "missing value for --local-data-dir"; shift; local_data_dir="$1" ;;
    --reset) do_reset=1 ;;
    --keep-secrets) keep_secrets=1 ;;
    --no-build) no_build=1 ;;
    -h|--help) sed -n '2,44p' "$0"; exit 0 ;;
    *) die "unknown argument: $1 (see --help)" ;;
  esac
  shift
done

case "$node_key" in
  ''|*[!A-Za-z0-9._-]*) die "node key must match [A-Za-z0-9._-]: $node_key" ;;
esac
case "$remote_dir" in
  /*) ;;
  *) die "--dir must be an absolute path: $remote_dir" ;;
esac
case "$remote_dir" in
  /|/bin|/etc|/opt|/root|/usr|/var|/srv|/home) die "refusing to use a system directory as the install dir: $remote_dir" ;;
esac
case "$local_archive" in
  "$DATA_ROOT"/*) ;;
  *) die "--archive must live under $DATA_ROOT: $local_archive" ;;
esac
case "$secrets_archive" in
  "$DATA_ROOT"/*) ;;
  *) die "--secrets-archive must live under $DATA_ROOT: $secrets_archive" ;;
esac
[ -f "$local_archive" ] || die "archive not found: $local_archive (run migration-smoke.sh local first)"
[ -f "$secrets_archive" ] || die "secrets archive not found: $secrets_archive (run migration-smoke.sh local first)"

ssh_opts="${SSH_OPTS:--o BatchMode=yes -o ConnectTimeout=10}"
remote_root="$remote_dir/module-data"
remote_db="$remote_root/$node_key/node.db"
remote_archives="$remote_dir/archives"
remote_archive="$remote_archives/$(basename "$local_archive")"
remote_secrets="$remote_archives/$(basename "$secrets_archive")"
runner="$remote_dir/bin/run-migration-module"
local_archive="$(cd "$(dirname "$local_archive")" && pwd)/$(basename "$local_archive")"
secrets_archive="$(cd "$(dirname "$secrets_archive")" && pwd)/$(basename "$secrets_archive")"

require_cmd ssh
require_cmd scp
require_cmd sha256sum
require_cmd python3

if [ "$no_build" != "1" ] && [ ! -x "$binary" ]; then
  log "node-db module binary not found; building it first"
  "$SCRIPT_DIR/build-binaries.sh" --module-only
fi
[ -x "$binary" ] || die "node-db module binary not found: $binary"

ssh $ssh_opts "$remote" true || die "cannot ssh to $remote (check passwordless root access)"
log "remote: $remote"
ssh $ssh_opts "$remote" 'echo "  hostname: $(hostname)"; echo "  arch:     $(uname -m)"; echo "  nginx:    $(command -v nginx || echo not-found)"'

ssh $ssh_opts "$remote" sh -s -- "$remote_dir" <<'EOS'
set -eu
dir="$1"
mkdir -p "$dir/bin" "$dir/etc" "$dir/archives" "$dir/module-data"
chmod 700 "$dir/module-data" "$dir/etc"
EOS

log "copying module binary to $remote:$remote_dir/bin/nginx-nodedb-module"
scp -q "$binary" "$remote:$remote_dir/bin/nginx-nodedb-module.new"
local_sha="$(sha256_file "$binary")"
remote_sha="$(ssh $ssh_opts "$remote" "sha256sum '$remote_dir/bin/nginx-nodedb-module.new' | cut -d' ' -f1")"
[ "$local_sha" = "$remote_sha" ] || die "module checksum mismatch (local $local_sha remote $remote_sha)"
ssh $ssh_opts "$remote" "chmod 755 '$remote_dir/bin/nginx-nodedb-module.new' && mv -f '$remote_dir/bin/nginx-nodedb-module.new' '$remote_dir/bin/nginx-nodedb-module'"
log "module installed (sha256 $remote_sha)"

log "copying archives to $remote:$remote_archives"
scp -q "$local_archive" "$remote:$remote_archives/"
scp -q "$secrets_archive" "$remote:$remote_archives/"
ssh $ssh_opts "$remote" "chmod 600 '$remote_archive' '$remote_secrets'"
archive_sha="$(ssh $ssh_opts "$remote" "sha256sum '$remote_archive' | cut -d' ' -f1")"
secrets_sha="$(ssh $ssh_opts "$remote" "sha256sum '$remote_secrets' | cut -d' ' -f1")"
[ "$archive_sha" = "$(sha256_file "$local_archive")" ] || die "archive checksum mismatch after copy"
[ "$secrets_sha" = "$(sha256_file "$secrets_archive")" ] || die "secrets archive checksum mismatch after copy"

ssh $ssh_opts "$remote" "umask 077; cat > '$runner'" <<EOS
#!/bin/sh
# Generated by scripts/node-db/remote-migration-smoke.sh. One-shot node-db
# module runner for the migration checks.
set -eu
DIR="$remote_dir"
export NGINX_UI_NODE_DB_ROOT="\$DIR/module-data"
export NGINX_UI_NODE_KEY="$node_key"
export NGINX_UI_NODE_DB_KEY="\$(cat "\$DIR/etc/node-db-sealer")"
exec "\$DIR/bin/nginx-nodedb-module" "\$@"
EOS
ssh $ssh_opts "$remote" sh -s -- "$remote_dir" "$node_key" <<'EOS'
set -eu
dir="$1"
key="$2"
chmod 700 "$dir/bin/run-migration-module"
if [ ! -f "$dir/etc/node-db-sealer" ]; then
  head -c 32 /dev/urandom | base64 > "$dir/etc/node-db-sealer"
  chmod 600 "$dir/etc/node-db-sealer"
fi
printf '%s
' "$key" > "$dir/etc/node-key"
chmod 600 "$dir/etc/node-key"
EOS

if [ "$do_reset" = "1" ]; then
  log "resetting remote node database directory $remote_root/$node_key"
  ssh $ssh_opts "$remote" sh -s -- "$remote_root" "$node_key" <<'EOS'
set -eu
root="$1"
key="$2"
rm -rf "$root/$key"
EOS
fi

mkdir -p "$DATA_ROOT/exports"
reports="$DATA_ROOT/exports"

run_action() {
  local label="$1" payload="$2" report="$3" rc=0
  log "node action: $label"
  if printf '%s
' "$payload" | ssh $ssh_opts "$remote" "$runner" > "$report" 2>&1; then
    rc=0
  else
    rc=$?
  fi
  cat "$report"
  if [ "$rc" -ne 0 ]; then
    echo "  [FAIL] transport exit=$rc"
    return "$rc"
  fi
  if ! grep -q '"ok":true' "$report"; then
    echo '  [FAIL] response is not ok'
    return 1
  fi
  echo "  [OK]"
  return 0
}

payload_nginx_import="$(printf '{"action":"nginx.import","params":{"archive_path":"%s"}}' "$remote_archive")"
payload_nginx_verify="$(printf '{"action":"nginx.verify","params":{"archive_path":"%s"}}' "$remote_archive")"
payload_certs_import="$(printf '{"action":"certs.import","params":{"archive_path":"%s"}}' "$remote_archive")"
payload_certs_verify="$(printf '{"action":"certs.verify","params":{"archive_path":"%s"}}' "$remote_archive")"
payload_secrets_import="$(printf '{"action":"certs.import","params":{"archive_path":"%s"}}' "$remote_secrets")"

run_action "nginx.import" "$payload_nginx_import" "$reports/remote-nginx-import-1.json" || die "nginx.import failed"
run_action "nginx.verify" "$payload_nginx_verify" "$reports/remote-nginx-verify.json" || die "nginx.verify failed"
run_action "certs.import" "$payload_certs_import" "$reports/remote-certs-import-1.json" || die "certs.import failed"
run_action "certs.verify" "$payload_certs_verify" "$reports/remote-certs-verify.json" || die "certs.verify failed"
run_action "nginx.import second run (idempotent)" "$payload_nginx_import" "$reports/remote-nginx-import-2.json" || die "second nginx.import failed"
run_action "certs.import second run (idempotent)" "$payload_certs_import" "$reports/remote-certs-import-2.json" || die "second certs.import failed"
run_action "certs.import with-secrets archive" "$payload_secrets_import" "$reports/remote-certs-import-secrets.json" || die "secrets certs.import failed"
run_action "db.status" '{"action":"db.status","params":{}}' "$reports/remote-db-status.json" || die "db.status failed"

if ! grep -q '"integrity":"ok"' "$reports/remote-db-status.json"; then
  die "remote node database integrity check failed"
fi

echo
echo '=== report highlights ==='
python3 - "$reports" <<'PY'
import json
import os
import sys

reports = sys.argv[1]
for name in ("remote-nginx-import-1.json", "remote-nginx-import-2.json", "remote-certs-import-1.json", "remote-certs-import-2.json", "remote-certs-import-secrets.json"):
    path = os.path.join(reports, name)
    report = json.load(open(path))
    shards = {shard: (entry["created"], entry["updated"], entry["skipped"], entry["errors"]) for shard, entry in report.get("shards", {}).items()}
    material = report.get("material", {})
    print("  %s: ok=%s shards=%s material(included=%s imported=%s skipped=%s)" % (
        name, report.get("ok"), shards, material.get("included"), material.get("imported"), material.get("skipped")))
for name in ("remote-nginx-verify.json", "remote-certs-verify.json"):
    report = json.load(open(os.path.join(reports, name)))
    tables = {table: (entry["expected"], entry["actual"], entry["ok"]) for table, entry in report.get("tables", {}).items()}
    print("  %s: ok=%s tables=%s files_checked=%s files_failed=%s" % (name, report.get("ok"), tables, report.get("files_checked"), report.get("files_failed")))
PY

echo
echo '=== plaintext private-key marker check in remote node database ==='
ssh $ssh_opts "$remote" sh -s -- "$remote_db" <<'EOS'
set -u
db="$1"
private_key=$(grep -a -c "PRIVATE KEY" "$db" 2>/dev/null || true)
begin_marker=$(grep -a -c "BEGIN" "$db" 2>/dev/null || true)
cert_metadata=$(grep -a -c "node7.example.test" "$db" 2>/dev/null || true)
echo "  PRIVATE KEY occurrences: $private_key"
echo "  BEGIN occurrences:       $begin_marker"
echo "  cert metadata occurrences: $cert_metadata"
if [ "$private_key" != "0" ] || [ "$begin_marker" != "0" ]; then
  echo "  [FAIL] plaintext private-key material found in the node database"
  exit 1
fi
if [ "$cert_metadata" = "0" ]; then
  echo "  [FAIL] certificate metadata is missing from the node database"
  exit 1
fi
echo "  [OK] no plaintext private-key material; certificate metadata present"
EOS

echo
echo '=== local verify-import against the same archive ==='
controller_bin="$DIST_DIR/nginx-ui-linux-amd64"
if [ -x "$controller_bin" ] && [ -f "$local_data_dir/node-db/$node_key/node.db" ]; then
  if "$controller_bin" node-db verify-import --in "$local_archive" --data-dir "$local_data_dir" --node-key "$node_key" --json > "$reports/local-verify-after-remote.json"; then
    python3 - "$reports/local-verify-after-remote.json" <<'PY'
import json
import sys
report = json.load(open(sys.argv[1]))
print("  ok=%s files_checked=%s files_failed=%s" % (report["ok"], report["files_checked"], report["files_failed"]))
if not report["ok"]:
    raise SystemExit("local verify-import after remote failed")
PY
  else
    die "local verify-import after remote failed"
  fi
else
  warn "local node database not found at $local_data_dir (skipping the local verify-import)"
fi

if [ "$keep_secrets" = "1" ]; then
  log "keeping the secrets archive locally and remotely (--keep-secrets)"
else
  log "removing the secrets archive copies"
  ssh $ssh_opts "$remote" "rm -f '$remote_secrets'"
  rm -f "$secrets_archive"
fi

remote_mode_size="$(ssh $ssh_opts "$remote" "stat -c '%a %s' '$remote_db'")"
remote_db_sha="$(ssh $ssh_opts "$remote" "sha256sum '$remote_db' | cut -d' ' -f1")"
remote_module_sha="$(ssh $ssh_opts "$remote" "sha256sum '$remote_dir/bin/nginx-nodedb-module' | cut -d' ' -f1")"

echo
echo '[remote migration evidence]'
echo "  remote:            $remote"
echo "  remote dir:        $remote_dir"
echo "  module binary:     $remote_dir/bin/nginx-nodedb-module (sha256 $remote_module_sha)"
echo "  module local sha:  $(sha256_file "$binary")"
echo "  archive:           $remote_archive (sha256 $archive_sha)"
echo "  node data root:    $remote_root"
echo "  node key:          $node_key"
echo "  node database:     $remote_db (mode/size $remote_mode_size, sha256 $remote_db_sha)"
echo "  reports:           $reports/remote-*.json"
echo
echo "  remote files:"
ssh $ssh_opts "$remote" "ls -la '$remote_root/$node_key'; ls -la '$remote_archives'; ls -la '$remote_dir/bin' '$remote_dir/etc'"
echo
echo "  existing agent on port 9001 left untouched:"
ssh $ssh_opts "$remote" 'netstat -lntp 2>/dev/null | grep ":9001 " || echo "    port 9001 not listening"; ps w 2>/dev/null | grep -F "nginx-nodedb-module" | grep -v grep || echo "    no node-db module process remains"'
echo
echo "  cleanup: remove the dedicated migration directory when done:"
echo "           ssh $remote 'rm -rf $remote_root/$node_key $remote_archives/node7-local.json'"
echo "           remove local data/exports and data/import-local when done."
