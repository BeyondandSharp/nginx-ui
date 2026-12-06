#!/usr/bin/env bash
# install-central.sh - install the Nginx UI controller and/or the lightweight agent.
#
#   install-central.sh              install controller and agent
#   install-central.sh -c           install controller only
#   install-central.sh -a           install agent only
#   install-central.sh -a -c        install both
#
# The same release binary serves both roles. The agent runs it with
#   nginx-ui --config <agent app.ini> agent serve
set -u

BINARY_PATH=/usr/local/bin/nginx-ui
CONTROLLER_DATA=/usr/local/etc/nginx-ui
AGENT_DATA=/usr/local/etc/nginx-ui-agent
CONTROLLER_PORT=9000
AGENT_PORT=9001
CONTROLLER_SERVICE=nginx-ui
AGENT_SERVICE=nginx-ui-agent
CONTROLLER_UNIT=/etc/systemd/system/nginx-ui.service
AGENT_UNIT=/etc/systemd/system/nginx-ui-agent.service
CONTROLLER_INIT=/etc/init.d/nginx-ui
AGENT_INIT=/etc/init.d/nginx-ui-agent

INSTALL_CONTROLLER=0
INSTALL_AGENT=0
NO_SERVICE=0
NO_START=0
WITH_NGINX=0
SERVICE_TYPE_OVERRIDE=
SERVICE_TYPE=
MACHINE=
PACKAGE_MANAGEMENT_INSTALL=
LOCAL_FILE=
PROXY=
RPROXY=
VERSION_CHANNEL=stable
RELEASE_LATEST=
AGENT_NODE_NAME=
TMP_DIR=
INSTALL_SECRET=

RESET=''
RED=''
GREEN=''
YELLOW=''
if command -v tput >/dev/null 2>&1; then
  RESET=$(tput sgr0 2>/dev/null || true)
  RED=$(tput setaf 1 2>/dev/null || true)
  GREEN=$(tput setaf 2 2>/dev/null || true)
  YELLOW=$(tput setaf 3 2>/dev/null || true)
fi

info() { echo "info: $*"; }
warn() { echo "$YELLOW"warning: "$*""$RESET"; }
die() { echo "$RED"error: "$*""$RESET" >&2; exit 1; }
cleanup() { if [ -n "$TMP_DIR" ] && [ -d "$TMP_DIR" ]; then rm -rf "$TMP_DIR"; fi; }
trap cleanup EXIT

show_help() {
  cat <<'USAGE'
usage: install-central.sh [OPTION]...

Install the Nginx UI controller and/or the lightweight agent on Linux.

  -a, --agent                 Install the lightweight agent
  -c, --controller            Install the controller (web UI)
  (no -a or -c)               Install both controller and agent
  -l, --local FILE            Install from a local nginx-ui-linux-64.tar.gz
  -p, --proxy URL             Download through an HTTP/SOCKS proxy
  -r, --reverse-proxy URL     Download through a reverse proxy prefix
      --channel CHANNEL       stable (default), prerelease or dev
      --controller-port PORT  Controller port (default 9000)
      --agent-port PORT       Agent port (default 9001)
      --controller-data DIR   Controller data directory
      --agent-data DIR        Agent data directory
      --with-nginx            Install nginx with the system package manager
      --no-service            Install binary and configs, do not install services
      --no-start              Install services, do not start them
      --service-type TYPE     systemd, openrc, initd or none (for testing)
  -h, --help                  Show this help

Examples:
  install-central.sh                     # controller + agent
  install-central.sh -c                   # controller only
  install-central.sh -a                   # agent only
  install-central.sh -a -l ./nginx-ui-linux-64.tar.gz

The controller and agent manage the nginx installed on the same host. For a
real centralized deployment, install the controller on one host and the agent
on each remote host, then add each agent URL and node secret in the controller.
USAGE
}

