#!/usr/bin/env bash
# Deploy and run the headless agent on the integration node over passwordless
# SSH (default root@192.168.2.30).
#
# The agent is installed in a dedicated directory and runs as a plain
# background process with a PID file; no systemd is used. Nothing outside the
# deployment directory is written, and /etc/nginx on the remote host is never
# modified. The remote host already runs another agent on port 9001 from
# /etc/nginx-ui-agent; this script uses a separate directory and a high port
# (default 19091) so the two never conflict.
#
# Usage:
#   ./deploy-node.sh [deploy|start|stop|restart|status|logs] [options]
#
# Options:
#   --remote USER@HOST   ssh target (default root@192.168.2.30)
#   --dir PATH           remote install directory (default /opt/nginx-ui-test)
#   --port N             agent listen port (default 19091)
#   --binary PATH        local agent binary (default scripts/node-db/dist/nginx-ui-agent-linux-amd64)
#   --secret VALUE       bootstrap secret written to a new agent.ini
#   --force-config       rewrite agent.ini (a timestamped backup is kept)
#   --no-build           do not build the binary when it is missing
#   --timeout SECONDS    health wait budget (default 60)
#   --lines N            number of log lines for the logs action (default 100)
#   --follow             follow the remote log with the logs action
#
# Safety: the script refuses to use a non-absolute or system directory as the
# install directory, and stop only kills the PID recorded in
# <dir>/run/agent.pid after verifying that /proc/<pid>/exe is
# <dir>/bin/nginx-ui-agent.

here="$(cd "$(dirname "$0")" && pwd)"
. "$here/common.sh"

action="deploy"
remote="${REMOTE:-root@192.168.2.30}"
remote_dir="${REMOTE_DIR:-/opt/nginx-ui-test}"
port="${PORT:-19091}"
binary="${BIN:-$DIST_DIR/nginx-ui-agent-linux-amd64}"
timeout_s="${TIMEOUT:-60}"
force_config=0
no_build=0
follow=0
log_lines="${LINES:-100}"
secret="${BOOTSTRAP_SECRET:-node-db-integration-test-secret}"

while [ $# -gt 0 ]; do
  case "$1" in
    deploy|start|stop|restart|status|logs) action="$1" ;;
    --remote) [ $# -ge 2 ] || die "missing value for --remote"; shift; remote="$1" ;;
    --dir) [ $# -ge 2 ] || die "missing value for --dir"; shift; remote_dir="$1" ;;
    --port) [ $# -ge 2 ] || die "missing value for --port"; shift; port="$1" ;;
    --binary) [ $# -ge 2 ] || die "missing value for --binary"; shift; binary="$1" ;;
    --secret) [ $# -ge 2 ] || die "missing value for --secret"; shift; secret="$1" ;;
    --timeout) [ $# -ge 2 ] || die "missing value for --timeout"; shift; timeout_s="$1" ;;
    --lines) [ $# -ge 2 ] || die "missing value for --lines"; shift; log_lines="$1" ;;
    --force-config) force_config=1 ;;
    --no-build) no_build=1 ;;
    --follow) follow=1 ;;
    -h|--help) sed -n '2,39p' "$0"; exit 0 ;;
    *) die "unknown argument: $1 (see --help)" ;;
  esac
  shift
done

remote_host="${HEALTH_HOST:-}"
if [ -z "$remote_host" ]; then
  remote_host="${remote#*@}"
fi
health_url="${HEALTH_URL:-http://$remote_host:$port/agent/v1/health}"
ssh_opts="${SSH_OPTS:--o BatchMode=yes -o ConnectTimeout=10}"

