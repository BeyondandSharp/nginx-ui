#!/usr/bin/env bash
# Run the controller in local Docker with a bind-mounted data directory.
#
# Image choice: the container runs on the plain debian:bookworm-slim base with
# the locally built controller binary bind-mounted read-only. This is
# deliberate:
#   - the official Dockerfile pulls nginx, installs packages and s6-overlay from
#     the network, and copies the 751 MiB bundled module tree; that is
#     unnecessary for integration tests;
#   - the controller links the CGO SQLite driver against glibc, so Alpine (musl)
#     cannot run this artifact.
# The official image can still be built separately ("docker build .") when a
# release-shaped image is needed.
#
# Usage:
#   ./controller-docker.sh [up|stop|status|logs|health] [options]
#
# Options:
#   --port N           host port to publish (default 19090)
#   --data-dir DIR     host data directory (default scripts/node-db/data/controller)
#   --image IMAGE      base image (default debian:bookworm-slim)
#   --binary PATH      controller binary (default scripts/node-db/dist/nginx-ui-linux-amd64)
#   --no-build         do not build the binary when it is missing
#   --timeout SECONDS  health wait budget (default 90)
#   --follow           follow container logs with the logs action
#   --lines N          number of log lines for the logs action (default 200)
#
# The data directory holds app.ini, database.db and .install_secret. The node
# database will live under <data-dir>/node-db/<node-id>/node.db once
# internal/nodedb lands.

here="$(cd "$(dirname "$0")" && pwd)"
. "$here/common.sh"

action="up"
port="${PORT:-19090}"
data_dir="${DATA_DIR:-$DATA_ROOT/controller}"
image="${IMAGE:-debian:bookworm-slim}"
container="${CONTAINER:-nginx-ui-node-db-controller}"
binary="${BIN:-$DIST_DIR/nginx-ui-linux-amd64}"
timeout_s="${TIMEOUT:-90}"
no_build=0
follow=0
log_lines="${LINES:-200}"

while [ $# -gt 0 ]; do
  case "$1" in
    up|stop|status|logs|health) action="$1" ;;
    --port) [ $# -ge 2 ] || die "missing value for --port"; shift; port="$1" ;;
    --data-dir) [ $# -ge 2 ] || die "missing value for --data-dir"; shift; data_dir="$1" ;;
    --image) [ $# -ge 2 ] || die "missing value for --image"; shift; image="$1" ;;
    --binary) [ $# -ge 2 ] || die "missing value for --binary"; shift; binary="$1" ;;
    --timeout) [ $# -ge 2 ] || die "missing value for --timeout"; shift; timeout_s="$1" ;;
    --lines) [ $# -ge 2 ] || die "missing value for --lines"; shift; log_lines="$1" ;;
    --no-build) no_build=1 ;;
    --follow) follow=1 ;;
    -h|--help) sed -n '2,33p' "$0"; exit 0 ;;
    *) die "unknown argument: $1 (see --help)" ;;
  esac
  shift
done

health_url="http://127.0.0.1:$port/healthz"

container_exists() { docker container inspect "$container" >/dev/null 2>&1; }

container_running() {
  [ "$(docker container inspect -f '{{.State.Running}}' "$container" 2>/dev/null || true)" = "true" ]
}

abs_path() {
  local target="$1"
  if [ -d "$target" ]; then
    (cd "$target" && pwd)
  else
    echo "$(cd "$(dirname "$target")" && pwd)/$(basename "$target")"
  fi
}

configured_port() {
  if [ -f "$data_dir/app.ini" ]; then
    sed -n 's/^[[:space:]]*Port[[:space:]]*=[[:space:]]*//p' "$data_dir/app.ini" | head -n 1 | tr -d ' '
  fi
}

write_default_config() {
  if [ -f "$data_dir/app.ini" ]; then
    log "using existing config $data_dir/app.ini"
    return 0
  fi
  log "writing default config $data_dir/app.ini"
  cat > "$data_dir/app.ini" <<INI
[server]
Host = 0.0.0.0
Port = $port
RunMode = release

[database]
Name = database

[node]
Name = node-db-controller
INI
}

preflight() {
  require_cmd docker
  require_cmd curl
  docker info >/dev/null 2>&1 || die "docker daemon is not reachable (is it running? check 'docker info')"
  log "docker: $(docker version --format '{{.Server.Version}}' 2>/dev/null || echo unknown) (image: $image)"
}