parse_args() {
  while [ "$#" -gt 0 ]; do
    case "$1" in
      -a|--agent)
        INSTALL_AGENT=1
        ;;
      -c|--controller)
        INSTALL_CONTROLLER=1
        ;;
      -l|--local)
        [ "$#" -ge 2 ] || die "missing value for $1"
        LOCAL_FILE="$2"
        shift
        ;;
      -p|--proxy)
        [ "$#" -ge 2 ] || die "missing value for $1"
        PROXY="$2"
        shift
        ;;
      -r|--reverse-proxy)
        [ "$#" -ge 2 ] || die "missing value for $1"
        RPROXY="$2"
        shift
        ;;
      --channel)
        [ "$#" -ge 2 ] || die "missing value for --channel"
        case "$2" in
          stable|prerelease|dev) VERSION_CHANNEL="$2" ;;
          *) die "invalid channel: $2 (stable, prerelease or dev)" ;;
        esac
        shift
        ;;
      --controller-port)
        [ "$#" -ge 2 ] || die "missing value for --controller-port"
        CONTROLLER_PORT="$2"
        shift
        ;;
      --agent-port)
        [ "$#" -ge 2 ] || die "missing value for --agent-port"
        AGENT_PORT="$2"
        shift
        ;;
      --controller-data)
        [ "$#" -ge 2 ] || die "missing value for --controller-data"
        CONTROLLER_DATA="$2"
        shift
        ;;
      --agent-data)
        [ "$#" -ge 2 ] || die "missing value for --agent-data"
        AGENT_DATA="$2"
        shift
        ;;
      --with-nginx)
        WITH_NGINX=1
        ;;
      --no-service)
        NO_SERVICE=1
        SERVICE_TYPE_OVERRIDE=none
        ;;
      --no-start)
        NO_START=1
        ;;
      --service-type)
        [ "$#" -ge 2 ] || die "missing value for --service-type"
        case "$2" in
          systemd|openrc|initd|none) SERVICE_TYPE_OVERRIDE="$2" ;;
          *) die "invalid service type: $2" ;;
        esac
        if [ "$2" = none ]; then NO_SERVICE=1; fi
        shift
        ;;
      -h|--help)
        show_help
        exit 0
        ;;
      *)
        die "unknown option: $1 (try --help)"
        ;;
    esac
    shift
  done
  if [ "$INSTALL_CONTROLLER" -eq 0 ] && [ "$INSTALL_AGENT" -eq 0 ]; then
    INSTALL_CONTROLLER=1
    INSTALL_AGENT=1
  fi
  if [ "$INSTALL_CONTROLLER" -eq 1 ] && [ "$INSTALL_AGENT" -eq 1 ] && [ "$CONTROLLER_PORT" = "$AGENT_PORT" ]; then
    die "controller and agent ports must differ"
  fi
}

check_root() {
  [ "$(id -u)" = "0" ] || die "run this script as root"
}

detect_os() {
  [ "$(uname)" = "Linux" ] || die "only Linux is supported"
  case "$(uname -m)" in
    x86_64|amd64) MACHINE=64 ;;
    i386|i686) MACHINE=32 ;;
    armv5tel) MACHINE=arm32-v5 ;;
    armv6l) MACHINE=arm32-v6 ;;
    armv7|armv7l) MACHINE=arm32-v7a ;;
    armv8|aarch64) MACHINE=arm64-v8a ;;
    riscv64) MACHINE=riscv64 ;;
    loongarch64|loong64) MACHINE=loong64 ;;
    *) die "unsupported architecture: $(uname -m)" ;;
  esac
  if command -v apt-get >/dev/null 2>&1; then
    PACKAGE_MANAGEMENT_INSTALL="apt-get -y --no-install-recommends install"
  elif command -v dnf >/dev/null 2>&1; then
    PACKAGE_MANAGEMENT_INSTALL="dnf -y install"
  elif command -v yum >/dev/null 2>&1; then
    PACKAGE_MANAGEMENT_INSTALL="yum -y install"
  elif command -v zypper >/dev/null 2>&1; then
    PACKAGE_MANAGEMENT_INSTALL="zypper install -y --no-recommends"
  elif command -v pacman >/dev/null 2>&1; then
    PACKAGE_MANAGEMENT_INSTALL="pacman -Syu --noconfirm"
  elif command -v opkg >/dev/null 2>&1; then
    PACKAGE_MANAGEMENT_INSTALL="opkg install"
  elif command -v apk >/dev/null 2>&1; then
    PACKAGE_MANAGEMENT_INSTALL="apk add --no-cache"
  else
    die "no supported package manager found"
  fi
}

