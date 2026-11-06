# Headless Core Node

A headless core is the same binary as a full node, built without the database
and the web UI. It embeds the runtime core, exposes a small authenticated API,
and executes the modules installed on it. A full node runs the same core and
the same modules; the only difference is the build profile.

## Architecture

```text
Browser -> Controller (nginx-ui) --signed HTTPS--> Agent (nginx-ui-agent)
                                                        |
                                                        v
                                              nginx + conf/cert/log files
```

- **Full core**: owns the database, the web UI, certificate issuance, log
  indexing and the synchronization plan.
- **Headless core**: a small binary. It verifies Ed25519-signed requests, pairs
  controllers, enforces limits, and runs its modules.
- **Runtime core**: a library inside the agent. It owns local nginx control,
  allowlisted file transactions, bounded log reads, and host metrics. It has no
  database and no UI.

The controller is the source of truth. A runtime node is a deployment target:
the controller renders its pages and sends the resulting file/nginx operations
to the agent.

## Build

```bash
GOWORK=off go build -trimpath -tags=unembed \
  -ldflags "-s -w -X main.version=$(git describe --tags --always)" \
  -o nginx-ui-agent ./cmd/agent
```

The binary is statically linked (`CGO_ENABLED=0` is sufficient). It contains no
frontend assets and no controller dependencies.

## Install on the nginx host

1. Copy `nginx-ui-agent` to `/usr/local/bin/` and `agent.example.ini` to
   `/etc/nginx-ui-agent/agent.ini`.
2. Set `[node] bootstrap_secret` to a long random value. The controller uses it
   once for pairing; it is not used for operational requests afterwards.
3. Configure TLS (`[tls] cert_file/key_file`) or put the agent behind a TLS
   reverse proxy. Plaintext is accepted only on a loopback address unless
   `[agent] allow_insecure = true`.
4. Run the agent as root (or with the permissions needed to write the nginx
   configuration and signal nginx):

   ```ini
   # /etc/systemd/system/nginx-ui-agent.service
   [Unit]
   Description=Nginx UI Agent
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

1. In the controller, open **Nodes** and add a node with:
   - URL: `https://nginx-host:9001`
   - Kind: `runtime`
   - Legacy secret: the same `bootstrap_secret` from the agent.
2. Enable the node. The controller's relationship maintenance pairs the node,
   after which operational requests use the Ed25519 credential.
3. Confirm the node appears online in the dashboard. `GET /agent/v1/info`
   returns the agent/runtime versions and the directory layout the controller
   uses to build operations.

## What a runtime node supports

| Feature | Runtime node |
| --- | --- |
| Dashboard metrics and node status | Yes (agent polling) |
| Sites, streams, snippets, access lists | Yes (controller edits, agent applies) |
| Configuration files | Yes |
| Certificate deployment | Yes (issuance stays on the controller) |
| nginx test / reload / restart / status / modules | Yes |
| Raw log page | Yes (agent reads the allowlisted file) |
| Terminal | Yes (module) |
| Log search and analytics | Limited (raw reads only) |
| MCP, LLM, node-local settings, backup, self-upgrade | No |
| Runtime editor while the agent is offline | No |

Unsupported pages are hidden by the controller and rejected with
`capability_unsupported` if requested directly.

## Security

- Requests are signed with the controller's Ed25519 credential; the wire format
  is the same as a full peer (`Signature-Input`/`Signature`, 60 second lifetime,
  2 minute replay window).
- The bootstrap secret is accepted only by the pairing endpoint. After pairing,
  operational endpoints require a paired credential.
- The agent only applies allowlisted paths (nginx config, certificate, log and
  maintenance directories). Symlinks are resolved before containment checks.
- There is no shell execution. nginx is invoked with fixed argv (`-t`,
  `-s reload`, `-s stop`, start).
- The journal in the data directory records recent applies (path, SHA-256, time)
  for drift checks and troubleshooting.

## Limitations

- The agent must share the file and process namespace with nginx. In a container
  deployment, mount the same configuration/log directories and use a shared PID
  namespace (`pid: host` for a sidecar, or run the agent in the nginx container).
- Log indexing requires a full Nginx UI peer. Runtime nodes expose raw log
  pages only.
- The maintenance page served by nginx must point at the controller's
  maintenance endpoint when the runtime node is used for maintenance mode.
- TLS verification follows the controller's `[http] insecure_skip_verify`
  setting. Use a proper certificate or a private CA in production.

## Troubleshooting

- **Pairing fails**: confirm the URL is reachable, the node is enabled, and the
  bootstrap secret matches. Check the controller's node auth upgrade status and
  the agent log for `pairing rejected`.
- **Operations fail with `path_not_allowed`**: add the directory to `[nginx]
  log_dirs` or `[nginx] cert_dirs`, or set the correct `config_dir`.
- **`nginx_test_failed`**: the agent restored the previous files. The response
  contains the `nginx -t` output.
- **Clock skew**: the controller and agent clocks must be within one minute.
