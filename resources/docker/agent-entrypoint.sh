#!/bin/sh
# Entry point of the remote-agent image.
#
# The agent is paired with the controller through the app.ini the operator
# mounts. A missing file is a configuration mistake, so report it once instead
# of letting s6 respawn the agent until the log is unreadable.
set -eu

# A bind-mounted /etc/nginx starts empty and would hide the image's own
# configuration. Seed it from the template exactly like the full image's
# init-config does, so the operator can persist sites and certificates in a
# volume without preparing the directory first.
if [ -z "$(ls -A /etc/nginx 2>/dev/null)" ]; then
    cp -rp /usr/local/etc/nginx/. /etc/nginx/
    echo "[agent] initialized /etc/nginx from the image template"
fi

if [ ! -f /etc/nginx-ui/app.ini ]; then
    cat >&2 <<'EOF'
[agent] /etc/nginx-ui/app.ini is missing.

Mount a directory at /etc/nginx-ui that contains this node's app.ini:

  [server]
  Port = 9000

  [node]
  Name = <node name>
  Secret = <node secret from the controller>

Add the node in the controller under Settings > Nodes and copy its name and
secret. The agent writes the sites it receives into /etc/nginx and keeps the
matching certificates and its state under /etc/nginx-ui.
EOF
    exit 1
fi

exec /init
