#!/usr/bin/env bash
# Node database lifecycle smoke test against the real "nginx-ui node-db" CLI.
#
# Sequence: init (or migrate when the database already exists) -> migrate ->
# status -> backup -> verify (backup and live database) -> restore -> status.
#
# The CLI runs either from the locally built linux/amd64 controller binary or,
# with --container NAME, inside the running controller container through
# "docker exec". The data directory is the same bind-mounted directory in both
# cases, so the production layout <data>/node-db/<node-key>/node.db is
# exercised end to end.
#
# Usage:
#   ./node-db-smoke.sh [options]
#
# Options:
#   --container NAME           run the CLI with "docker exec NAME" instead of locally
#   --container-data-dir DIR   data directory path inside the container (default /data)
#   --data-dir DIR             host data directory (default: data/node-db-smoke; with
#                              --container: data/controller, the controller mount source)
#   --node-key KEY             node key (default 0, the local full core)
#   --key-file FILE            optional sealer key file with mode 0600; in container
#                              mode the file must live inside the data directory
#   --backup-dir DIR           backup directory (default <data-dir>/node-db-backups)
#   --reset                    remove <data-dir>/node-db/<node-key> first for a fresh init
#   --allow-live-journal       pass --allow-live-journal to restore
#   --no-build                 do not build the controller when the binary is missing
#   -h|--help
#
# Environment: CONTAINER, DATA_DIR, NODE_KEY, KEY_FILE, BACKUP_DIR.
#
# Safety: the only recursive deletion is <data-dir>/node-db/<node-key> under
# --reset, and the node key is restricted to [A-Za-z0-9._-] here. Every step
# must exit 0 and return a JSON response with "ok": true; otherwise the script
# exits non-zero. The data directory and backups are kept for inspection.

here="$(cd "$(dirname "$0")" && pwd)"
. "$here/common.sh"

container="${CONTAINER:-}"
container_data_dir="/data"
data_dir=""
data_dir_given=0
node_key="${NODE_KEY:-0}"
key_file="${KEY_FILE:-}"
backup_dir=""
do_reset=0
allow_live_journal=0
no_build=0

while [ $# -gt 0 ]; do
  case "$1" in
    --container) [ $# -ge 2 ] || die "missing value for --container"; shift; container="$1" ;;
    --container-data-dir) [ $# -ge 2 ] || die "missing value for --container-data-dir"; shift; container_data_dir="$1" ;;
    --data-dir) [ $# -ge 2 ] || die "missing value for --data-dir"; shift; data_dir="$1"; data_dir_given=1 ;;
    --node-key) [ $# -ge 2 ] || die "missing value for --node-key"; shift; node_key="$1" ;;
    --key-file) [ $# -ge 2 ] || die "missing value for --key-file"; shift; key_file="$1" ;;
    --backup-dir) [ $# -ge 2 ] || die "missing value for --backup-dir"; shift; backup_dir="$1" ;;
    --reset) do_reset=1 ;;
    --allow-live-journal) allow_live_journal=1 ;;
    --no-build) no_build=1 ;;
    -h|--help) sed -n '2,34p' "$0"; exit 0 ;;
    *) die "unknown argument: $1 (see --help)" ;;
  esac
  shift
done

case "$node_key" in
  ''|*[!A-Za-z0-9._-]*) die "node key must match [A-Za-z0-9._-] for this smoke script: $node_key" ;;
esac

if [ "$data_dir_given" = "0" ]; then
  if [ -n "$container" ]; then
    data_dir="$DATA_ROOT/controller"
  else
    data_dir="$DATA_ROOT/node-db-smoke"
  fi
fi
if [ -z "$backup_dir" ]; then
  backup_dir="$data_dir/node-db-backups"
fi
mkdir -p "$data_dir"
data_dir="$(cd "$data_dir" && pwd)"
mkdir -p "$backup_dir"
backup_dir="$(cd "$backup_dir" && pwd)"
db_path="$data_dir/node-db/$node_key/node.db"