print_summary() {
  local container_port="$1"
  echo
  echo "[controller]"
  echo "  url:       $health_url"
  echo "  health:    $(curl -s --max-time 3 "$health_url" 2>/dev/null || true)"
  echo "  container: $container (image $image)"
  echo "  mapping:   127.0.0.1:$port -> container $container_port/tcp"
  echo "  binary:    $binary"
  echo "  data dir:  $data_dir"
  echo "  node-db:   $data_dir/node-db/<node-key>/node.db (created by node-db import or node-db-smoke.sh)"
  echo
  echo "  data dir layout:"
  ls -la "$data_dir" | sed 's/^/    /'
  echo
  echo "  stop with: $SCRIPT_DIR/controller-docker.sh stop"
}

do_up() {
  preflight
  case "$data_dir" in
    ""|/) die "--data-dir must not be empty or /" ;;
  esac
  if [ "$no_build" != "1" ] && [ ! -x "$binary" ]; then
    log "controller binary not found; building it first"
    "$SCRIPT_DIR/build-binaries.sh" --controller-only
  fi
  [ -x "$binary" ] || die "controller binary not found: $binary (run build-binaries.sh or pass --binary)"
  binary="$(abs_path "$binary")"
  mkdir -p "$data_dir"
  data_dir="$(abs_path "$data_dir")"
  write_default_config

  local container_port
  container_port="$(configured_port)"
  if [ -z "$container_port" ]; then
    container_port="$port"
  fi
  if [ "$container_port" != "$port" ]; then
    warn "app.ini listens on container port $container_port; publishing host port $port to container port $container_port"
  fi

  if container_running && wait_for_http_ok "$health_url" 2; then
    log "controller is already running and healthy"
    print_summary "$container_port"
    return 0
  fi

  if container_exists; then
    log "removing existing container $container before recreating it"
    docker rm -f "$container" >/dev/null
  fi

  if port_in_use_local "$port"; then
    die "host port $port is already in use; choose another --port"
  fi

  if ! docker image inspect "$image" >/dev/null 2>&1; then
    log "pulling base image $image"
    docker pull "$image"
  fi

  log "starting container $container"
  docker run -d \
    --name "$container" \
    --restart=no \
    -p "127.0.0.1:$port:$container_port" \
    -v "$binary:/usr/local/bin/nginx-ui:ro" \
    -v "$data_dir:/data" \
    -w /data \
    "$image" \
    /usr/local/bin/nginx-ui --config /data/app.ini >/dev/null

  if ! wait_for_http_ok "$health_url" "$timeout_s"; then
    echo "--- container logs ---"
    docker logs --tail 80 "$container" 2>&1 || true
    die "controller did not become healthy at $health_url within $timeout_s s"
  fi
  print_summary "$container_port"
}

do_stop() {
  require_cmd docker
  if container_exists; then
    log "stopping container $container"
    docker stop --time 10 "$container" >/dev/null || warn "docker stop reported an error"
    docker rm "$container" >/dev/null || warn "docker rm reported an error"
    log "container removed; image $image is kept"
  else
    log "container $container is not present; nothing to stop"
  fi
  if port_in_use_local "$port"; then
    warn "host port $port is still in use by another process"
  else
    log "host port $port is free"
  fi
}

do_status() {
  require_cmd docker
  require_cmd curl
  local ok=0 code
  if container_exists; then
    echo "container: $container"
    echo "state:     $(docker container inspect -f '{{.State.Status}}' "$container" 2>/dev/null || echo unknown)"
    echo "mapping:   $(docker port "$container" 2>/dev/null || echo none)"
  else
    echo "container: absent"
    ok=1
  fi
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "$health_url" 2>/dev/null || true)"
  echo "health:    $health_url -> HTTP $code"
  if [ "$code" != "200" ]; then
    ok=1
  fi
  exit "$ok"
}

do_logs() {
  require_cmd docker
  container_exists || die "container $container is not present"
  if [ "$follow" = "1" ]; then
    docker logs --tail "$log_lines" -f "$container"
  else
    docker logs --tail "$log_lines" "$container"
  fi
}

do_health() {
  require_cmd curl
  local code body
  body="$(curl -s --max-time 3 "$health_url" 2>/dev/null || true)"
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "$health_url" 2>/dev/null || true)"
  echo "url:    $health_url"
  echo "status: HTTP $code"
  echo "body:   $body"
  [ "$code" = "200" ] || exit 1
}

case "$action" in
  up) do_up ;;
  stop) do_stop ;;
  status) do_status ;;
  logs) do_logs ;;
  health) do_health ;;
esac