detect_service_type() {
  if [ -n "$SERVICE_TYPE_OVERRIDE" ]; then
    SERVICE_TYPE="$SERVICE_TYPE_OVERRIDE"
    if [ "$SERVICE_TYPE" = none ]; then NO_SERVICE=1; fi
    return
  fi
  if [ -d /run/systemd/system ]; then
    SERVICE_TYPE=systemd
  elif [ -f /proc/1/comm ] && grep -qx systemd /proc/1/comm 2>/dev/null; then
    SERVICE_TYPE=systemd
  elif command -v rc-update >/dev/null 2>&1; then
    SERVICE_TYPE=openrc
  else
    SERVICE_TYPE=initd
  fi
  if [ "$SERVICE_TYPE" = systemd ] && ! command -v systemctl >/dev/null 2>&1; then
    warn "systemd was detected but systemctl is missing"
  fi
}

install_software() {
  package_name="$1"
  file_to_detect="$2"
  if command -v "$file_to_detect" >/dev/null 2>&1; then
    return 0
  fi
  info "installing $package_name"
  $PACKAGE_MANAGEMENT_INSTALL "$package_name" || die "failed to install $package_name"
}

curl_with_retry() {
  if [ -n "$PROXY" ]; then
    curl -x "$PROXY" -L -q --retry 5 --retry-delay 10 --retry-max-time 60 "$@"
  else
    curl -L -q --retry 5 --retry-delay 10 --retry-max-time 60 "$@"
  fi
}

get_latest_version() {
  if [ "$VERSION_CHANNEL" = dev ]; then
    local dev_commit
    local commit_sha
    dev_commit=$(curl_with_retry -sS -H "Accept: application/vnd.github.v3+json" "${RPROXY}https://api.github.com/repos/0xJacky/nginx-ui/commits/dev?per_page=1") || die "failed to get the dev commit"
    commit_sha=$(echo "$dev_commit" | grep -o '"sha": *"[^"]*"' | head -n 1 | sed 's/.*"sha": *"//; s/"$//')
    [ -n "$commit_sha" ] || die "failed to parse the dev commit"
    RELEASE_LATEST="sha-$commit_sha"
    return
  fi
  local latest
  if [ "$VERSION_CHANNEL" = prerelease ]; then
    latest=$(curl_with_retry -sS -H "Accept: application/vnd.github.v3+json" "${RPROXY}https://api.github.com/repos/0xJacky/nginx-ui/releases") || die "failed to get release list"
    RELEASE_LATEST=$(echo "$latest" | grep -B5 -A5 '"prerelease": true' | grep '"tag_name":' | head -n 1 | sed 's/.*"tag_name": *"//; s/"$//')
    if [ -z "$RELEASE_LATEST" ]; then
      warn "no prerelease found, falling back to stable"
      latest=$(curl_with_retry -sS -H "Accept: application/vnd.github.v3+json" "${RPROXY}https://api.github.com/repos/0xJacky/nginx-ui/releases/latest") || die "failed to get release list"
      RELEASE_LATEST=$(echo "$latest" | grep '"tag_name":' | sed 's/.*"tag_name": *"//; s/"$//')
    fi
  else
    latest=$(curl_with_retry -sS -H "Accept: application/vnd.github.v3+json" "${RPROXY}https://api.github.com/repos/0xJacky/nginx-ui/releases/latest") || die "failed to get release list"
    RELEASE_LATEST=$(echo "$latest" | grep '"tag_name":' | sed 's/.*"tag_name": *"//; s/"$//')
  fi
  [ -n "$RELEASE_LATEST" ] || die "failed to parse the latest release"
}

