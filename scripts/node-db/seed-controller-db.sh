#!/usr/bin/env bash
# Seed the controller SQLite database with the legacy rows used by the node-db
# migration integration checks.
#
# The controller container is started once so database.db is migrated and
# app.ini is generated, then stopped again before the database is edited. The
# seed is idempotent: the seeded legacy rows are replaced on every run.
#
# Rows:
#   namespace 1: "node-db-test", sync node ids [7]
#   site 1:      conf.d/synced-node7.conf, sync node ids [7], namespace 1
#   site 2:      conf.d/local-only.conf, no sync node ids, namespace 1
#   access list 1: "Seed ACL" with two allow rules
#   upstream config 1: 192.0.2.10:19091, enabled
#   certificate 1: metadata only (resource NULL), sync node ids [7]
#
# Usage:
#   ./seed-controller-db.sh [--data-dir DIR] [--no-start]
#
# Options:
#   --data-dir DIR  controller data directory (default scripts/node-db/data/controller)
#   --no-start      do not start/stop the controller container; the database and
#                   app.ini must already exist
#   -h|--help
#
# Safety: the data directory must live under scripts/node-db/data; only that
# directory is written. No generated key or certificate file is touched.

here="$(cd "$(dirname "$0")" && pwd)"
. "$here/common.sh"

data_dir="$DATA_ROOT/controller"
do_start=1

while [ $# -gt 0 ]; do
  case "$1" in
    --data-dir) [ $# -ge 2 ] || die "missing value for --data-dir"; shift; data_dir="$1" ;;
    --no-start) do_start=0 ;;
    -h|--help) sed -n '2,25p' "$0"; exit 0 ;;
    *) die "unknown argument: $1 (see --help)" ;;
  esac
  shift
done

case "$data_dir" in
  "$DATA_ROOT"/*) ;;
  *) die "the controller data directory must live under $DATA_ROOT: $data_dir" ;;
esac

require_cmd python3

if [ "$do_start" = "1" ]; then
  log "starting the controller container so the database and app.ini exist"
  "$SCRIPT_DIR/controller-docker.sh" up --data-dir "$data_dir"
  log "stopping the controller container before editing the database"
  "$SCRIPT_DIR/controller-docker.sh" stop
else
  log "skipping the controller container start (--no-start)"
fi

database="$data_dir/database.db"
config="$data_dir/app.ini"
[ -f "$database" ] || die "controller database not found: $database (run without --no-start first)"
[ -f "$config" ] || die "controller app.ini not found: $config (run without --no-start first)"

log "seeding $database"
python3 - "$database" <<'PY'
import sqlite3
import sys

path = sys.argv[1]
ts = "2026-11-11T00:00:00Z"
db = sqlite3.connect(path)
db.execute("PRAGMA foreign_keys=OFF")
with db:
    db.execute("DELETE FROM certs")
    db.execute("DELETE FROM sites")
    db.execute("DELETE FROM access_lists")
    db.execute("DELETE FROM upstream_configs")
    db.execute("DELETE FROM namespaces")
    db.execute(
        "INSERT INTO namespaces (id, created_at, updated_at, name, sync_node_ids) VALUES (1, ?, ?, ?, ?)",
        (ts, ts, "node-db-test", "[7]"),
    )
    db.execute(
        "INSERT INTO sites (id, created_at, updated_at, path, description, advanced, namespace_id, sync_node_ids, remote_enabled, managed_by) "
        "VALUES (1, ?, ?, ?, ?, 0, 1, ?, 1, '')",
        (ts, ts, "conf.d/synced-node7.conf", "Synced to node 7", "[7]"),
    )
    db.execute(
        "INSERT INTO sites (id, created_at, updated_at, path, description, advanced, namespace_id, sync_node_ids, remote_enabled, managed_by) "
        "VALUES (2, ?, ?, ?, ?, 0, 1, ?, 1, '')",
        (ts, ts, "conf.d/local-only.conf", "Local-only site", "[]"),
    )
    db.execute(
        "INSERT INTO access_lists (id, created_at, updated_at, name, slug, rules, fallback) VALUES (1, ?, ?, ?, ?, ?, 'deny')",
        (ts, ts, "Seed ACL", "seed-acl", '[{"type":"allow","value":"10.0.0.0/8","note":"seed rule"},{"type":"allow","value":"192.0.2.0/24"}]'),
    )
    db.execute(
        "INSERT INTO upstream_configs (id, created_at, updated_at, socket, enabled) VALUES (1, ?, ?, ?, 1)",
        (ts, ts, "192.0.2.10:19091"),
    )
    db.execute(
        "INSERT INTO certs (id, created_at, updated_at, name, domains, filename, ssl_certificate_path, ssl_certificate_key_path, "
        "fingerprint, auto_cert, challenge_method, profile, key_type, log, resource, sync_node_ids, issue_node_id, status, last_error, version) "
        "VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, 0, 'http-01', 'default', 'EC256', '', NULL, ?, 0, 'ready', '', 1)",
        (
            ts,
            ts,
            "seed-node7-cert",
            '["node7.example.test"]',
            "synced-node7.conf",
            "/opt/nginx-ui-test/certs/node7.example.test.crt",
            "/opt/nginx-ui-test/certs/node7.example.test.priv",
            "sha256:seed-fingerprint",
            "[7]",
        ),
    )

for table in ("namespaces", "sites", "access_lists", "upstream_configs", "certs"):
    count = db.execute("SELECT COUNT(*) FROM %s" % table).fetchone()[0]
    print("  %-18s %d row(s)" % (table, count))

print("  sites:")
for row in db.execute("SELECT id, path, sync_node_ids FROM sites ORDER BY id"):
    print("    id=%s path=%s sync_node_ids=%s" % row)
print("  certificates:")
for row in db.execute("SELECT id, name, sync_node_ids, resource IS NULL FROM certs ORDER BY id"):
    print("    id=%s name=%s sync_node_ids=%s resource_is_null=%s" % row)
db.close()
PY

log "controller database seeded"
echo "  database: $database"
echo "  size:     $(file_size "$database") bytes"
echo "  sha256:   $(sha256_file "$database")"
echo "  config:   $config"
echo
echo "next: ./migration-smoke.sh local"
