#!/usr/bin/env bash
# Local leg of the node-db migration smoke test.
#
# Exports the legacy controller rows for node key 7 into node-db-export/v1
# archives, proves the manifest and record uids are deterministic, imports one
# archive into a temporary node database twice (idempotency) and runs
# verify-import after each import.
#
# The controller rows come from seed-controller-db.sh. The archive files are
# written under scripts/node-db/data/exports with mode 0600.
#
# Usage:
#   ./migration-smoke.sh [local] [options]
#
# Options:
#   --data-dir DIR          controller data directory (default data/controller)
#   --node-key KEY          target node key (default 7)
#   --out-dir DIR           archive output directory (default data/exports)
#   --import-data-dir DIR   temporary node data directory (default data/import-local)
#   --key-file FILE         sealer key file (default data/keys/node7-sealer, created when absent)
#   --keep                  keep the temporary node database instead of resetting it
#   --no-build              do not build the controller when the binary is missing
#   -h|--help
#
# Environment: DATA_DIR, NODE_KEY, OUT_DIR, IMPORT_DATA_DIR, KEY_FILE.
#
# Safety: every write is below scripts/node-db/data. The only recursive removal
# is the temporary node database directory <import-data-dir>/node-db/<node-key>
# and it is skipped with --keep.

here="$(cd "$(dirname "$0")" && pwd)"
. "$here/common.sh"

data_dir="${DATA_DIR:-$DATA_ROOT/controller}"
node_key="${NODE_KEY:-7}"
out_dir="${OUT_DIR:-$DATA_ROOT/exports}"
import_data_dir="${IMPORT_DATA_DIR:-$DATA_ROOT/import-local}"
key_file="${KEY_FILE:-$DATA_ROOT/keys/node7-sealer}"
keep_db=0
no_build=0

while [ $# -gt 0 ]; do
  case "$1" in
    local) ;;
    --data-dir) [ $# -ge 2 ] || die "missing value for --data-dir"; shift; data_dir="$1" ;;
    --node-key) [ $# -ge 2 ] || die "missing value for --node-key"; shift; node_key="$1" ;;
    --out-dir) [ $# -ge 2 ] || die "missing value for --out-dir"; shift; out_dir="$1" ;;
    --import-data-dir) [ $# -ge 2 ] || die "missing value for --import-data-dir"; shift; import_data_dir="$1" ;;
    --key-file) [ $# -ge 2 ] || die "missing value for --key-file"; shift; key_file="$1" ;;
    --keep) keep_db=1 ;;
    --no-build) no_build=1 ;;
    -h|--help) sed -n '2,33p' "$0"; exit 0 ;;
    *) die "unknown argument: $1 (see --help)" ;;
  esac
  shift
done

case "$node_key" in
  ''|*[!0-9]*) die "node key must be a non-negative decimal integer: $node_key" ;;
