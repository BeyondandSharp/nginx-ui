# Node DB Integration Environment

Reproducible local/remote environment for validating the per-node database work
described in [docs/guide/node-db-migration-plan.md](../../docs/guide/node-db-migration-plan.md)
section 7. The scripts are intentionally small, idempotent and restricted to
script-owned directories.

The observed baseline for this environment is recorded in
[docs/guide/node-db-integration-baseline.md](../../docs/guide/node-db-integration-baseline.md).

## Layout

| File | Purpose |
| --- | --- |
| `common.sh` | Shared constants (repo root, `dist/`, `data/`) and helpers. Sourced by every script. |
| `build-binaries.sh` | Cross-compiles the linux/amd64 controller (with the `nginx-ui node-db` CLI), headless agent and node-db module; prints size and sha256. |
| `controller-docker.sh` | Runs the controller in local Docker with a bind-mounted data directory and a `/healthz` wait. |
| `deploy-node.sh` | Copies an agent binary plus a minimal `agent.ini` to `root@192.168.2.30`, starts it with a PID file, and supports stop/logs/status/restart. |
| `node-db-smoke.sh` | Real `nginx-ui node-db` lifecycle smoke test: init/migrate/status/backup/verify/restore/status, locally or with `docker exec` in the controller container. |
| `remote-node-db-smoke.sh` | Deploys the static node-db module to the integration node and drives db.init/db.migrate/db.status/db.backup/db.verify/db.restore over stdin JSON. |
| `seed-controller-db.sh` | Starts/stops the controller container once, then seeds the legacy controller rows used by the migration checks. |
| `migration-smoke.sh` | Local export/import leg: deterministic export check, import twice, verify-import twice. |
| `remote-migration-smoke.sh` | Remote module leg: nginx.import/nginx.verify/certs.import/certs.verify, idempotent re-import, secrets-variant import and plaintext-key check. |
| `.gitignore` | Keeps `dist/`, `data/`, logs and PID files out of git. |

Generated paths (never committed):

- `scripts/node-db/dist/` - build artifacts.
- `scripts/node-db/data/` - local controller data dir and smoke-test data.

## Prerequisites

- Docker daemon reachable (verified with Docker 29.9.3). No containers or images
  are required up front; the scripts pull `debian:bookworm-slim` on first use.
- Passwordless SSH to the integration node, default `root@192.168.2.30`.
- The remote host is x86_64 Linux with nginx installed and `netstat` (or
  `lsof`). The current Alpine host has no `ss`, so the scripts fall back to
  `netstat`.
- The cached Go toolchain at
  `/root/.go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.3.linux-amd64/bin`.
  The scripts set `GOTOOLCHAIN=local` and `GOWORK=off` explicitly.
- `gcc` on the build host (the controller links the CGO SQLite driver).
- `curl`, `sha256sum`, `scp`, `file`, `stat` on the build host.

Important: the remote host already runs an nginx-ui agent on port 9001 from
`/etc/nginx-ui-agent` with data in `/var/lib/nginx-ui-agent`. The scripts here
never read or write those paths. They use a dedicated directory
(`/opt/nginx-ui-test`) and a high port (`19091`) so both agents can coexist.

## Build artifacts

```bash
cd scripts/node-db
./build-binaries.sh                 # controller + agent + node-db module
./build-binaries.sh --controller-only
./build-binaries.sh --agent-only
./build-binaries.sh --module-only
./build-binaries.sh --no-module
./build-binaries.sh --clean         # removes only scripts/node-db/dist
```

Exact commands used by the script (run from the repository root):

```bash
# Controller: CGO is required by mattn/go-sqlite3.
CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
  -trimpath -tags=unembed \
  -ldflags "-s -w -X main.version=$VERSION" \
  -o scripts/node-db/dist/nginx-ui-linux-amd64 .

# Agent: must be CGO-free and statically linked for musl hosts such as Alpine.
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
  -trimpath -tags=unembed,agent \
  -ldflags "-s -w -X main.version=$VERSION" \
  -o scripts/node-db/dist/nginx-ui-agent-linux-amd64 ./cmd/agent

# Node-db module: static JSON-lines node artifact for hosts that cannot run the
# glibc controller (the Alpine integration node).
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
  -trimpath -tags=unembed -ldflags "-s -w" \
  -o scripts/node-db/dist/nginx-nodedb-module-linux-amd64 ./cmd/nginx-nodedb-module
```