download_and_extract() {
  TMP_DIR=$(mktemp -d)
  local archive="$TMP_DIR/nginx-ui-linux-$MACHINE.tar.gz"
  if [ -n "$LOCAL_FILE" ]; then
    [ -f "$LOCAL_FILE" ] || die "local archive not found: $LOCAL_FILE"
    cp "$LOCAL_FILE" "$archive" || die "failed to copy $LOCAL_FILE"
    info "using local archive $LOCAL_FILE"
  else
    get_latest_version
    local url
    if [ "$VERSION_CHANNEL" = dev ]; then
      url="https://cloud.nginxui.com/dev-builds/nginx-ui-linux-$MACHINE.tar.gz"
    else
      url="${RPROXY}https://github.com/0xJacky/nginx-ui/releases/download/$RELEASE_LATEST/nginx-ui-linux-$MACHINE.tar.gz"
    fi
    info "downloading $url"
    curl_with_retry -R -H "Cache-Control: no-cache" -L -o "$archive" "$url" || die "download failed"
  fi
  tar -zxf "$archive" -C "$TMP_DIR" || die "failed to extract the archive"
}

install_binary() {
  local source
  local bin_dir
  source="$TMP_DIR/nginx-ui"
  if [ ! -f "$source" ]; then
    source=$(find "$TMP_DIR" -maxdepth 2 -type f -name nginx-ui | head -n 1)
  fi
  [ -n "$source" ] || die "the archive does not contain the nginx-ui binary"
  bin_dir=$(dirname "$BINARY_PATH")
  mkdir -p "$bin_dir"
  if command -v install >/dev/null 2>&1; then
    install -m 755 "$source" "$BINARY_PATH" || die "failed to install the binary"
  else
    cp "$source" "$BINARY_PATH"
    chmod 755 "$BINARY_PATH"
  fi
  info "installed binary: $BINARY_PATH"
}

ini_value() {
  local file="$1"
  local section="$2"
  local key="$3"
  awk -v target="$section" -v wanted="$key" '
    substr($0,1,1)=="[" { sec=substr($0,2,length($0)-2); next }
    sec==target && $1==wanted { print $3; exit }
  ' "$file"
}

ini_port() {
  local file="$1"
  local section="$2"
  local port
  port=$(ini_value "$file" "$section" Port)
  if [ -n "$port" ]; then echo "$port"; fi
}

write_controller_config() {
  mkdir -p "$CONTROLLER_DATA"
  chmod 700 "$CONTROLLER_DATA" 2>/dev/null || true
  if [ -f "$CONTROLLER_DATA/app.ini" ]; then
    info "keeping existing controller config: $CONTROLLER_DATA/app.ini"
    return
  fi
  cat > "$CONTROLLER_DATA/app.ini" <<EOF
[app]
PageSize = 10

[server]
Host = 0.0.0.0
Port = $CONTROLLER_PORT
RunMode = release

[cert]
HTTPChallengePort = 9180

[terminal]
StartCmd = login
EOF
  chmod 600 "$CONTROLLER_DATA/app.ini"
  info "installed controller config: $CONTROLLER_DATA/app.ini"
}

