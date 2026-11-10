# Headless Node (Execution Shell + Modules)

The node binary is the same source tree as a full node, built without the
database and the web UI. It is an **execution shell plus a module host**: the
controller drives it through authenticated primitives, and the node's features
are composed from modules installed on it. A full core runs the same core and
module host; the difference is the build profile and the role.

## Architecture

```text
Browser -> full core (nginx-ui) --signed HTTPS--> execution shell (nginx-ui-agent)
                                                          |
                                                          v
                                                nginx + conf/cert/log files
```

- **Full core**: owns the records, the web UI and the central services
  (authentication, settings, deployment targets, log indexing).
- **Execution shell**: verifies Ed25519-signed requests, pairs with a full
  core, enforces limits, applies file/nginx primitives and hosts the modules
  that provide node-side features (files, metrics, logs, terminal, ACME, DNS,
  self-check, reboot). Basic nginx control stays in the core. It keeps a small local store for applied state and local inventory,
  not a copy of the controller's records.
- **Runtime core**: the library behind the shell. It owns local nginx control
  primitives, allowlisted file transactions, bounded log reads and host
  metrics. It has no UI and no controller database.

A full core is the source of truth for the nodes it manages. It renders the
pages and sends the resulting file/nginx operations to each node.

## Design target and non-goals

The target is an **execution shell with a module host**, not a second
controller:

- controller owns site, stream, snippet, access-list, certificate, namespace and
  deployment records;
- the shell exposes authenticated primitives (allowlisted file
  read/write/rename/remove/symlink, `nginx -t`, reload, restart, status, bounded
  log reads, host metrics) **and** hosts the modules built on top of them;
- a feature is a combination of core primitives and modules: site deployment
  uses the core apply/nginx-control primitives (optionally the files module for
  the file page), while metrics, raw logs, terminal, node-side ACME, DNS checks,
  self-check and reboot are provided by their respective modules;
- the module host is **always available**; there is no configuration switch to
  disable it. The core apply endpoint remains available when no module is
  installed, so site editing never depends on the files module;
- the shell keeps no controller database, no UI, no navigation and no
  authoring logic; it does keep a small local store for execution state and
  local inventory (see below);
- there is **no bidirectional sync**. The controller pushes desired state; the
  shell applies it and records the applied version/hash. Adopting a
  pre-existing file on a node is an explicit one-time import, not continuous
  synchronization;
- a node-local record never flows back automatically. This mirrors the
  original Nginx UI, where the cluster replicates content outward and peers
  keep their own state.

## Module responsibilities

The shell primitives are the transport; modules are the features. A module may
call the primitives, but it must not bypass them to write arbitrary paths or to
run nginx directly.

| Module | Provides | Uses |
| --- | --- | --- |
| `files` | file page actions and allowlisted file reads/writes with nginx test/reload | apply endpoint, allowlisted roots |
| `metrics-collect` | richer metrics via stub_status and proxy targets | bounded host/nginx reads |
| `log-display` | raw log listing and tailing | bounded log readers |
| `terminal-node` | interactive shell sessions | explicit terminal session API |
| `acme-node` | node-side ACME issuance | node-side challenge material |
| `dns-node` | DNS resolution and TXT propagation checks | node DNS resolver |
| `selfcheck-node` | runtime node self-check tasks | shell primitives |
| `nginx-reboot` | host reboot action | explicit reboot permission |

Nginx test, reload, restart and status are **core primitives**, not a module.
The core also exposes apply, read/stat/list, inventory, log read/tail, pairing
and host metrics without any module installed.

The controller installs and signs modules; the shell verifies the signed
artifact, runs it with the agent's privileges and exposes only the declared
module actions. Disabling a module removes its feature from the node without
changing the controller records; the core apply endpoint stays available for
compatibility and diagnostics, not as a substitute for the feature modules.

## What the local store holds

The shell's local store is deliberately small. It is not the controller schema
and it is never merged back automatically.

| Data | Purpose |
| --- | --- |
| Instance identity, trusted controller keys | Pairing and signed-request verification |
| Applied-file journal: path, SHA-256, mode, time | Idempotency, drift detection, troubleshooting |
| Local inventory: site/stream/snippet/access-list candidates and certificate metadata | Lets the controller offer an explicit import of files that already exist on the host |
| Apply results and last known controller revision per resource | Avoid re-applying the same content and report what is current |

It does **not** hold users, sessions, controller settings, logs, the controller
database or a replicated copy of controller records.

## How the controller edits a node

1. The controller renders or edits the desired file content.
2. It sends a plan of primitive file operations plus optional
   `test`/`reload` flags.
3. The shell resolves symlinks, checks the allowlisted roots, writes the files
   transactionally, runs `nginx -t` when asked and reloads nginx when asked.
4. The result (changed paths, test output, journal entry) goes back to the
   controller.

The shell never decides what a site is, which node a site belongs to, or what
the list page should show. Those decisions stay in the controller database.

## Build

```bash
GOWORK=off go build -trimpath -tags=unembed,agent \
  -ldflags "-s -w -X main.version=$(git describe --tags --always)" \
  -o nginx-ui-agent ./cmd/agent
```