esac
case "$data_dir" in "$DATA_ROOT"/*) ;; *) die "--data-dir must live under $DATA_ROOT: $data_dir" ;; esac
case "$out_dir" in "$DATA_ROOT"/*) ;; *) die "--out-dir must live under $DATA_ROOT: $out_dir" ;; esac
case "$import_data_dir" in "$DATA_ROOT"/*) ;; *) die "--import-data-dir must live under $DATA_ROOT: $import_data_dir" ;; esac
case "$key_file" in "$DATA_ROOT"/*) ;; *) die "--key-file must live under $DATA_ROOT: $key_file" ;; esac

config="$data_dir/app.ini"
controller_db="$data_dir/database.db"
[ -f "$config" ] || die "controller app.ini not found: $config (run seed-controller-db.sh first)"
[ -f "$controller_db" ] || die "controller database not found: $controller_db (run seed-controller-db.sh first)"

controller_bin="$DIST_DIR/nginx-ui-linux-amd64"
if [ "$no_build" != "1" ] && [ ! -x "$controller_bin" ]; then
  log "controller binary not found; building it first"
  "$SCRIPT_DIR/build-binaries.sh" --controller-only
fi
[ -x "$controller_bin" ] || die "controller binary not found: $controller_bin"

mkdir -p "$out_dir"
out_dir="$(cd "$out_dir" && pwd)"
mkdir -p "$(dirname "$key_file")"

archive_metadata="$out_dir/node7-metadata.json"
archive_metadata_2="$out_dir/node7-metadata-2.json"
archive_local="$out_dir/node7-local.json"
archive_secrets="$out_dir/node7-secrets.json"

export_archive() {
  local label="$1" archive="$2"
  shift 2
  log "export: $label -> $archive"
  if [ -e "$archive" ]; then
    rm -f "$archive"
  fi
  if "$controller_bin" node-db export --config "$config" --node-key "$node_key" "$@" --out "$archive" --json > "$archive.export.json"; then
    echo "  [OK] exit=0"
  else
    echo "  [FAIL] export $label"
    return 1
  fi
  echo "  size:   $(file_size "$archive") bytes"
  echo "  sha256: $(sha256_file "$archive")"
}

echo
echo '=== exports ==='
export_archive "node $node_key (strict)" "$archive_metadata" || die "strict export failed"
sleep 1
export_archive "node $node_key (strict, second run)" "$archive_metadata_2" || die "second strict export failed"
export_archive "node $node_key (include local)" "$archive_local" --include-local || die "include-local export failed"
export_archive "node $node_key (include local, with secrets)" "$archive_secrets" --include-local --with-secrets || die "with-secrets export failed"

echo
echo '=== deterministic manifest and uids ==='
python3 - "$archive_metadata" "$archive_metadata_2" <<'PY'
import json
import sys

a = json.load(open(sys.argv[1]))
b = json.load(open(sys.argv[2]))
created_a = a["metadata"]["created_at"]
created_b = b["metadata"]["created_at"]
a["metadata"]["created_at"] = "normalized"
b["metadata"]["created_at"] = "normalized"
kinds = ("sites", "streams", "access_lists", "upstream_configs", "certificates")
uids_a = {kind: [record["uid"] for record in a.get(kind) or []] for kind in kinds}
uids_b = {kind: [record["uid"] for record in b.get(kind) or []] for kind in kinds}
print("  created_at: first=%s second=%s (expected to differ)" % (created_a, created_b))
print("  manifest_equal:", a["manifest"] == b["manifest"])
print("  uids_equal:", uids_a == uids_b)
print("  normalized_archive_equal:", json.dumps(a, sort_keys=True) == json.dumps(b, sort_keys=True))
print("  site_uids:", uids_a["sites"])
if a["manifest"] != b["manifest"] or uids_a != uids_b:
    raise SystemExit("deterministic export check failed")
PY

echo
echo '=== archive table counts ==='
python3 - "$archive_metadata" "$archive_local" "$archive_secrets" <<'PY'
import json
import sys

for path in sys.argv[1:]:
    doc = json.load(open(path))
    counts = {table: entry["count"] for table, entry in doc["manifest"]["tables"].items()}
    print("  %s: options=%s counts=%s" % (path.rsplit("/", 1)[-1], doc["metadata"]["options"], counts))
PY

if [ ! -f "$key_file" ]; then
  log "generating sealer key file $key_file"
  python3 - "$key_file" <<'PY'
import os
import sys
with open(sys.argv[1], "wb") as handle:
    handle.write(os.urandom(32))
os.chmod(sys.argv[1], 0o600)
PY
fi

import_db_dir="$import_data_dir/node-db/$node_key"
if [ "$keep_db" = "1" ]; then
  log "keeping the temporary node database under $import_data_dir"
else
  case "$import_db_dir" in
    "$import_data_dir"/node-db/*) ;;
    *) die "refusing to reset outside $import_data_dir/node-db: $import_db_dir" ;;
  esac
  log "resetting temporary node database $import_db_dir"
  rm -rf "$import_db_dir"
fi

run_import() {
  local label="$1" archive="$2" report="$3"
  log "import: $label"
  if "$controller_bin" node-db import --in "$archive" --data-dir "$import_data_dir" --node-key "$node_key" --key-file "$key_file" --json > "$report"; then
    echo "  [OK] exit=0"
  else
    echo "  [FAIL] import $label"
    return 1
  fi
  python3 - "$report" <<'PY'
import json
import sys
report = json.load(open(sys.argv[1]))
print("  ok=%s errors=%s database=%s" % (report["ok"], report["errors"], report["database"]))
for shard, entry in report["shards"].items():
    print("  %s created=%d updated=%d skipped=%d errors=%d" % (shard, entry["created"], entry["updated"], entry["skipped"], entry["errors"]))
material = report["material"]
print("  material included=%s imported=%d skipped=%d reason=%s" % (material["included"], material["imported"], material["skipped"], material.get("reason", "")))
if not report["ok"]:
    raise SystemExit("import report is not ok")
PY
}

run_verify() {
  local label="$1" archive="$2" report="$3"
  log "verify-import: $label"
  if "$controller_bin" node-db verify-import --in "$archive" --data-dir "$import_data_dir" --node-key "$node_key" --json > "$report"; then
    echo "  [OK] exit=0"
  else
    echo "  [FAIL] verify-import $label"
    return 1
  fi
  python3 - "$report" <<'PY'
import json
import sys
report = json.load(open(sys.argv[1]))
tables = {name: (entry["expected"], entry["actual"], entry["ok"]) for name, entry in report["tables"].items()}
print("  ok=%s tables=%s files_checked=%d files_failed=%d" % (report["ok"], tables, report["files_checked"], report["files_failed"]))
for entry in report["files"]:
    print("  file %s %s: %s" % (entry["kind"], entry["path"], entry["status"]))
if not report["ok"]:
    raise SystemExit("verify report is not ok")
PY
}

echo
echo '=== local import into node key 7 ==='
run_import "first import (include local archive)" "$archive_local" "$out_dir/local-import-1.json" || die "first import failed"
run_verify "after first import" "$archive_local" "$out_dir/local-verify-1.json" || die "first verify failed"
run_import "second import (idempotent)" "$archive_local" "$out_dir/local-import-2.json" || die "second import failed"
run_verify "after second import" "$archive_local" "$out_dir/local-verify-2.json" || die "second verify failed"

node_db="$import_data_dir/node-db/$node_key/node.db"
echo
echo '[local migration evidence]'
echo "  controller config: $config"
echo "  controller db:     $controller_db ($(file_size "$controller_db") bytes, sha256 $(sha256_file "$controller_db"))"
echo "  node binary:       $controller_bin ($(file_size "$controller_bin") bytes, sha256 $(sha256_file "$controller_bin"))"
echo "  node data dir:     $import_data_dir"
echo "  node database:     $node_db"
if [ -f "$node_db" ]; then
  echo "  node db mode/size: $(stat -c '%a %s bytes' "$node_db")"
  echo "  node db sha256:    $(sha256_file "$node_db")"
fi
echo "  archives:"
for archive in "$archive_metadata" "$archive_metadata_2" "$archive_local" "$archive_secrets"; do
  echo "    $(basename "$archive"): $(file_size "$archive") bytes, sha256 $(sha256_file "$archive"), mode $(stat -c '%a' "$archive")"
done
echo "  reports: $out_dir/local-import-1.json $out_dir/local-verify-1.json $out_dir/local-import-2.json $out_dir/local-verify-2.json"
echo
echo "  next: ./remote-migration-smoke.sh run   # uses $archive_local and $archive_secrets"
echo "  cleanup: remove $out_dir, $import_data_dir and the generated key file when done."