write_agent_config() {
  mkdir -p "$AGENT_DATA"
  chmod 700 "$AGENT_DATA" 2>/dev/null || true
  if [ -f "$AGENT_DATA/app.ini" ]; then
    info "keeping existing agent config: $AGENT_DATA/app.ini"
    return
  fi
  local host
  host=$(hostname -s 2>/dev/null || hostname)
  host=$(echo "$host" | tr -c '[:alnum:]._-' '-')
  host=$(echo "$host" | sed 's/^-*//; s/-*$//')
  if [ -z "$host" ]; then host=agent; fi
  AGENT_NODE_NAME="$host-agent"
  cat > "$AGENT_DATA/app.ini" <<EOF
[app]
PageSize = 10

[server]
Host = 0.0.0.0
Port = $AGENT_PORT
RunMode = release

[database]
Name = database

[node]
Name = $AGENT_NODE_NAME

[cert]
HTTPChallengePort = 9181

[terminal]
StartCmd = login
EOF
  chmod 600 "$AGENT_DATA/app.ini"
  info "installed agent config: $AGENT_DATA/app.ini"
}

set_cluster_node() {
  local ini="$1"
  local node_line="$2"
  if ! grep -qxF '[cluster]' "$ini"; then
    echo '' >> "$ini"
    echo '[cluster]' >> "$ini"
    echo "Node = $node_line" >> "$ini"
    chmod 600 "$ini" 2>/dev/null || true
    return
  fi
  awk -v newline="Node = $node_line" '
    BEGIN { insec=0; done=0 }
    substr($0,1,1)=="[" {
      if (insec && !done) { print newline; done=1 }
      insec=($0=="[cluster]")
      print
      next
    }
    insec && $1=="Node" { next }
    { print }
    END {
      if (insec && !done) { print newline; done=1 }
    }
  ' "$ini" > "$ini.tmp"
  mv "$ini.tmp" "$ini"
  chmod 600 "$ini" 2>/dev/null || true
}

write_systemd_units() {
  if [ "$INSTALL_CONTROLLER" -eq 1 ]; then
    cat > "$CONTROLLER_UNIT" <<EOF
[Unit]
Description=Nginx UI controller
Documentation=https://github.com/0xJacky/nginx-ui
After=network.target

[Service]
Type=simple
ExecStart=$BINARY_PATH --config $CONTROLLER_DATA/app.ini
RuntimeDirectory=nginx-ui
WorkingDirectory=/var/run/nginx-ui
Restart=on-failure
TimeoutStopSec=5
KillMode=mixed
OOMPolicy=continue

[Install]
WantedBy=multi-user.target
EOF
    chmod 644 "$CONTROLLER_UNIT"
    info "installed systemd unit: $CONTROLLER_UNIT"
  fi
  if [ "$INSTALL_AGENT" -eq 1 ]; then
    cat > "$AGENT_UNIT" <<EOF
[Unit]
Description=Nginx UI lightweight agent
Documentation=https://github.com/0xJacky/nginx-ui
After=network.target

[Service]
Type=simple
ExecStart=$BINARY_PATH --config $AGENT_DATA/app.ini agent serve
Environment=NGINX_UI_IGNORE_DOCKER_SOCKET=true
RuntimeDirectory=nginx-ui-agent
WorkingDirectory=/var/run/nginx-ui-agent
Restart=on-failure
TimeoutStopSec=5
KillMode=mixed
OOMPolicy=continue

[Install]
WantedBy=multi-user.target
EOF
    chmod 644 "$AGENT_UNIT"
    info "installed systemd unit: $AGENT_UNIT"
  fi
  if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload
  fi
}

write_openrc_service() {
  local name="$1"
  local data="$2"
  local args="$3"
  local pidfile="/run/$name.pid"
  cat > "/etc/init.d/$name" <<EOF
#!/sbin/openrc-run
name="$name"
description="$name"
supervisor=supervise-daemon
pidfile="$pidfile"
command="$BINARY_PATH"
command_args="$args"
command_user="root:root"

depend() {
  need net
  after logger firewall
  use dns
  after nginx
}

start_pre() {
  checkpath --directory --owner root:root --mode 0755 /run
  checkpath --directory --owner root:root --mode 0755 $data
}
EOF
  chmod 755 "/etc/init.d/$name"
  if command -v rc-update >/dev/null 2>&1; then
    rc-update add "$name" default >/dev/null 2>&1 || true
  fi
  info "installed OpenRC service: /etc/init.d/$name"
}