preflight() {
  require_cmd ssh
  require_cmd scp
  require_cmd curl
  require_cmd sha256sum
  case "$remote_dir" in
    /*) ;;
    *) die "--dir must be an absolute path: $remote_dir" ;;
  esac
  case "$remote_dir" in
    /|/bin|/etc|/opt|/root|/usr|/var|/srv|/home) die "refusing to use a system directory as the install dir: $remote_dir" ;;
  esac
  ssh $ssh_opts "$remote" true || die "cannot ssh to $remote (check passwordless root access)"
  log "remote: $remote"
  ssh $ssh_opts "$remote" 'echo "  hostname: $(hostname)"; echo "  arch:     $(uname -m)"; echo "  nginx:    $(command -v nginx || echo not-found)"; if command -v docker >/dev/null 2>&1; then echo "  docker:   present"; else echo "  docker:   absent"; fi'
}

ensure_remote_dirs() {
  ssh $ssh_opts "$remote" sh -s -- "$remote_dir" <<'EOS'
set -eu
dir="$1"
mkdir -p "$dir/bin" "$dir/etc" "$dir/data" "$dir/log" "$dir/run"
chmod 700 "$dir/data" "$dir/run"
EOS
}

remote_port_in_use() {
  ssh $ssh_opts "$remote" sh -s -- "$port" <<'EOS'
set -u
port="$1"
if command -v netstat >/dev/null 2>&1; then
  if netstat -lnt 2>/dev/null | grep -q ":$port "; then exit 0; fi
  exit 1
fi
if command -v lsof >/dev/null 2>&1; then
  if lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null 2>&1; then exit 0; fi
  exit 1
fi
exit 2
EOS
}

remote_running_pid() {
  ssh $ssh_opts "$remote" sh -s -- "$remote_dir" <<'EOS'
set -u
dir="$1"
pidfile="$dir/run/agent.pid"
if [ ! -f "$pidfile" ]; then exit 0; fi
pid="$(cat "$pidfile" 2>/dev/null || true)"
case "$pid" in
  ''|*[!0-9]*) exit 0 ;;
esac
if ! kill -0 "$pid" 2>/dev/null; then exit 0; fi
exe="$(readlink "/proc/$pid/exe" 2>/dev/null || true)"
if [ "$exe" != "$dir/bin/nginx-ui-agent" ]; then exit 0; fi
echo "$pid"
EOS
}

write_remote_config() {
  local exists=0 stamp
  if ssh $ssh_opts "$remote" test -f "$remote_dir/etc/agent.ini"; then
    exists=1
  fi
  if [ "$exists" = "1" ] && [ "$force_config" != "1" ]; then
    log "keeping existing remote config $remote_dir/etc/agent.ini (use --force-config to rewrite)"
    return 0
  fi
  if [ "$exists" = "1" ]; then
    stamp="$(date +%Y%m%d%H%M%S)"
    log "backing up the existing config to agent.ini.bak.$stamp"
    ssh $ssh_opts "$remote" "cp '$remote_dir/etc/agent.ini' '$remote_dir/etc/agent.ini.bak.$stamp'"
  fi
  log "writing remote config $remote_dir/etc/agent.ini"
  ssh $ssh_opts "$remote" "umask 077; cat > '$remote_dir/etc/agent.ini'" <<INI
; Test-only agent for the node-db integration environment.
; Generated by scripts/node-db/deploy-node.sh. Do not copy to production:
; plaintext HTTP is enabled and the bootstrap secret is a test value.
[server]
host = 0.0.0.0
port = $port
run_mode = release

[tls]
cert_file =
key_file =

[nginx]
sbin_path = /usr/sbin/nginx
config_dir = /etc/nginx
config_path = /etc/nginx/nginx.conf
pid_path = /run/nginx/nginx.pid
log_dirs = /var/log/nginx

[node]
name = node-db-test
bootstrap_secret = $secret
data_dir = $remote_dir/data

[agent]
allow_insecure = true
INI
}

start_remote() {
  local pid rc=0
  pid="$(remote_running_pid)"
  if [ -n "$pid" ]; then
    log "agent is already running with pid $pid"
    return 0
  fi
  ssh $ssh_opts "$remote" test -x "$remote_dir/bin/nginx-ui-agent" || die "remote binary missing: $remote_dir/bin/nginx-ui-agent (run deploy first)"
  ssh $ssh_opts "$remote" test -f "$remote_dir/etc/agent.ini" || die "remote config missing: $remote_dir/etc/agent.ini (run deploy first)"
  remote_port_in_use || rc=$?
  if [ "$rc" = "0" ]; then
    die "remote port $port is already in use on $remote; choose another --port"
  fi
  log "starting agent on $remote port $port"
  ssh $ssh_opts "$remote" sh -s -- "$remote_dir" <<'EOS'
set -eu
dir="$1"
cd "$dir"
setsid nohup ./bin/nginx-ui-agent --config ./etc/agent.ini >> ./log/agent.log 2>&1 < /dev/null &
pid=$!
echo "$pid" > "$dir/run/agent.pid"
EOS
  sleep 1
  pid="$(remote_running_pid)"
  if [ -z "$pid" ]; then
    echo "--- remote log tail ---"
    ssh $ssh_opts "$remote" tail -n 30 "$remote_dir/log/agent.log" 2>/dev/null || true
    die "agent failed to stay running; check the remote log"
  fi
  log "agent started with pid $pid"
  if ! wait_for_http_ok "$health_url" "$timeout_s"; then
    echo "--- remote log tail ---"
    ssh $ssh_opts "$remote" tail -n 30 "$remote_dir/log/agent.log" 2>/dev/null || true
    die "agent did not become healthy at $health_url within $timeout_s s"
  fi
  log "agent is healthy at $health_url"
}

do_stop() {
  local pid rc=0
  pid="$(remote_running_pid)"
  if [ -z "$pid" ]; then
    log "agent is not running on $remote"
    ssh $ssh_opts "$remote" sh -s -- "$remote_dir" <<'EOS'
set -u
dir="$1"
rm -f "$dir/run/agent.pid"
EOS
    return 0
  fi
  log "stopping agent pid $pid"
  ssh $ssh_opts "$remote" sh -s -- "$remote_dir" "$pid" <<'EOS'
set -u
dir="$1"
pid="$2"
kill -TERM "$pid" 2>/dev/null || true
i=0
while [ "$i" -lt 10 ]; do
  if ! kill -0 "$pid" 2>/dev/null; then break; fi
  sleep 1
  i=$((i + 1))
done
if kill -0 "$pid" 2>/dev/null; then
  echo "agent did not exit after SIGTERM; sending SIGKILL"
  kill -KILL "$pid" 2>/dev/null || true
  sleep 1
fi
rm -f "$dir/run/agent.pid"
EOS
  remote_port_in_use || rc=$?
  if [ "$rc" = "0" ]; then
    warn "remote port $port is still in use after stopping the agent"
  else
    log "remote port $port is free"
  fi
}

do_deploy() {
  if [ "$no_build" != "1" ] && [ ! -x "$binary" ]; then
    log "agent binary not found; building it first"
    "$SCRIPT_DIR/build-binaries.sh" --agent-only
  fi
  [ -x "$binary" ] || die "agent binary not found: $binary (run build-binaries.sh or pass --binary)"

  ensure_remote_dirs
  if [ -n "$(remote_running_pid)" ]; then
    do_stop
  fi
  write_remote_config

  log "copying $binary to $remote:$remote_dir/bin/nginx-ui-agent.new"
  scp $ssh_opts "$binary" "$remote:$remote_dir/bin/nginx-ui-agent.new"
  local local_sha remote_sha
  local_sha="$(sha256_file "$binary")"
  remote_sha="$(ssh $ssh_opts "$remote" "sha256sum '$remote_dir/bin/nginx-ui-agent.new' | cut -d' ' -f1")"
  if [ "$local_sha" != "$remote_sha" ]; then
    die "checksum mismatch after copy (local $local_sha remote $remote_sha)"
  fi
  ssh $ssh_opts "$remote" "chmod 755 '$remote_dir/bin/nginx-ui-agent.new' && mv -f '$remote_dir/bin/nginx-ui-agent.new' '$remote_dir/bin/nginx-ui-agent'"
  log "binary installed (sha256 $remote_sha)"

  start_remote
  print_evidence
}

print_evidence() {
  local local_sha="unavailable"
  if [ -f "$binary" ]; then
    local_sha="$(sha256_file "$binary")"
  fi
  echo
  echo "[agent]"
  echo "  remote:     $remote"
  echo "  health:     $health_url"
  echo "  body:       $(curl -s --max-time 3 "$health_url" 2>/dev/null || true)"
  echo "  local sha:  $local_sha"
  echo "  remote dir: $remote_dir"
  echo "  layout:     bin/nginx-ui-agent etc/agent.ini data/ log/agent.log run/agent.pid"
  echo "  node-db:    $remote_dir/data/node-db/<node-id>/node.db (agent-style layout once available)"
  echo
  echo "  remote evidence:"
  ssh $ssh_opts "$remote" sh -s -- "$remote_dir" "$port" <<'EOS'
set -u
dir="$1"
port="$2"
echo "  --- files ---"
ls -la "$dir" 2>/dev/null
ls -la "$dir/bin" "$dir/etc" "$dir/data" 2>/dev/null
echo "  --- binary ---"
sha256sum "$dir/bin/nginx-ui-agent" 2>/dev/null || true
echo "  --- pid ---"
pid=""
if [ -f "$dir/run/agent.pid" ]; then pid="$(cat "$dir/run/agent.pid")"; echo "$pid"; else echo "no pid file"; fi
echo "  --- process ---"
if [ -n "$pid" ]; then
  ps w 2>/dev/null | awk -v pid="$pid" '$1 == pid' || echo "no matching process"
else
  echo "no pid to look up"
fi
echo "  --- listener ---"
netstat -lntp 2>/dev/null | grep ":$port " || echo "port $port not listed"
EOS
}

do_status() {
  local pid code body rc=0
  pid="$(remote_running_pid)"
  echo "remote: $remote"
  echo "dir:    $remote_dir"
  if [ -n "$pid" ]; then echo "pid:    $pid"; else echo "pid:    none"; rc=1; fi
  body="$(curl -s --max-time 3 "$health_url" 2>/dev/null || true)"
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "$health_url" 2>/dev/null || true)"
  echo "health: $health_url -> HTTP $code"
  echo "body:   $body"
  if [ "$code" != "200" ]; then rc=1; fi
  exit "$rc"
}

do_logs() {
  if [ "$follow" = "1" ]; then
    ssh $ssh_opts "$remote" tail -n "$log_lines" -f "$remote_dir/log/agent.log"
  else
    ssh $ssh_opts "$remote" tail -n "$log_lines" "$remote_dir/log/agent.log"
  fi
}

preflight
case "$action" in
  deploy) do_deploy ;;
  start) start_remote ;;
  stop) do_stop ;;
  restart) do_stop; start_remote ;;
  status) do_status ;;
  logs) do_logs ;;
esac