key_args=()
cli_key_file=""
if [ -n "$key_file" ]; then
  [ -f "$key_file" ] || die "key file not found: $key_file"
  if [ -n "$container" ]; then
    abs_key="$(cd "$(dirname "$key_file")" && pwd)/$(basename "$key_file")"
    case "$abs_key" in
      "$data_dir"/*) key_rel="${abs_key#"$data_dir"}" ;;
      *) die "in container mode --key-file must live inside --data-dir: $key_file" ;;
    esac
    cli_key_file="$container_data_dir$key_rel"
  else
    cli_key_file="$key_file"
  fi
  key_args=(--key-file "$cli_key_file")
fi

if [ -n "$container" ]; then
  case "$backup_dir" in
    "$data_dir"/*) backup_rel="${backup_dir#"$data_dir"}" ;;
    *) die "in container mode --backup-dir must live inside --data-dir" ;;
  esac
  cli_data_dir="$container_data_dir"
  cli_backup_dir="$container_data_dir$backup_rel"
  require_cmd docker
  docker container inspect "$container" >/dev/null 2>&1 || die "container $container is not present; run controller-docker.sh up first"
  docker exec "$container" test -x /usr/local/bin/nginx-ui || die "container $container has no /usr/local/bin/nginx-ui"
  controller_bin=""
  mode_label="container $container"
else
  cli_data_dir="$data_dir"
  cli_backup_dir="$backup_dir"
  controller_bin="$DIST_DIR/nginx-ui-linux-amd64"
  if [ "$no_build" != "1" ] && [ ! -x "$controller_bin" ]; then
    log "controller binary not found; building it first"
    "$SCRIPT_DIR/build-binaries.sh" --controller-only
  fi
  [ -x "$controller_bin" ] || die "controller binary not found: $controller_bin (run build-binaries.sh or pass --container)"
  mode_label="local binary $controller_bin"
fi

run_cli() {
  if [ -n "$container" ]; then
    docker exec "$container" /usr/local/bin/nginx-ui node-db "$@"
  else
    "$controller_bin" node-db "$@"
  fi
}

last_out=""
run_step() {
  local label="$1" rc=0
  shift
  log "step: $label"
  if last_out="$("$@" 2>&1)"; then
    rc=0
  else
    rc=$?
  fi
  printf '%s
' "$last_out"
  if [ "$rc" -ne 0 ]; then
    echo "  [FAIL] exit=$rc"
    return "$rc"
  fi
  case "$last_out" in
    *'"ok": true'*) ;;
    *) echo '  [FAIL] response has no "ok": true'; return 1 ;;
  esac
  echo "  [OK] exit=0"
  return 0
}

if [ "$do_reset" = "1" ]; then
  case "$db_path" in
    "$data_dir"/node-db/*) ;;
    *) die "refusing to reset outside $data_dir/node-db: $db_path" ;;
  esac
  log "resetting node database directory $data_dir/node-db/$node_key"
  rm -rf "$data_dir/node-db/$node_key"
fi

if [ -f "$db_path" ]; then
  log "database already exists at $db_path; running migrate instead of init (use --reset for a fresh init)"
else
  run_step "init (create database and apply migrations)" run_cli init --data-dir "$cli_data_dir" --node-key "$node_key" "${key_args[@]}" --json || die "node-db init failed"
fi

run_step "migrate (idempotent)" run_cli migrate --data-dir "$cli_data_dir" --node-key "$node_key" "${key_args[@]}" --json || die "node-db migrate failed"
run_step "status (before restore)" run_cli status --data-dir "$cli_data_dir" --node-key "$node_key" "${key_args[@]}" --json || die "node-db status failed"

stamp="$(date -u +%Y%m%dT%H%M%SZ)"
suffix="$stamp"
if [ -e "$backup_dir/node.db.$suffix.backup" ]; then
  suffix="$stamp.$$"
fi
backup_file="$backup_dir/node.db.$suffix.backup"
cli_backup="$cli_backup_dir/node.db.$suffix.backup"

run_step "backup" run_cli backup --data-dir "$cli_data_dir" --node-key "$node_key" "${key_args[@]}" --out "$cli_backup" --json || die "node-db backup failed"
[ -f "$backup_file" ] || die "backup file not found: $backup_file"
[ -f "$backup_file.manifest.json" ] || die "backup manifest not found: $backup_file.manifest.json"

run_step "verify (backup and live database)" run_cli verify --backup "$cli_backup" --data-dir "$cli_data_dir" --node-key "$node_key" "${key_args[@]}" --json || die "node-db verify failed"

restore_args=(restore --data-dir "$cli_data_dir" --node-key "$node_key" "${key_args[@]}" --backup "$cli_backup" --json)
if [ "$allow_live_journal" = "1" ]; then
  restore_args=(restore --data-dir "$cli_data_dir" --node-key "$node_key" "${key_args[@]}" --backup "$cli_backup" --allow-live-journal --json)
fi
run_step "restore" run_cli "${restore_args[@]}" || die "node-db restore failed"

run_step "status (after restore)" run_cli status --data-dir "$cli_data_dir" --node-key "$node_key" "${key_args[@]}" --json || die "node-db status after restore failed"
final_status="$last_out"
case "$final_status" in
  *'"integrity": "ok"'*) ;;
  *) die "final status does not report integrity ok" ;;
esac

echo
echo "[node-db smoke evidence]"
echo "  mode:        $mode_label"
echo "  data dir:    $data_dir (CLI path $cli_data_dir)"
echo "  node key:    $node_key"
echo "  database:    $db_path"
echo "  backup:      $backup_file"
echo "  manifest:    $backup_file.manifest.json"
echo "  cli data:    $cli_data_dir"
if [ -n "$cli_key_file" ]; then
  echo "  key file:    $cli_key_file"
fi
echo
echo "  database files:"
ls -la "$data_dir/node-db/$node_key" | sed 's/^/    /'
echo "  database mode/size: $(stat -c '%a %s bytes' "$db_path" 2>/dev/null || echo unavailable)"
echo "  database sha256:    $(sha256_file "$db_path" 2>/dev/null || echo unavailable)"
echo
echo "  backup files:"
ls -la "$backup_dir" | sed 's/^/    /'
echo "  backup mode/size:   $(stat -c '%a %s bytes' "$backup_file" 2>/dev/null || echo unavailable)"
echo "  backup sha256:      $(sha256_file "$backup_file" 2>/dev/null || echo unavailable)"
echo "  manifest sha256:    $(sha256_file "$backup_file.manifest.json" 2>/dev/null || echo unavailable)"
echo "  manifest content:"
sed 's/^/    /' "$backup_file.manifest.json"
echo
echo "  final status JSON:"
printf '%s
' "$final_status" | sed 's/^/    /'
echo
echo "  cleanup: run './node-db-smoke.sh --reset' for a fresh database; remove"
echo "           $backup_dir and $data_dir/node-db/$node_key explicitly when done."