write_initd_service() {
  local name="$1"
  local data="$2"
  local args="$3"
  cat > "/etc/init.d/$name" <<EOF
#!/bin/sh
### BEGIN INIT INFO
# Provides:          $name
# Required-Start:    \$network \$remote_fs \$local_fs
# Required-Stop:     \$network \$remote_fs \$local_fs
# Default-Start:     2 3 4 5
# Default-Stop:      0 1 6
# Short-Description: $name
### END INIT INFO

NAME="$name"
DAEMON="$BINARY_PATH"
DAEMON_ARGS="$args"
PIDFILE="/var/run/$name.pid"
LOGFILE="/var/log/$name.log"

start() {
  if command -v start-stop-daemon >/dev/null 2>&1; then
    start-stop-daemon -S -b -m -d "$data" -p "\$PIDFILE" -O "\$LOGFILE" -x "\$DAEMON" -- \$DAEMON_ARGS
  else
    cd "$data" || exit 1
    "\$DAEMON" \$DAEMON_ARGS >> "\$LOGFILE" 2>&1 &
    echo \$! > "\$PIDFILE"
  fi
}

stop() {
  if [ -f "\$PIDFILE" ]; then
    PID=\$(cat "\$PIDFILE")
    kill "\$PID" 2>/dev/null || true
    rm -f "\$PIDFILE"
  fi
}

status() {
  if [ -f "\$PIDFILE" ]; then
    PID=\$(cat "\$PIDFILE")
    if kill -0 "\$PID" 2>/dev/null; then
      echo "\$NAME is running"
      return 0
    fi
  fi
  echo "\$NAME is not running"
  return 3
}

case "\$1" in
  start) start ;;
  stop) stop ;;
  restart) stop; sleep 1; start ;;
  status) status ;;
  *) echo "usage: /etc/init.d/$name {start|stop|restart|status}"; exit 1 ;;
esac
EOF
  chmod 755 "/etc/init.d/$name"
  if command -v update-rc.d >/dev/null 2>&1; then
    update-rc.d "$name" defaults >/dev/null 2>&1 || true
  elif command -v chkconfig >/dev/null 2>&1; then
    chkconfig --add "$name" >/dev/null 2>&1 || true
  fi
  info "installed init.d service: /etc/init.d/$name"
}

install_services() {
  if [ "$NO_SERVICE" -eq 1 ] || [ "$SERVICE_TYPE" = none ]; then
    return
  fi
  case "$SERVICE_TYPE" in
    systemd)
      write_systemd_units
      ;;
    openrc)
      if [ "$INSTALL_CONTROLLER" -eq 1 ]; then
        write_openrc_service "$CONTROLLER_SERVICE" "$CONTROLLER_DATA" "--config $CONTROLLER_DATA/app.ini"
      fi
      if [ "$INSTALL_AGENT" -eq 1 ]; then
        write_openrc_service "$AGENT_SERVICE" "$AGENT_DATA" "--config $AGENT_DATA/app.ini agent serve"
      fi
      ;;
    initd)
      if [ "$INSTALL_CONTROLLER" -eq 1 ]; then
        write_initd_service "$CONTROLLER_SERVICE" "$CONTROLLER_DATA" "--config $CONTROLLER_DATA/app.ini"
      fi
      if [ "$INSTALL_AGENT" -eq 1 ]; then
        write_initd_service "$AGENT_SERVICE" "$AGENT_DATA" "--config $AGENT_DATA/app.ini agent serve"
      fi
      ;;
    *)
      die "unsupported service type: $SERVICE_TYPE"
      ;;
  esac
}