`VERSION` defaults to `git describe --tags --always --dirty`. The script
verifies that the agent is statically linked and runs
`.github/scripts/check-agent-size.sh` (12 MiB cap; the current build is about
9.0 MiB). Set `SKIP_SIZE_GUARD=1` only for experiments.

The `unembed` tag builds the controller without embedded frontend assets: the
HTTP API and `/healthz` work, the web UI does not. That is sufficient for
integration tests and keeps the build fast.

## Local controller in Docker

```bash
cd scripts/node-db
./controller-docker.sh up          # build if needed, pull base image, start, wait for health
./controller-docker.sh status      # exits 0 only when container + /healthz are healthy
./controller-docker.sh health
./controller-docker.sh logs --lines 50
./controller-docker.sh logs --follow
./controller-docker.sh stop        # stops and removes the container, keeps the image
```

What `up` does:

1. Ensures the controller binary exists (builds it with
   `build-binaries.sh --controller-only` unless `--no-build` is given).
2. Creates `scripts/node-db/data/controller/` and writes a minimal `app.ini`
   only when none exists. Never overwrites an existing config.
3. Publishes `127.0.0.1:19090` to the container port from `app.ini` and waits
   for `http://127.0.0.1:19090/healthz` (90 second budget, `--timeout` to
   change).
4. Prints the URL, data directory and layout. Re-running `up` is a no-op while
   the controller is healthy.

Data directory layout (the SQLite driver puts the database next to `app.ini`):

```text
scripts/node-db/data/controller/
  app.ini            controller configuration (port, database name)
  database.db        controller SQLite database
  .install_secret    generated by the controller on first boot
  nginx-ui.sock      risefront handover socket
  node-db/<node-key>/node.db  node database created by node-db-smoke.sh
  node-db-backups/            timestamped backups and manifests
```

### Image choice

The container runs the plain `debian:bookworm-slim` base image and bind-mounts
the locally built controller binary read-only. This is deliberate:

- The repository `Dockerfile` pulls `nginx:latest`, installs packages and
  s6-overlay from the network, and copies the 751 MiB bundled module tree. That
  is unnecessary for an integration loop and dominates build time.
- Alpine cannot run this controller artifact: the controller links the CGO
  SQLite driver against glibc while Alpine ships musl.

The release image can still be built separately with `docker build .` when a
release-shaped image is required. The plain base keeps the loop fast and
reproducible while running the exact same linux/amd64 binary that the Dockerfile
would copy.

## Remote node

```bash
cd scripts/node-db
./deploy-node.sh deploy     # stop, copy binary, write config if missing, start, wait for health
./deploy-node.sh status     # exits 0 only when the PID file is valid and health is 200
./deploy-node.sh logs --lines 100
./deploy-node.sh logs --follow
./deploy-node.sh restart
./deploy-node.sh stop
```

Options: `--remote USER@HOST`, `--dir PATH`, `--port N`, `--binary PATH`,
`--secret VALUE`, `--force-config`, `--no-build`, `--timeout SECONDS`.
Environment equivalents: `REMOTE`, `REMOTE_DIR`, `PORT`, `BIN`,
`BOOTSTRAP_SECRET`, `TIMEOUT`, `HEALTH_URL`.

Remote layout (default):

```text
/opt/nginx-ui-test/
  bin/nginx-ui-agent     deployed binary (sha256 verified after copy)
  etc/agent.ini          test-only configuration (mode 0600)
  data/                  agent data dir (mode 0700):
                           agent.db, instance, modules/
                           module-data/<node-key>/node.db for the node-db module
  log/agent.log          agent log (append)
  run/agent.pid          PID file
```

Behaviour and safety:

- The agent runs as a plain background process
  (`setsid nohup ./bin/nginx-ui-agent --config ./etc/agent.ini`) with a PID
  file; no systemd unit is installed.
- `deploy` stops an existing instance before replacing the binary, copies to
  `nginx-ui-agent.new`, compares sha256, then atomically renames.
- `stop` only kills the PID in `run/agent.pid` after verifying that
  `/proc/<pid>/exe` is `<dir>/bin/nginx-ui-agent`.
- The port is checked with `netstat`/`lsof` before binding. The remote has no
  `ss`; `/proc/net/tcp` was also inspected during the baseline.
- `/etc/nginx` is never written. The generated `agent.ini` only points the
  agent at the standard nginx paths; the agent does not touch them unless the
  controller asks it to.
- Generated `agent.ini` is test-only: plaintext HTTP on a non-loopback address
  needs `[agent] allow_insecure = true`, and the bootstrap secret is a known
  test value. Never reuse it in production.

## Node database smoke test (real CLI)

The `nginx-ui node-db` CLI is part of the linux/amd64 controller build. It
provides `init`, `migrate`, `status`, `backup`, `restore` and `verify`;
`--node-key` accepts `--node` as an alias, and `--key-file` optionally enables
sealed values.

```bash
cd scripts/node-db

# Host mode: locally built controller binary against a local data dir.
./node-db-smoke.sh --reset

# Container mode: run the CLI inside the running controller container against
# the bind-mounted controller data dir (/data).
./controller-docker.sh up
./node-db-smoke.sh --container nginx-ui-node-db-controller --reset
```

The sequence is init (or migrate when the database already exists) -> migrate ->
status -> backup -> verify (backup and live database) -> restore -> status.
Every step must exit 0 and return JSON with `"ok": true`; the script prints the
JSON responses, file modes, sizes, sha256 values and the backup manifest.
Backups use a fresh UTC timestamped name because the CLI refuses an existing
destination.

Options: `--container NAME`, `--container-data-dir DIR` (default `/data`),
`--data-dir DIR`, `--node-key KEY` (default `0`), `--key-file FILE`,
`--backup-dir DIR`, `--reset`, `--allow-live-journal`, `--no-build`.
`--reset` only removes `<data-dir>/node-db/<node-key>`, and this script
restricts the node key to `[A-Za-z0-9._-]`.

## Remote node database check (module)

The controller binary is CGO/glibc and does not run on the Alpine test node, so
the node-side check deploys the static `nginx-nodedb-module` binary and drives
it over the JSON-lines node module protocol:

```bash
cd scripts/node-db
./remote-node-db-smoke.sh run --reset   # node key 7 under /opt/nginx-ui-test
```

It deploys `bin/nginx-nodedb-module` plus a wrapper that exports
`NGINX_UI_NODE_DB_ROOT`, `NGINX_UI_NODE_KEY` and `NGINX_UI_NODE_DB_KEY`, then
runs `db.init` -> `db.migrate` -> `db.status` -> `db.backup` -> `db.verify`
-> `db.restore` -> `db.status`. Layout under `/opt/nginx-ui-test`:

```text
module-data/<node-key>/node.db   node database (0600), directory 0700
backups/node.db.<utc>.backup     backup plus .manifest.json
bin/nginx-nodedb-module          static module binary
bin/run-nodedb-module            wrapper with the node-db environment
etc/node-db.key                  base64 sealer key (0600)
etc/node-key                     node key file (0600)
```

The module reports failures as `{"ok":false,"error":"..."}` with exit status 0,
so the script validates the JSON body, not only the exit code. The existing
agent on port 9001 and its directories are never touched.

Note: the node module host currently exports `NGINX_UI_MODULE_DATA_DIR` per
module, not `NGINX_UI_NODE_DB_ROOT`. The generated wrapper supplies the
required environment explicitly; wiring the module manifest to set it is
follow-up work recorded in the baseline report.

## Legacy controller migration checks

The node-db CLI also provides `export`, `import` and `verify-import`; the node
module provides `nginx.import`, `nginx.verify`, `certs.import` and
`certs.verify` for the same `node-db-export/v1` archives. Three scripts cover
the end-to-end path:

```bash
cd scripts/node-db
./build-binaries.sh
./seed-controller-db.sh          # controller container up + stop, then seed
./migration-smoke.sh local       # exports, deterministic check, import/verify twice
./remote-migration-smoke.sh run --reset   # module actions on the integration node
```

`seed-controller-db.sh` seeds namespace 1 (`node-db-test`, sync `[7]`),
site 1 (`conf.d/synced-node7.conf`, sync `[7]`), site 2
(`conf.d/local-only.conf`, no sync), access list 1 with two allow rules,
upstream config 1 (`192.0.2.10:19091`) and certificate 1 (metadata only,
`resource` NULL, sync `[7]`). The seed is idempotent.

`migration-smoke.sh local` writes four archives below `data/exports` with mode
0600: `node7-metadata.json` and `node7-metadata-2.json` (strict node-7 export,
one site and one certificate), `node7-local.json` (with `--include-local`: two
sites, access list, upstream config, certificate) and `node7-secrets.json`
(`--with-secrets`). It proves the manifest, uids and per-record hashes are
identical across the two strict exports (only `metadata.created_at` and the
archive sha256 differ), then imports `node7-local.json` into
`data/import-local/node-db/7/node.db` twice and runs `verify-import` after
each import. The sealer key is `data/keys/node7-sealer` (32 raw bytes, mode
0600, created once).

`remote-migration-smoke.sh run --reset` copies the metadata-only archive and
the static module to `/opt/nginx-ui-test/migration`, drives
`nginx.import` -> `nginx.verify` -> `certs.import` -> `certs.verify` ->
idempotent re-imports -> `certs.import` of the with-secrets archive ->
`db.status`, greps the remote node database for `PRIVATE KEY`/`BEGIN`
markers (the seeded certificate has no material, so none must appear) and
repeats `verify-import` locally. The with-secrets archive is deleted locally
and remotely afterwards unless `--keep-secrets` is given.

Remote layout:

```text
/opt/nginx-ui-test/migration/
  bin/nginx-nodedb-module       static module binary
  bin/run-migration-module      wrapper with the node-db environment
  etc/node-db-sealer            base64 sealer key (0600)
  etc/node-key                  node key file (0600)
  archives/node7-local.json     metadata-only archive (0600)
  module-data/7/node.db         node database (0600)
```

Options: `migration-smoke.sh` accepts `--data-dir`, `--node-key`,
`--out-dir`, `--import-data-dir`, `--key-file`, `--keep`, `--no-build`.
`remote-migration-smoke.sh` accepts `--remote`, `--dir`, `--node-key`,
`--archive`, `--secrets-archive`, `--binary`, `--local-data-dir`,
`--reset`, `--keep-secrets`, `--no-build`.

## Cleanup

```bash
# Local controller
scripts/node-db/controller-docker.sh stop
docker image rm debian:bookworm-slim          # optional, shared with other work

# Remote agent
scripts/node-db/deploy-node.sh stop
# Remote node-db module data (dedicated paths only)
ssh root@192.168.2.30 'rm -rf /opt/nginx-ui-test/module-data/7; rm -f /opt/nginx-ui-test/backups/node.db.*.backup /opt/nginx-ui-test/backups/node.db.*.backup.manifest.json'
# Dedicated directory only; never point this at /etc, /var or /root.
ssh root@192.168.2.30 'rm -rf /opt/nginx-ui-test'

# Remote migration check data (dedicated directory only)
ssh root@192.168.2.30 'rm -rf /opt/nginx-ui-test/migration'

# Local generated files (script-owned)
rm -rf scripts/node-db/dist scripts/node-db/data
```

Stop the controller and the remote agent before deleting their data
directories. The scripts never remove images, volumes or directories on their
own; all cleanup is explicit.

## Safety notes

- Never delete outside `scripts/node-db/dist`, `scripts/node-db/data` and the
  dedicated remote directory (default `/opt/nginx-ui-test`). The scripts
  enforce this for `--reset` and refuse system directories as `--dir`.