The binary is the headless profile. It is statically linked
(`CGO_ENABLED=0` is sufficient), contains no frontend assets and no controller
dependencies. The `agent` build tag selects the Gin-free shared helpers, so a
current linux/amd64 build is about 9.5 MB and uses roughly 10 MB of RSS.

## Install on the nginx host

1. Copy `nginx-ui-agent` to `/usr/local/bin/` and `agent.example.ini` to
   `/etc/nginx-ui-agent/agent.ini`.
2. Set `[node] bootstrap_secret` to a long random value. The full core uses it
   once for pairing; it is not used for operational requests afterwards.
   The module host is always available; install modules from the controller
   whenever a node feature needs one.
3. Configure TLS (`[tls] cert_file/key_file`) or put the node behind a TLS
   reverse proxy. Plaintext is accepted only on a loopback address unless
   `[agent] allow_insecure = true`.
4. Run it as root (or with the permissions needed to write the nginx
   configuration and signal nginx):

   ```ini
   # /etc/systemd/system/nginx-ui-agent.service
   [Unit]
   Description=Nginx UI Headless Core
   After=network-online.target nginx.service

   [Service]
   ExecStart=/usr/local/bin/nginx-ui-agent --config /etc/nginx-ui-agent/agent.ini
   Restart=on-failure
   RestartSec=5

   [Install]
   WantedBy=multi-user.target
   ```

   ```bash
   systemctl daemon-reload
   systemctl enable --now nginx-ui-agent
   ```

## Register the node

1. In the full core, open **Nodes** and add a node with:
   - URL: `https://nginx-host:9001`
   - Kind: `runtime`
   - Legacy secret: the same `bootstrap_secret` from the node.
2. Enable the node. The full core's relationship maintenance pairs it, after
   which operational requests use the Ed25519 credential.
3. Confirm the node appears online in the dashboard. `GET /agent/v1/info`
   returns the versions and the directory layout the full core uses to build
   operations.

## What a node supports

| Feature | Modules that provide it |
| --- | --- |
| Sites, streams, snippets, access lists | core apply + nginx control; the controller edits |
| Configuration files | core apply/read/stat/list; `files` adds the file page |
| Certificate deployment | core apply with the controller pushing the pair |
| nginx test / reload / restart / status | core primitives |
| Dashboard metrics and node status | core status; `metrics-collect` adds richer collection |
| Certificate issuance on the node | `acme-node` |
| DNS checks on the node | `dns-node` |
| Node self-check tasks | `selfcheck-node` |
| Host reboot action | `nginx-reboot` |
| Raw log page | `log-display` |
| Terminal | `terminal-node` |
| Log search and analytics | No (controller-side only) |
| MCP, LLM, node-local settings, backup, self-upgrade | No |
| Runtime editor while the node is offline | No |

Unsupported pages are hidden by the full core and rejected with
`capability_unsupported` if requested directly.

Modules are installed on demand from the full core's artifact directory, or
from the module manager. Disabling a module keeps its artifact; uninstalling
removes it and its data directory. With no modules installed the node still
serves the core primitives, including apply and nginx control.

## Security

- Requests are signed with the full core's Ed25519 credential; the wire format
  is the same as a full peer (`Signature-Input`/`Signature`, 60 second lifetime,
  2 minute replay window).
- The bootstrap secret is accepted only by the pairing endpoint. After pairing,
  operational endpoints require a paired credential.
- The node only applies allowlisted paths (nginx config, certificate, log and
  maintenance directories). Symlinks are resolved before containment checks.
- The node core has no shell execution. nginx is invoked with fixed argv
  (`-t`, `-s reload`, `-s stop`, start). The optional terminal module runs a
  shell as a module, with the node's privileges.
- Module actions are checked against the manifest's permissions. A sensitive
  action needs the `secrets` permission and is audited.
- The journal in the data directory records recent applies (path, SHA-256, time)
  for drift checks and troubleshooting.

## Limitations

- The node must share the file and process namespace with nginx. In a container
  deployment, mount the same configuration/log directories and use a shared PID
  namespace (`pid: host` for a sidecar, or run the node in the nginx container).
- Log indexing, search and analytics require a full core. A headless node
  exposes raw log pages and basic reads.
- The maintenance page served by nginx must point at the full core's
  maintenance endpoint when the node is used for maintenance mode.
- TLS verification follows the full core's `[http] insecure_skip_verify`
  setting. Use a proper certificate or a private CA in production.

## Troubleshooting

- **Pairing fails**: confirm the URL is reachable, the node is enabled, and the
  bootstrap secret matches. Check the full core's node auth upgrade status and
  the node log for `pairing rejected`.
- **Operations fail with `path_not_allowed`**: add the directory to `[nginx]
  log_dirs` or `[nginx] cert_dirs`, or set the correct `config_dir`.
- **`nginx_test_failed`**: the node restored the previous files. The response
  contains the `nginx -t` output.
- **A module page is empty**: confirm the module is installed and enabled on
  the node and declares the `http` permission.
- **Clock skew**: the full core and the node clocks must be within one minute.