start_service() {
  local name="$1"
  if [ "$NO_SERVICE" -eq 1 ] || [ "$NO_START" -eq 1 ] || [ "$SERVICE_TYPE" = none ]; then
    return
  fi
  case "$SERVICE_TYPE" in
    systemd) systemctl start "$name" ;;
    openrc) rc-service "$name" start ;;
    initd) "/etc/init.d/$name" start ;;
  esac
}

restart_service() {
  local name="$1"
  if [ "$NO_SERVICE" -eq 1 ] || [ "$NO_START" -eq 1 ] || [ "$SERVICE_TYPE" = none ]; then
    return
  fi
  case "$SERVICE_TYPE" in
    systemd) systemctl restart "$name" ;;
    openrc) rc-service "$name" restart ;;
    initd) "/etc/init.d/$name" restart ;;
  esac
}

enable_service() {
  local name="$1"
  if [ "$NO_SERVICE" -eq 1 ] || [ "$SERVICE_TYPE" = none ]; then
    return
  fi
  case "$SERVICE_TYPE" in
    systemd) if command -v systemctl >/dev/null 2>&1; then systemctl enable "$name" >/dev/null 2>&1 || true; fi ;;
    openrc) if command -v rc-update >/dev/null 2>&1; then rc-update add "$name" default >/dev/null 2>&1 || true; fi ;;
    initd)
      if command -v update-rc.d >/dev/null 2>&1; then
        update-rc.d "$name" defaults >/dev/null 2>&1 || true
      elif command -v chkconfig >/dev/null 2>&1; then
        chkconfig --add "$name" >/dev/null 2>&1 || true
      fi
      ;;
  esac
}