- Never modify or remove `/etc/nginx`, `/etc/nginx-ui-agent` or
  `/var/lib/nginx-ui-agent` on the remote host. A production-like agent is
  already running there on port 9001.
- The integration port is high (`19091`) and checked before binding; the local
  controller uses `19090` on loopback only.
- `controller-docker.sh up` replaces only the container named
  `nginx-ui-node-db-controller`; `stop` removes that container and keeps the
  base image.
- `deploy-node.sh` writes only below `--dir`; the only remote deletions are the
  stale PID file and the temporary `nginx-ui-agent.new` file inside that
  directory.
- `remote-node-db-smoke.sh` writes only below `--dir`; its `--reset` removes
  only `<dir>/module-data/<node-key>`, and the node key is restricted to
  `[A-Za-z0-9._-]` by the script.
- `seed-controller-db.sh` stops the controller container before it edits
  `database.db`; do not point it at a controller database you care about.
- `migration-smoke.sh` and `remote-migration-smoke.sh` only write below
  `scripts/node-db/data` and the dedicated remote migration directory. The
  with-secrets archive contains plaintext certificate material when the
  controller records have material; it is mode 0600 and is removed after the
  remote run by default.
- Test secrets are not production secrets. Do not expose the agent port
  publicly and do not reuse the generated config in production.
- Never commit `dist/`, `data/`, logs or PID files; they are gitignored.

## Troubleshooting

| Symptom | Action |
| --- | --- |
| `docker daemon is not reachable` | Start Docker; re-run `docker info`. |
| `host port 19090 is already in use` | Pass `--port`; check `ss -lntp`. |
| Controller unhealthy | `./controller-docker.sh logs`; the data dir is left for inspection. |
| `cannot ssh to ...` | Check `ssh root@192.168.2.30 true` and the key. |
| Remote port in use | `./deploy-node.sh deploy --port 19092`; re-check `netstat -lntp`. |
| Agent fails to start | `./deploy-node.sh logs`; check the `agent.ini` paths and the data dir mode. |
| Agent health 000 | Confirm the port is open (`netstat`) and the process is alive (`status`). |
| Agent size guard fails | Rebuild with `CGO_ENABLED=0 -tags=unembed,agent`; keep the 12 MiB cap. |
| `No space left on device` while linking | `/tmp` is a 16 GiB tmpfs shared with parallel agents. Export `TMPDIR=/cache/nginx-ui-go-tmp` (disk-backed) before full `go build ./...` or test runs; `GOCACHE` already lives on `/cache`. |
| `node-db init` fails with "database already exists" | The CLI `init` refuses to adopt an existing file; use `migrate` or `--reset` in the smoke script. |
| `node-db backup` fails with an existing destination | Backups refuse to overwrite; the smoke script uses a UTC-timestamped name. |
| `NGINX_UI_NODE_DB_ROOT is required` from the module | Run it through `remote-node-db-smoke.sh` or `remote-migration-smoke.sh` (they generate a wrapper with the node-db environment) or export the three variables yourself. |
| Module returns `{"ok":false}` with exit 0 | The JSON-lines protocol reports errors in the body; check the `error` field. |
| `node-db export: provide exactly one of --config or --database` | Pass one source only; `--with-secrets` additionally requires `--config`. |
| `node-db export` fails because the archive exists | Archives are never overwritten; the script removes its own archive before exporting. |
| `node-db export` rejects the node key | `export` requires a non-negative decimal controller node id (for example `7`). |
| `verify-import` exits non-zero | A table count, aggregate hash or certificate file fingerprint differed; read the per-table `missing`/`extra`/`mismatched` lists in the JSON report. |
| With-secrets import reports `imported=0` | The seeded certificate is metadata only (`resource` NULL), so the archive carries no material; the same result appears for a controller without certificate material. |
| Certificate files show `status: absent` but `ok: true` | The archive records paths that do not exist on this node; `absent` is informational while the stored fingerprint is empty. |
| Version contains `-dirty` | Expected in this worktree; unrelated uncommitted changes exist. |