wait_http() {
  local port="$1"
  local label="$2"
  local i=0
  local code
  while [ "$i" -lt 60 ]; do
    code=$(curl -s --max-time 2 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/healthz" 2>/dev/null || true)
    if [ "$code" = "200" ]; then
      info "$label is healthy on port $port"
      return 0
    fi
    i=$((i + 1))
    sleep 1
  done
  warn "$label did not become healthy on port $port"
  return 1
}

wait_agent_secret() {
  local i=0
  local secret
  while [ "$i" -lt 30 ]; do
    secret=$(ini_value "$AGENT_DATA/app.ini" node Secret)
    if [ -n "$secret" ]; then
      echo "$secret"
      return 0
    fi
    i=$((i + 1))
    sleep 1
  done
  return 1
}

host_ip() {
  local ip
  ip=$(hostname -I 2>/dev/null | awk '{print $1}')
  if [ -z "$ip" ]; then ip=127.0.0.1; fi
  echo "$ip"
}

main() {
  parse_args "$@"
  check_root
  detect_os
  detect_service_type

  install_software curl curl
  install_software tar tar

  if ! command -v nginx >/dev/null 2>&1; then
    if [ "$WITH_NGINX" -eq 1 ]; then
      install_software nginx nginx
    else
      warn "nginx is not installed; install it before using the UI, or rerun with --with-nginx"
    fi
  fi

  download_and_extract
  install_binary

  if [ "$INSTALL_CONTROLLER" -eq 1 ]; then
    write_controller_config
    CONTROLLER_PORT=$(ini_port "$CONTROLLER_DATA/app.ini" server)
    if [ -z "$CONTROLLER_PORT" ]; then CONTROLLER_PORT=9000; fi
  fi
  if [ "$INSTALL_AGENT" -eq 1 ]; then
    write_agent_config
    AGENT_PORT=$(ini_port "$AGENT_DATA/app.ini" server)
    if [ -z "$AGENT_PORT" ]; then AGENT_PORT=9001; fi
    AGENT_NODE_NAME=$(ini_value "$AGENT_DATA/app.ini" node Name)
    if [ -z "$AGENT_NODE_NAME" ]; then AGENT_NODE_NAME=agent; fi
  fi

  install_services

  if [ "$INSTALL_CONTROLLER" -eq 1 ]; then
    enable_service "$CONTROLLER_SERVICE"
    start_service "$CONTROLLER_SERVICE"
    if [ "$NO_SERVICE" -eq 0 ] && [ "$NO_START" -eq 0 ]; then
      wait_http "$CONTROLLER_PORT" "controller"
    fi
  fi

  if [ "$INSTALL_AGENT" -eq 1 ]; then
    enable_service "$AGENT_SERVICE"
    start_service "$AGENT_SERVICE"
    if [ "$NO_SERVICE" -eq 0 ] && [ "$NO_START" -eq 0 ]; then
      wait_http "$AGENT_PORT" "agent"
    fi
  fi

  if [ "$INSTALL_CONTROLLER" -eq 1 ] && [ "$INSTALL_AGENT" -eq 1 ] && [ "$NO_SERVICE" -eq 0 ] && [ "$NO_START" -eq 0 ]; then
    AGENT_SECRET=$(wait_agent_secret)
    if [ -n "$AGENT_SECRET" ]; then
      NODE_URL="http://127.0.0.1:$AGENT_PORT?name=${AGENT_NODE_NAME}&node_secret=$AGENT_SECRET&enabled=true"
      info "registering the agent in the controller: $NODE_URL"
      set_cluster_node "$CONTROLLER_DATA/app.ini" "$NODE_URL"
      restart_service "$CONTROLLER_SERVICE"
      wait_http "$CONTROLLER_PORT" "controller"
    else
      warn "agent node secret was not found; add the agent manually in the controller"
    fi
  fi

  echo
  echo "Installation summary"
  if [ "$INSTALL_CONTROLLER" -eq 1 ]; then
    INSTALL_SECRET=''
    if [ -f "$CONTROLLER_DATA/.install_secret" ]; then
      INSTALL_SECRET=$(cat "$CONTROLLER_DATA/.install_secret" 2>/dev/null || true)
    fi
    echo "  controller: http://$(host_ip):$CONTROLLER_PORT/"
    echo "  data:       $CONTROLLER_DATA"
    if [ -n "$INSTALL_SECRET" ]; then
      echo "  install secret: $INSTALL_SECRET"
    else
      echo "  install secret: not needed or not generated yet"
    fi
  fi
  if [ "$INSTALL_AGENT" -eq 1 ]; then
    AGENT_SECRET=$(ini_value "$AGENT_DATA/app.ini" node Secret)
    echo "  agent:      http://$(host_ip):$AGENT_PORT/"
    echo "  data:       $AGENT_DATA"
    if [ -n "$AGENT_SECRET" ]; then
      echo "  node secret: $AGENT_SECRET"
    else
      echo "  node secret: not generated yet; start the agent and read $AGENT_DATA/app.ini"
    fi
    if [ "$INSTALL_CONTROLLER" -eq 0 ]; then
      echo "  add this node in the controller: URL http://$(host_ip):$AGENT_PORT/ and the node secret above"
    fi
  fi
  if [ "$NO_SERVICE" -eq 1 ]; then
    echo
    echo "  services were not installed (--no-service). Start manually:"
    if [ "$INSTALL_CONTROLLER" -eq 1 ]; then
      echo "    $BINARY_PATH --config $CONTROLLER_DATA/app.ini"
    fi
    if [ "$INSTALL_AGENT" -eq 1 ]; then
      echo "    $BINARY_PATH --config $AGENT_DATA/app.ini agent serve"
    fi
  elif [ "$NO_START" -eq 1 ]; then
    echo "  services were installed but not started (--no-start)."
  fi
  echo
  if [ "$INSTALL_CONTROLLER" -eq 1 ] && [ "$INSTALL_AGENT" -eq 1 ]; then
    echo "Both roles manage the nginx on this host. For production, run the controller"
    echo "on one host and install the agent on every remote host."
  elif [ "$INSTALL_AGENT" -eq 1 ]; then
    echo "The agent manages the nginx on this host. Add it to a controller with the URL"
    echo "and node secret above."
  else
    echo "The controller manages the nginx on this host."
  fi
}

main "$@"
