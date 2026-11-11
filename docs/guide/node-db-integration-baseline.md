# Node DB Integration Baseline

Observed baseline for the integration environment used by the per-node database
work ([node-db-migration-plan.md](./node-db-migration-plan.md), section 7).

- Date: 2026-11-11, 02:33-02:45 Asia/Shanghai (UTC+8)
- Worktree: `/root/nginx-ui/.agents/worktrees/core-unification`
- Branch: `core-unification`
- Commit: `f50f7859ed769f5f5660c7b27a29a3051bbf579d`
- Environment scripts: [scripts/node-db/README.md](../../scripts/node-db/README.md)
- Result: controller Docker environment, remote node access, agent
  deployment, the real `nginx-ui node-db` lifecycle and the node-db module
  protocol all verified (see sections 12 and 13). No container and no process
  was left running at the end.

## 1. Scope

The baseline covers:

1. local Docker availability and the controller image choice;
2. cross-compilation of the linux/amd64 controller and the CGO-free agent;
3. the remote node facts: ssh access, architecture, nginx presence, data dirs,
   permissions and listening ports;
4. the remote agent deployment path (copy, configure, start, health, stop);
5. the `nginx-ui node-db` lifecycle, the node-db module protocol and the
   legacy export/import/verify-import checks;
6. the build baseline command and its result.

It does not change Go sources, `go.mod`, `go.sum` or any other documentation.

## 2. Local environment

| Item | Observed |
| --- | --- |
| Docker client/server | 29.9.3 (Docker Engine - Community, containerd v2.4.2), API 1.56 |
| Initial containers | none (no running or stopped containers) |
| Initial images | none; the scripts pull `debian:bookworm-slim` on first use |
| Base image used | `debian:bookworm-slim` (`sha256:734a72b3d614...`, 116 MB) |
| Go toolchain | go1.27.3 linux/amd64 from the cached module toolchain; `GOTOOLCHAIN=local`, `GOWORK=off` |
| C toolchain | gcc (Debian 14.2.0-19) 14.2.0, required by the controller CGO link |
| Host | Linux x86_64, 4 vCPU, 16 GiB RAM, 126 GiB root filesystem (80 GiB free) |
| Go cache | `GOCACHE=/cache/go` (disk-backed) |
| Build temp | `/tmp` is a 16 GiB tmpfs shared with parallel agents; see section 8 |

## 3. Build artifacts

Command:

```bash
cd scripts/node-db
./build-binaries.sh
```

The script sets the cached toolchain on `PATH`, then runs:

```bash
# controller (CGO required by mattn/go-sqlite3)
CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
  -trimpath -tags=unembed \
  -ldflags "-s -w -X main.version=$VERSION" \
  -o scripts/node-db/dist/nginx-ui-linux-amd64 .

# agent (must be CGO-free, statically linked, below the 12 MiB cap)
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
  -trimpath -tags=unembed,agent \
  -ldflags "-s -w -X main.version=$VERSION" \
  -o scripts/node-db/dist/nginx-ui-agent-linux-amd64 ./cmd/agent
```

Observed output (version `v2.9.5-284-gf50f7859-dirty`; the worktree has
unrelated uncommitted changes):

| Artifact | Size | sha256 | Linkage | Build time |
| --- | --- | --- | --- | --- |
| `dist/nginx-ui-linux-amd64` | 117,781,064 bytes (112.3 MiB) | `f1eab65d0680018505f5abdd50618367d7e058756c09fb1f78c74dbc3e572b43` | dynamically linked glibc | 7 s warm, 89 s cold |
| `dist/nginx-ui-agent-linux-amd64` | 9,470,112 bytes (9.03 MiB) | `0d1a9cbe552948e87a3fe5f568012699f942b4185a0aaec978282f683bc30108` | statically linked | about 1 s |

Agent size guard:

```text
agent size: 9470112 bytes (limit 12582912 bytes)
agent size guard passed
```

The controller must stay CGO because `mattn/go-sqlite3` is linked directly; the
agent must stay `CGO_ENABLED=0` so it remains static and runnable on musl hosts
such as the Alpine integration node. Hashes are a snapshot: a rebuild after
further source changes will produce different values.

## 4. Local controller in Docker

Command:

```bash
cd scripts/node-db
./controller-docker.sh up
```

Observed:

```text
[node-db] docker: 29.9.3 (image: debian:bookworm-slim)
[node-db] starting container nginx-ui-node-db-controller

[controller]
  url:       http://127.0.0.1:19090/healthz
  health:    {"status":"ok"}
  container: nginx-ui-node-db-controller (image debian:bookworm-slim)
  mapping:   127.0.0.1:19090 -> container 19090/tcp
  data dir:  scripts/node-db/data/controller
```

Data directory layout after the first boot:

```text
scripts/node-db/data/controller/
  .install_secret   65 bytes, mode 0600
  app.ini           3634 bytes
  database.db       471040 bytes
  nginx-ui.sock
```

Checks:

| Check | Result |
| --- | --- |
| `GET /healthz` from the host | HTTP 200, `{"status":"ok"}` |
| `controller-docker.sh up` re-run | recognised the healthy container, changed nothing |
| `controller-docker.sh status` | state `running`, mapping 19090, health 200, exit 0 |
| `controller-docker.sh stop` | container removed, image kept, host port 19090 free |
| `controller-docker.sh status` after stop | container absent, health 000, exit 1 |
| Containers left behind | none |

Image choice: the plain `debian:bookworm-slim` base runs the locally built
controller binary through a read-only bind mount. The repository `Dockerfile`
was not used for this loop because it pulls `nginx:latest` plus s6-overlay and
copies the 751 MiB bundled module tree, while this controller artifact links
glibc and therefore cannot run on Alpine. The release image can still be built
separately with `docker build .`.

## 5. Remote node facts

Access:

```bash
ssh -o BatchMode=yes -o ConnectTimeout=10 root@192.168.2.30 'hostname; uname -m'
# NginxUITest
# x86_64
```

| Item | Observed |
| --- | --- |
| Hostname | `NginxUITest` |
| Kernel / arch | Linux 6.17.9-1-pve, x86_64 |
| Distribution | Alpine Linux 3.24.4 |
| User | root (uid 0) |
| CPUs | 1 |
| Memory | 31,172 MiB total, 3,126 MiB free, 237 MiB available (host under memory pressure) |
| Root filesystem | 1.9 GiB total, 253.3 MiB used, 1.5 GiB free |
| nginx | `/usr/sbin/nginx`, nginx/1.30.6 (built with OpenSSL 3.5.9) |
| nginx config directory | `/etc/nginx` exists with `conf.d`, `http.d`, `modules`, `sites-available`, `sites-enabled`, `streams-available`, `nginx.conf` |
| Docker on remote | absent |
| Port tooling | `ss` is **not installed**; `netstat` and `lsof` are available (the scripts use `netstat` and fall back to `lsof`) |

Listening ports before the test (from `netstat -lntp`; also checked against
`/proc/net/tcp`):

| Port | Process |
| --- | --- |
| 22 | `sshd` |
| 80 | `nginx` |
| 51820 | `nginx` |
| 8080 | `ntfy` |
| 9001 | **existing** `/usr/local/bin/nginx-ui-agent --config /etc/nginx-ui-agent/agent.ini` (PID 105633) |

Important: contrary to the original assumption that nothing is known to run on
the remote, a production-like nginx-ui agent is already running on port 9001
with config in `/etc/nginx-ui-agent` and data in `/var/lib/nginx-ui-agent`.
It was left completely untouched. The integration environment uses a separate
directory (`/opt/nginx-ui-test`) and port `19091`, which was free before the
test (`netstat` and `/proc/net/tcp` both confirmed it).

## 6. Remote agent deployment check

Commands:

```bash
cd scripts/node-db
./deploy-node.sh deploy
./deploy-node.sh status
./deploy-node.sh logs --lines 5
./deploy-node.sh restart
./deploy-node.sh stop
```

Deployment layout created on the node:

```text
/opt/nginx-ui-test/
  bin/nginx-ui-agent   9470112 bytes, sha256 0d1a9cbe... (matches the local artifact)
  etc/agent.ini        mode 0600, test-only config, port 19091, allow_insecure = true
  data/                mode 0700: agent.db (32768 bytes), instance, module-data/, modules/
  log/agent.log
  run/agent.pid
```

Observed health response from the local host:

```text
GET http://192.168.2.30:19091/agent/v1/health
HTTP 200
{"data":{"status":"ok","version":"v2.9.5-284-gf50f7859-dirty"}}
```

Checks performed and observed:

| Check | Result |
| --- | --- |
| ssh preflight | `NginxUITest`, x86_64, nginx `/usr/sbin/nginx`, docker absent |
| port 19091 before start | free |
| binary copy | remote sha256 equals local sha256 |
| process | `./bin/nginx-ui-agent --config ./etc/agent.ini`, PID recorded in `run/agent.pid` |
| health | HTTP 200 with `"status":"ok"` |
| `status` | valid PID, HTTP 200, exit 0 |
| `deploy` re-run | stopped the old PID, reinstalled, restarted, healthy |
| `restart` | old PID stopped, port released, new PID healthy |
| `stop` | SIGTERM, port 19091 released, PID file removed |
| `stop` re-run | reported "not running", exit 0 |
| final listener/process check | port 19091 free, no `/opt/nginx-ui-test` process, no PID file |
| `/etc/nginx` | unchanged; the scripts never write it |
| existing agent on 9001 | unchanged, still running with its original PID |

The deployment directory and its data were left in place for the next run
(nothing is running). Remove it only with
`ssh root@192.168.2.30 'rm -rf /opt/nginx-ui-test'` after stopping the agent.

## 7. Node-db smoke test placeholder (first pass, superseded)

> This section records the first environment pass, before the `node-db` CLI
> existed. The real checks are in section 12.

Command and observed result:

```bash
cd scripts/node-db
./node-db-smoke.sh
# node-db command not available yet
# ... command resolution, paths and planned sequence ...
# Exit code: 0 (placeholder, nothing was changed)
echo $?
# 0
```

The script looks for the command in this order: `--command`/`NODE_DB_CMD`,
`dist/node-db`, `dist/nginx-ui-linux-amd64` with a `node-db` subcommand, then
`node-db` on `PATH`. None exists on this branch. The expected sequence is
documented in [scripts/node-db/README.md](../../scripts/node-db/README.md); the
provisional CLI contract is `init` / `migrate` / `backup` / `verify` /
`restore` with `--data-dir`, `--node-key`, `--out` and `--backup`.
The five-step flow was validated with a throw-away command stub so argument
passing and evidence printing work; nothing in the repository depends on the
stub.

## 8. Build baseline

Command for the full test suite (not run in this pass, see below):

```bash
export PATH=/root/.go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.3.linux-amd64/bin:$PATH
export GOTOOLCHAIN=local GOWORK=off
GOWORK=off go test -tags=unembed -race -cover -count=1 ./...
```

Available build baseline:

```bash
CGO_ENABLED=1 go build ./...
# exit 0, 45 s
```

First attempt and its cause: the same command failed after 70 s while linking
`cmd/plugins/nginx-management` with `No space left on device`. `/tmp` is a
16 GiB tmpfs shared with the other agents' builds and was at 89% (about 1.8 GiB
free) at that moment. Re-running with a disk-backed build temp directory
succeeded:

```bash
export TMPDIR=/cache/nginx-ui-go-tmp   # 68 GiB free; GOCACHE is already /cache/go
CGO_ENABLED=1 go build ./...
# exit 0, 45 s
```

The full race test suite was intentionally not run in this environment pass:
other agents are actively editing packages, so a result would be a moving
target, and the race suite needs the same disk-backed `TMPDIR` to avoid the
tmpfs limit. Run it on a quiet branch before the integration validation using
the command above.

## 9. Commands executed

```bash
# local facts
docker version
docker info
docker images
docker ps -a
go version                         # with the cached toolchain on PATH
gcc --version
git rev-parse --abbrev-ref HEAD
git rev-parse HEAD

# build
cd scripts/node-db
./build-binaries.sh
file dist/nginx-ui-linux-amd64 dist/nginx-ui-agent-linux-amd64
sha256sum dist/*
bash ../.github/scripts/check-agent-size.sh dist/nginx-ui-agent-linux-amd64

# controller
./controller-docker.sh up
./controller-docker.sh status
./controller-docker.sh health
./controller-docker.sh logs --lines 5
./controller-docker.sh stop
curl -s http://127.0.0.1:19090/healthz
docker ps -a
ls -la data/controller

# remote facts
ssh -o BatchMode=yes root@192.168.2.30 'hostname; uname -m; cat /etc/os-release'
ssh root@192.168.2.30 'ls -la /etc/nginx; nginx -v'
ssh root@192.168.2.30 'command -v docker; command -v ss; netstat -lntp'
ssh root@192.168.2.30 'awk '\''NR > 1 && $4 == "0A" { print $2 }'\'' /proc/net/tcp'

# remote agent
./deploy-node.sh deploy
./deploy-node.sh status
./deploy-node.sh logs --lines 5
./deploy-node.sh restart
./deploy-node.sh stop
curl -s http://192.168.2.30:19091/agent/v1/health
ssh root@192.168.2.30 'ls -la /opt/nginx-ui-test; netstat -lntp | grep 19091'

# node-db placeholder
./node-db-smoke.sh

# build baseline
CGO_ENABLED=1 go build ./...                                   # failed on tmpfs full
TMPDIR=/cache/nginx-ui-go-tmp CGO_ENABLED=1 go build ./...     # exit 0, 45 s
```

## 10. Observations and deviations

1. The remote host is not empty: an nginx-ui agent, nginx and `ntfy` are
   running. The environment keeps to `/opt/nginx-ui-test` and port 19091 and
   never touches `/etc/nginx`, `/etc/nginx-ui-agent` or
   `/var/lib/nginx-ui-agent`.
2. `ss` is not installed on Alpine; the scripts use `netstat` and fall back to
   `lsof`. The baseline also checked `/proc/net/tcp`.
3. The controller artifact is a glibc binary because of the CGO SQLite driver.
   The local container therefore uses `debian:bookworm-slim`, not Alpine. The
   agent is static and runs fine on the Alpine node.
4. The repository `Dockerfile` is not used for the fast integration loop; see
   section 4.
5. `/tmp` is a 16 GiB tmpfs shared with parallel agents. Large links need a
   disk-backed `TMPDIR` (`/cache/nginx-ui-go-tmp`); the artifact builds are
   small enough to succeed either way.
6. The remote node has only about 237 MiB of available memory. The agent
   itself uses roughly 10 MB RSS; heavier node modules should be sized
   carefully there.
7. The binaries report version `v2.9.5-284-gf50f7859-dirty` because the
   worktree contains unrelated uncommitted changes. The artifact hashes in this
   report are a snapshot of that state.
8. At the time of this first pass `internal/nodedb` had no CLI, so the
   node database smoke test was a placeholder. The CLI and the node-db module
   have since landed; the executed checks, their evidence and the documentation
   deviations found against `docs/guide/node-db-operations.md` are recorded in
   section 12.

## 11. Reproduce

```bash
cd /root/nginx-ui/.agents/worktrees/core-unification/scripts/node-db

./build-binaries.sh
./controller-docker.sh up
./controller-docker.sh status

ssh root@192.168.2.30 'netstat -lntp'      # confirm 19091 is still free
./deploy-node.sh deploy
./deploy-node.sh status

./node-db-smoke.sh --reset                 # real node-db lifecycle, exit 0
./remote-node-db-smoke.sh run --reset      # node-side module check, exit 0

# cleanup (explicit; the scripts never remove anything on their own)
./deploy-node.sh stop
./controller-docker.sh stop
# optional: remove the dedicated remote directory and local generated files
ssh root@192.168.2.30 'rm -rf /opt/nginx-ui-test'
rm -rf dist data
```

Cleanup is explicit: `./deploy-node.sh stop`, `./controller-docker.sh stop`,
then optionally remove `/opt/nginx-ui-test`, `scripts/node-db/dist` and
`scripts/node-db/data`. The image `debian:bookworm-slim` can be removed with
`docker image rm debian:bookworm-slim`.

## 12. Executed integration checks (real CLI and node module)

- Date: 2026-11-11, 02:56-03:01 Asia/Shanghai (2026-11-10T18:56-19:01Z)
- Branch/commit: `core-unification`, `f50f7859ed769f5f5660c7b27a29a3051bbf579d`
- Environment scripts: [scripts/node-db/README.md](../../scripts/node-db/README.md)
- Result: every lifecycle step exited 0 and every JSON response contained
  `"ok": true`. No container and no process was left running. The registered
  shard schema versions were `cert-store: 2` and `nginx-management: 4`.

### 12.1 Artifacts

Built with `TMPDIR=/cache/nginx-ui-go-tmp ./build-binaries.sh` (the tmpfs
workaround from section 8):

| Artifact | Size | sha256 | Linkage |
| --- | --- | --- | --- |
| `dist/nginx-ui-linux-amd64` (includes `nginx-ui node-db`) | 121,863,368 bytes (116.2 MiB) | `d6327b956e1996f9be9a71a819799facfae1be8413f1197c0420a145c69e7512` | dynamically linked glibc |
| `dist/nginx-ui-agent-linux-amd64` | 9,470,112 bytes (9.03 MiB) | `0d1a9cbe552948e87a3fe5f568012699f942b4185a0aaec978282f683bc30108` | statically linked |
| `dist/nginx-nodedb-module-linux-amd64` | 7,631,008 bytes (7.28 MiB) | `186bf42186a59d0e785b58d16c1fd451f2f41c36f8fcf1ea0d7dfc2cb0bccae8` | statically linked |

Version stamped into the controller and agent:
`v2.9.5-284-gf50f7859-dirty`.

### 12.2 CLI contract observed

`dist/nginx-ui-linux-amd64 node-db --help`:

```text
COMMANDS:
   init     Create the node database and apply every registered migration; fails when the database already exists
   migrate  Create the node database when absent and apply every pending migration
   status   Print the path, node key, format version, schema versions, integrity and size
   backup   Write a consistent snapshot of the node database and its manifest
   restore  Replace the node database with a verified backup
   verify   Verify a backup manifest, its SHA-256 and its integrity; also check the live database when --data-dir and --node-key are given
```

Flags: `--data-dir PATH` (required for init/migrate/status/backup/restore),
`--node-key KEY` with `--node` as an alias, `--key-file FILE` (mode 0600; 32
raw bytes or a base64-encoded key), `--json`; `backup --out FILE` (required;
the destination and its manifest must not exist); `restore --backup FILE` plus
`--allow-live-journal`; `verify --backup FILE` plus optional
`--data-dir`/`--node-key` for the live database check.

### 12.3 Local host CLI run

```bash
cd scripts/node-db
./build-binaries.sh --controller-only
./node-db-smoke.sh --reset
echo $?   # 0
```

Observed sequence and highlights:

| Step | Exit | Evidence |
| --- | --- | --- |
| init | 0 | `created: true`, 6 migrations applied (`cert-store` v1-v2, `nginx-management` v1-v4), `integrity: "ok"`, path `scripts/node-db/data/node-db-smoke/node-db/0/node.db` |
| migrate | 0 | `created: false`, `applied: []` (idempotent) |
| status | 0 | `size: 135168`, `integrity: "ok"`, modules `cert-store: 2`, `nginx-management: 4` |
| backup | 0 | `node-db-backups/node.db.20261110T185858Z.backup`, 135168 bytes; the manifest `<backup>.manifest.json` is 260 bytes. The rerun took `...185905Z.backup`, sha256 `5780722d57d56475851ef7b55c29f87dd609d87346c957816c243238b4d5c3f0` |
| verify | 0 | backup sha256 and size match the manifest; `live_checked: true`, `live_integrity: "ok"` |
| restore | 0 | in-place restore, `integrity: "ok"`, manifest node key matches |
| status | 0 | `size: 135168`, `integrity: "ok"`, same module versions |

A second run without `--reset` also exited 0, recognized the existing database
and used `migrate` instead of `init`; it wrote a fresh UTC-timestamped backup
(`node.db.20261110T185905Z.backup`, sha256 `5780722d...`).

### 12.4 Local controller container run

```bash
./controller-docker.sh up
./node-db-smoke.sh --container nginx-ui-node-db-controller --reset
echo $?   # 0
```

The CLI ran through `docker exec nginx-ui-node-db-controller
/usr/local/bin/nginx-ui node-db ...` against the bind-mounted
`data/controller` directory (container path `/data`). All seven steps exited 0:

| Step | Evidence |
| --- | --- |
| init | `path: /data/node-db/0/node.db`, `created: true`, 6 migrations, `integrity: "ok"` |
| migrate | `created: false`, `applied: []` |
| status | `size: 135168`, `integrity: "ok"`, `cert-store: 2`, `nginx-management: 4` |
| backup | `/data/node-db-backups/node.db.20261110T185909Z.backup`, 135168 bytes, sha256 `dcda71beafd7a7089bfb42574760a1497ca311220f8b878a64c5593b4c658379` |
| verify | backup checks pass; `live_checked: true`, `live_path: /data/node-db/0/node.db`, `live_integrity: "ok"` |
| restore | `integrity: "ok"`, same manifest |
| status | `size: 135168`, `integrity: "ok"` |

Host-side files after the run:

```text
data/controller/node-db/0/node.db                           0600  135168 bytes
data/controller/node-db-backups/node.db.20261110T185909Z.backup          0600  135168 bytes
data/controller/node-db-backups/node.db.20261110T185909Z.backup.manifest.json  0600  260 bytes
```

Database and backup sha256 both `dcda71be...` after the in-place restore; the
manifest sha256 was `7619d61baa0d639a201351b551a68e5044ace56b560b2254604c11982413bdac`.
The controller `/healthz` stayed HTTP 200 during the run.

### 12.5 Remote node module run

```bash
cd scripts/node-db
./remote-node-db-smoke.sh run --reset
echo $?   # 0
```

The controller binary is CGO/glibc and cannot run on the Alpine node, so the
static `nginx-nodedb-module` was deployed to
`/opt/nginx-ui-test/bin/nginx-nodedb-module` (sha256
`186bf42186a59d0e785b58d16c1fd451f2f41c36f8fcf1ea0d7dfc2cb0bccae8`) and
driven over stdin JSON with `NGINX_UI_NODE_DB_ROOT`,
`NGINX_UI_NODE_KEY=7` and `NGINX_UI_NODE_DB_KEY` (a generated base64 key,
mode 0600). Each action is a one-shot process; no listener is opened.

| Action | Response highlight |
| --- | --- |
| `db.init` | `{"ok":true,...,"node_key":"7","created":true,"modules":{"cert-store":2,"nginx-management":4}}` path `/opt/nginx-ui-test/module-data/7/node.db` |
| `db.migrate` | `created:false`, `applied:[]` |
| `db.status` | `size:135168`, `integrity:"ok"`, same modules |
| `db.backup` | `/opt/nginx-ui-test/backups/node.db.20261110T185938Z.backup`, 135168 bytes, sha256 `22dc0556ca0a0b4f9538c279ce5203e3e48d2f644ba84d27490810e65f933304`; manifest `...185938Z.backup.manifest.json` (sha256 `d07e00b2164b3ea4c52cc1ab3319772291fc053c46b369a4cd54086eb1b5f009`) |
| `db.verify` | manifest size/sha256 match, `"ok":true` |
| `db.restore` | in-place restore succeeded without `allow_live_journal`, `integrity:"ok"`, `"ok":true` |
| `db.status` | `size:135168`, `integrity:"ok"` |

Remote file modes: `module-data/7/` `0700`, `node.db` `0600` (135168 bytes),
backup and manifest `0600`, `bin/nginx-nodedb-module` `0755`,
`bin/run-nodedb-module` `0700`, `etc/node-db.key` and `etc/node-key` `0600`.

A second run without `--reset` also exited 0 (used `db.migrate`; new backup
`node.db.20261110T185944Z.backup`, sha256
`48e778b64d084463e4bba06f1a90ae2e12e57b852ad74f8b135e6c8c778f5dda`; the
restored database then had the same sha256).

The existing agent on port 9001 (PID 105633, `/etc/nginx-ui-agent`,
`/var/lib/nginx-ui-agent`) was untouched and still listening. No
`nginx-nodedb-module` process remained after the run and no new port was
opened.

### 12.6 Cleanup and final state

- Controller: `./controller-docker.sh stop` stopped and removed
  `nginx-ui-node-db-controller`; the `debian:bookworm-slim` image is kept; port
  19090 is free.
- Remote: the module is one-shot, so no process to stop; port 19091 is free and
  no test agent process runs. Data kept for inspection:
  `/opt/nginx-ui-test/module-data/7/node.db` and
  `/opt/nginx-ui-test/backups/`.
- Local generated data kept for inspection under `scripts/node-db/data/`
  (gitignored).
- Cleanup commands:
  ```bash
  ./controller-docker.sh stop
  ssh root@192.168.2.30 'rm -rf /opt/nginx-ui-test/module-data/7; rm -f /opt/nginx-ui-test/backups/node.db.*.backup /opt/nginx-ui-test/backups/node.db.*.backup.manifest.json'
  rm -rf scripts/node-db/dist scripts/node-db/data
  ```

### 12.7 Documentation and CLI deviations found

1. **The CLI is no longer "a later item".**
   [node-db-operations.md](./node-db-operations.md) still says the CLI wrapper
   is future work and instructs operators to run library calls. The binary now
   ships `nginx-ui node-db init|migrate|status|backup|restore|verify`; the
   operations guide needs a CLI reference section and its opening note updated.
2. **Node module environment contract is undocumented and unwired.**
   The module requires `NGINX_UI_NODE_DB_ROOT`, `NGINX_UI_NODE_KEY` and
   optional `NGINX_UI_NODE_DB_KEY`, while the module host exports
   `NGINX_UI_MODULE_DATA_DIR` (`internal/coremodules/host.go`, `moduleEnv`)
   and the operations guide names `NGINX_UI_MODULE_DATA_ROOT`. No manifest or
   registration for `cmd/nginx-nodedb-module` was found that maps these
   variables, so the module currently needs a manual wrapper (used by the
   remote smoke script). This is an integration gap, not only a doc wording
   issue.
3. **No static node-side CLI.** `nginx-ui node-db` is linked only into the
   CGO/glibc controller, which cannot run on the Alpine node (musl). The
   operations guide should state that the node-side interface is the module
   protocol, or a static CLI build should be added.
4. **CLI flags and safety behavior are missing from the operations guide:**
   `--node` alias for `--node-key`, `--json`, `--key-file` requiring mode
   0600 (32 raw bytes or base64), `init` refusing an existing database,
   `backup --out` refusing an existing destination and writing
   `FILE.manifest.json`, `verify` optionally checking the live database, and
   `restore --allow-live-journal`.
5. **Module error semantics:** every failure is returned as
   `{"ok":false,"error":"..."}` with process exit status 0. Automation must
   inspect the JSON body. The operations guide currently describes only Go
   error returns.
6. **Schema versions observed:** `cert-store` 2 and `nginx-management` 4. The
   operations guide says the restore verification compares
   `manifest.modules`, but does not list the current expected versions; add
   them so a drill can compare.
7. **Backup location convention:** the guide recommends
   `<data>/node-db-backups/<node-key>/node.db.<utc>.backup`; the scripts store
   the backup directly under `<data>/node-db-backups/` without the
   `<node-key>` level. The manifest still records the node key, so this is a
   convention difference to align, not a functional issue.

## 13. Executed migration checks

- Date: 2026-11-11, 03:11-03:16 Asia/Shanghai (2026-11-10T19:11-19:16Z)
- Branch/commit: `core-unification`, `f50f7859ed769f5f5660c7b27a29a3051bbf579d`
- Environment scripts: [scripts/node-db/README.md](../../scripts/node-db/README.md)
- Result: export, deterministic re-export, local import/verify, remote module
  import/verify and the with-secrets variant all completed with exit 0 and
  `"ok": true`. No container and no process was left running. The secrets
  archive was removed after the remote check.

### 13.1 Artifacts

Built with `TMPDIR=/cache/nginx-ui-go-tmp ./build-binaries.sh`:

| Artifact | Size | sha256 | Linkage |
| --- | --- | --- | --- |
| `dist/nginx-ui-linux-amd64` (lifecycle + export/import/verify-import CLI) | 122,187,496 bytes (116.5 MiB) | `0080f88fd447555058984a92f116b3028649b3d8d2ccad3fbb7e5757e6158e9a` | dynamically linked glibc |
| `dist/nginx-ui-agent-linux-amd64` | 9,470,112 bytes (9.03 MiB) | `0d1a9cbe552948e87a3fe5f568012699f942b4185a0aaec978282f683bc30108` | statically linked |
| `dist/nginx-nodedb-module-linux-amd64` (adds nginx.import/certs.import/nginx.verify/certs.verify) | 7,938,208 bytes (7.57 MiB) | `17ef81425a052ac0810d6b00500ca0435b7a86a602a4af1235414e1567a60ed2` | statically linked |

### 13.2 Controller seed

```bash
cd scripts/node-db
./seed-controller-db.sh
# exit 0
```

The script starts the controller container once (database.db migrated,
app.ini generated), stops it, then replaces the legacy rows through
python3/sqlite3. It is idempotent and only writes
`scripts/node-db/data/controller`.

Observed rows:

```text
namespaces         1 row(s)   id=1 name=node-db-test sync_node_ids=[7]
sites              2 row(s)   id=1 conf.d/synced-node7.conf sync=[7]
                             id=2 conf.d/local-only.conf   sync=[]
access_lists       1 row(s)   Seed ACL, two allow rules
upstream_configs   1 row(s)   192.0.2.10:19091, enabled
certs              1 row(s)   seed-node7-cert, sync=[7], resource_is_null=1
```

Controller database: 471,040 bytes, sha256
`439de0a3a67f89cae9e773a211d5e01c1ba4ec7e4118c113519d389c8544ba25`,
mode 0644 (the controller owns this file; the seed does not change its mode).

### 13.3 Export and deterministic re-export

```bash
./migration-smoke.sh local
# exit 0
```

Archives written below `data/exports` with mode 0600:

| Archive | Size | sha256 | Options | Table counts |
| --- | --- | --- | --- | --- |
| `node7-metadata.json` | 2,195 B | `5fb2f06dd73e1c005205763050b19e62c8e37f717463f4d202b91fe8454ba35a` | metadata-only, no local | sites 1, certificates 1 |
| `node7-metadata-2.json` | 2,195 B | `2ffd86d6c73d4ad2292ab4ff8d09f55999bbc2a8c141ccbb6a7b63577bc5708a` | metadata-only, no local | sites 1, certificates 1 |
| `node7-local.json` | 3,202 B | `2f5afba09495dd18013cc4474ddbf6ead74a3dd35b1106c0828555eba0bc964c` | metadata-only, include local | sites 2, access_lists 1, upstream_configs 1, certificates 1 |
| `node7-secrets.json` | 3,205 B | `24c7f5d615f9251773d2957b981eb5ff21091241fac8f07591f0377030d9fbca` | material-included, include local | same as above |

The strict export excludes the local-only site (1 site instead of 2). The
second strict export one second later produced a different archive sha256 only
because `metadata.created_at` changed; the comparison inside the script
reports:

```text
created_at: first=2026-11-10T19:15:23Z second=2026-11-10T19:15:24Z (expected to differ)
manifest_equal: True
uids_equal: True
normalized_archive_equal: True
site_uids: ['e58a2cc4-4d9c-5e75-8645-d747f2cb54a4']
```

The with-secrets archive records `secret_policy: material-included`, but the
seeded certificate has `resource` NULL, so it carries no material records
(see 13.8 item 4).

### 13.4 Local import and verify-import

`./migration-smoke.sh local` imports `node7-local.json` into
`data/import-local/node-db/7/node.db` with the generated sealer key
`data/keys/node7-sealer` (32 raw bytes, mode 0600), then repeats the import
and verification:

| Step | Exit | Report |
| --- | --- | --- |
| import #1 | 0 | `ok: true`, cert-store created 1, nginx-management created 4 (sites 2, access list 1, upstream 1); material `included: false`, reason "the archive was exported metadata-only" |
| verify-import #1 | 0 | `ok: true`; tables sites 2/2, streams 0/0, access_lists 1/1, upstream_configs 1/1, certificates 1/1; files_checked 2, files_failed 0 |
| import #2 | 0 | `ok: true`; cert-store created 0 updated 0 skipped 1; nginx-management created 0 updated 0 skipped 4 |
| verify-import #2 | 0 | `ok: true`; same table counts; files_checked 2, files_failed 0 |

All per-table aggregate hashes matched between the archive manifest and the
node database (sites `71431df5b46110e3...`, access_lists
`51b1e4839d6c678b...`, upstream_configs `2b1e9bbbcc10e91b...`,
certificates `ca8be8671a7508d0...`).

Certificate file entries are `status: "absent"`, `ok: true` because the
archive records `/opt/nginx-ui-test/certs/node7.example.test.crt` and
`.priv`, which do not exist on the local host; the import stored no
fingerprint, so the absence is informational.

Node database after the run: 135,168 bytes, mode 0600, sha256
`5e66bab47dc79db2361fb74b61e8adfd2c00c82e0f8382fef9bbd86002313467`.

### 13.5 Remote module import and verify

```bash
./remote-migration-smoke.sh run --reset
# exit 0
```

The script copied the metadata-only archive `node7-local.json`
(remote sha256 `2f5afba0...bc964c`) and the module binary
(sha256 `17ef8142...a60ed2`) to `/opt/nginx-ui-test/migration`, generated a
mode-0600 base64 sealer key and a wrapper for
`NGINX_UI_NODE_DB_ROOT=/opt/nginx-ui-test/migration/module-data`,
`NGINX_UI_NODE_KEY=7` and `NGINX_UI_NODE_DB_KEY`, then ran one-shot module
actions over stdin JSON:

| Action | Response highlight |
| --- | --- |
| `nginx.import` | `ok: true`; nginx-management created 4 (sites 2, access_lists 1, upstream_configs 1) |
| `nginx.verify` | `ok: true`; sites 2/2, streams 0/0, access_lists 1/1, upstream_configs 1/1; hashes match |
| `certs.import` | `ok: true`; cert-store created 1; material metadata-only |
| `certs.verify` | `ok: true`; certificates 1/1; files_checked 2, files_failed 0; both files `absent` |
| `nginx.import` (2nd) | `ok: true`; created 0, updated 0, skipped 4 |
| `certs.import` (2nd) | `ok: true`; created 0, updated 0, skipped 1 |
| `certs.import` (with-secrets archive) | `ok: true`; cert-store created 0 updated 0 skipped 1; material `included: true`, imported 0, skipped 0 |
| `db.status` | `integrity: "ok"`, size 135168, modules `cert-store: 2`, `nginx-management: 4` |

Remote node database: `/opt/nginx-ui-test/migration/module-data/7/node.db`,
135,168 bytes, mode 0600, sha256
`0472a25ebf2b7fb9655e035a0c41b16be340d50c53f17e70b56daa6871274a36`.

### 13.6 Plaintext private-key check

After importing the with-secrets variant, the remote database was scanned
(with `grep -a`):

```text
PRIVATE KEY occurrences: 0
BEGIN occurrences:       0
cert metadata occurrences: 3
[OK] no plaintext private-key material; certificate metadata present
```

The seeded certificate is metadata only, so the with-secrets archive contained
no material to seal; the grep is still meaningful as a negative control (the
certificate paths and metadata are present, no PEM material is). A true
material round trip needs a controller certificate with a non-NULL encrypted
`resource`; see 13.8 item 4.

The local `verify-import` repeated against the same archive after the remote
run returned `ok: true` (files_checked 2, files_failed 0). The with-secrets
archive was deleted locally and remotely by the script.

### 13.7 Cleanup and final state

- Controller container: stopped and removed by `seed-controller-db.sh`; no
  containers remain, port 19090 is free.
- Remote: the module is one-shot, so no process remains; the existing agent on
  port 9001 (PID 105633, `/etc/nginx-ui-agent`,
  `/var/lib/nginx-ui-agent`) was untouched.
- Retained for inspection: `/opt/nginx-ui-test/migration/` (module, wrapper,
  sealer, archive, node DB) and local `scripts/node-db/data/` (gitignored).
- Cleanup commands:
  ```bash
  ssh root@192.168.2.30 'rm -rf /opt/nginx-ui-test/migration'
  rm -rf scripts/node-db/data/exports scripts/node-db/data/import-local scripts/node-db/data/keys
  ```

### 13.8 Documentation and CLI deviations found

1. **Operations guide still calls export/import future work.** 
   [node-db-operations.md](./node-db-operations.md) says the CLI wrapper is a
   later item (opening note) and its node-replacement table says "an
   export/import tool is a later item". Both commands now exist; the guide
   needs an export/import/verify-import section and the replacement steps
   should use the real commands.
2. **CLI flags are undocumented:** export takes `--out` plus exactly one of
   `--config`/`--database`, `--node-key`/`--node` (non-negative decimal),
   `--with-secrets` (requires `--config`), `--include-local` and `--json`;
   import takes `--in`, `--data-dir`, `--node-key`, `--key-file`;
   verify-import takes `--in`, `--data-dir`, `--node-key` and exits non-zero
   on any table, hash or file-fingerprint difference.
3. **Archive handling is undocumented.** A with-secrets archive is plaintext
   certificate material; the CLI writes archives mode 0600 and refuses to
   overwrite, but the operations guide has no archive storage/rotation/removal
   procedure and does not mention that `--database` exports are metadata-only
   and `--with-secrets` requires `--config`.
4. **With-secrets on a metadata-only certificate is ambiguous.** The archive
   records `secret_policy: material-included` but carries no material; import
   reports `included: true, imported: 0, skipped: 0` with no `reason`. Either
   report "no material in archive" or document that material is optional per
   certificate. The baseline seed used `resource` NULL per the environment
   instructions, so a real material round trip is still untested.
5. **Node module environment wiring gap remains.** `nginx.import`,
   `certs.import`, `nginx.verify` and `certs.verify` need the same
   `NGINX_UI_NODE_DB_ROOT`/`NGINX_UI_NODE_KEY`/`NGINX_UI_NODE_DB_KEY`
   environment that the lifecycle actions need; the module host exports
   `NGINX_UI_MODULE_DATA_DIR`, the guide names `NGINX_UI_MODULE_DATA_ROOT`,
   and no node-db module manifest was found that maps them. The scripts use a
   generated wrapper.
6. **Node key constraint differs between interfaces.** `node-db export`
   requires a non-negative decimal node id, while the node module and import
   accept an opaque key. Document the numeric constraint for controller
   exports and the opaque key for node databases.
7. **Certificate file verification status.** `verify-import` and
   `certs.verify` report missing files as `status: "absent"` with
   `ok: true` and `files_failed: 0` when the stored fingerprint is empty.
   The operations guide's verification table implies fingerprints always
   compare; document the absent/unrecorded states.
8. **Deterministic re-export evidence.** The manifest, uid set and per-record
   hashes are stable, but the archive sha256 changes with
   `metadata.created_at`. The guide should say that, so a drill does not treat
   a timestamp difference as corruption.

## 14. Executed nginx-management node module checks

The `nginx-management-node` module was installed and exercised against the
paired runtime node `192.168.2.30` (controller Docker container on the local
host, node id 1) on 2026-11-11:

| Step | Result |
| --- | --- |
| Controller build | `nginx-ui` with the runtime-node dispatcher; UI and API healthy |
| Agent prerequisite | `max_body_bytes = 134217728` under `[agent]` in `agent.ini` (the 16 MiB default rejects the ~80 MB module) |
| Module install | automatic on the first dispatched request; module directory created under `/var/lib/nginx-ui-agent/modules/nginx-management-node` |
| Seed | controller DB had 0 sites; the module kept its own records in `/var/lib/nginx-ui-agent/module-data/1/nginx-management.db` (0600) and the node's existing nginx files appeared in the list |
| `GET /api/sites` with `X-Node-ID: 1` | HTTP 200: `nginxtest.fchscastle.com`, `stub_status_nginx-ui.conf` |
| `POST /api/sites/node-mgmt-test.conf` with `X-Node-ID: 1` | HTTP 200; file created at `/etc/nginx/sites-available/node-mgmt-test.conf` on the node; `nginx -t` ok |
| `POST .../enable` | HTTP 200; `sites-enabled` symlink created on the node |
| `DELETE ...` | refused while enabled (expected); after disable, HTTP 200 and both files removed from the node |
| Controller DB after all steps | `sites` count stayed 0: dispatched requests never wrote the controller database |

Known operational notes from the run: the module artifact is large enough to
require a raised agent body limit; certificate issuance, ingress and WebSocket
routes remain controller-side. The local full core was switched in the
follow-up below.

## 15. Executed local full-core checks

After the local full-core switch, the same module runs on the controller host
(node key 0) and a missing module makes the surface unavailable. Evidence
collected on 2026-11-11 against the Docker controller:

| Step | Result |
| --- | --- |
| Controller build | rebuilt with the local dispatch; UI and API healthy |
| nginx in the controller container | `nginx/1.22.1` installed so the local node has a real configuration tree |
| Local module install | on the first local request; local node database created at `/etc/nginx-ui/module-data/0/nginx-management.db` (0600, WAL) |
| `GET /api/sites` (no `X-Node-ID`) | HTTP 200 from the module: `default` (the node's own `sites-available` entry) |
| `POST /api/sites/local-mgmt-test.conf` | HTTP 200; file created in the container's `/etc/nginx/sites-available`; `nginx -t` ok |
| `POST .../enable` | HTTP 200; `sites-enabled` symlink created in the container |
| `disable` then `DELETE` | HTTP 200 both; the available file and the symlink were removed |
| Controller DB after every step | `sites` count remained 0 |

The local node keeps the same strict boundary as the runtime node for writes
(it never writes the controller tables). A missing module answers 409 with the
module name; the controller artifact is not a fallback.

## 16. No-fallback dispatch and certificate module foundation

Follow-up on 2026-11-11 after the working-tree review:

| Item | Result |
| --- | --- |
| Fallback removal | the dispatcher no longer routes to the controller artifact: a local or runtime request whose nginx-management-node module is absent answers 409 with the module name; the strict-env escape hatch is gone |
| Site-check state | site configs and site health-alert state are seeded to the node database (db.seed counts `site_configs`, `site_health_alert_states`) |
| Certificate module | `cert-store-node` built over `internal/nodedb` + `certshard`; cert records, files and sealed material seed, list/get/delete/status and a read-only `renewal.plan` are implemented and unit-tested; controller-side seeder exists |
| Live local/full-core dispatch | after redeploying the controller from the commit: `GET /api/sites` (no node header) 200 from the local module (`default`), `GET /api/sites` with `X-Node-ID: 1` 200 from the remote module, controller `sites` table still 0 |
| Cert module artifact | `nginx-cert-store-node-module` (8.5 MB static) placed in the controller bundled-modules directory; controller certificate routes and the renewal cron are not wired to it yet |

Remaining after this step: wiring the certificate record routes and the renewal
cron to `cert-store-node` (with a scoped ACME/DNS capability and an audited
material action), and moving the remaining controller readers (ingress apply,
cluster sync, site-check/navigation) off the controller tables.

## 17. Executed certificate renewal cutover checks

Decisions D1B/D2B implemented on 2026-11-11: the ACME renewal engine runs in
`cert-store-node`; the controller renders the scoped capability, seeds the
owning node and dispatches `renewal.run`. Evidence from the deployed controller
and the paired remote node:

| Step | Result |
| --- | --- |
| Build | controller rebuilt from the renewal commit; cert artifact rebuilt (65.9 MB, CGO-free static) |
| Local module | `POST /api/plugins/cert-store-node/install` → 200, `enabled: true`, `health: healthy` |
| Local node database | `certs.status` with node key 0: `<data>/module-data/0/node.db`, `format_version=nodedb.v1`, cert-store schema 2, integrity ok, mode `-rw-------` |
| Renewal cron | the AutoCert worker ran with 0 certificates and reported no error; the controller performed no ACME request |
| Site surfaces | `GET /api/sites` local 200 (`default`) and with `X-Node-ID: 1` 200 (remote module) after the redeploy |
| Controller certificate table | 0 rows (no controller-owned certificate activity) |
| CA trust | the minimal controller container had no CA bundle, so its local-node ACME registration failed ("certificate signed by unknown authority"); `ca-certificates` was installed and the bundle updated. The remote node already had the Alpine CA bundle. |

Not exercised in this environment: a real ACME renewal (no test ACME
directory). The engine is covered by unit tests with an injected renewer seam,
and the controller dispatch by fake runners. Remaining before the cutover:
D3 material migration for runtime-owned certificates, the certificate HTTP
route switch, ARI inside the node plan, issuance, and node-to-node replication.

## 18. Executed D3 material migration checks

The D3 migration landed on 2026-11-11: before a renewal the controller probes
the owner record with `certs.material_status`; a metadata-only owner record is
upgraded with the certificate resource (never sent to another node), the
sealing key for that node is derived, and the persisted fingerprint is
verified before `renewal.run` is dispatched.

| Step | Result |
| --- | --- |
| Build | controller and the certificate module rebuilt from the D3 commit; the module artifact replaced in the bundled directory |
| Unit | `certs.material_status` (metadata vs sealed), owner migration success, already-material skip, missing controller material, fingerprint mismatch, non-owner material refusal, renewal after migration; full CI suite green |
| Local node smoke | seeded a metadata-only record in a temporary node database: `certs.material_status` answered `has_material:false` with the stored fingerprint |
| Remote node smoke | copied the static module to `192.168.2.30`, ran it against a temporary node database (Alpine): `certs.status` reported `nodedb.v1`, cert-store schema 2, integrity ok, mode `-rw-------`; `certs.material_status` of an absent record failed with "certificate record not found" |
| Local node database | `module-data/0/node.db` exists with the certificate shard, alongside the transitional `nginx-management.db` |
| Site surfaces | local `GET /api/sites` 200 and with `X-Node-ID: 1` 200 after the redeploy |

Remaining material work: the lazy migration only covers certificates that
renew; a bulk migration of every certificate to its owner is still required
before the certificate HTTP route cutover. The transitional sealing key is
derived from the controller crypto secret for every node; node-local key
provisioning replaces it before the cutover.

## 19. Executed node-owned reader checks

First slice of the remaining-reader migration on 2026-11-11:

| Item | Result |
| --- | --- |
| `site.snapshot` | new typed action on `nginx-management-node`; run against the real local node database it returned the node-owned records (`default` site) without any file content |
| Controller client | `internal/modules/nginxmanagement/nodesnapshot` ensures the module and seed and fails strictly when it is unavailable |
| clustersync | site enumeration reads the node snapshot; the controller site table is no longer required (namespace deploy policy stays a controller configuration read) |
| Certificate read adapter | `internal/modules/certstore/nodeapi` maps `certs.list/get` node records (`legacy_id`) to the controller API shape; unit-tested against fake runners, not wired to routes yet |
| Deploy | controller and the nginx-management-node artifact rebuilt and redeployed; controller UI 200 and local/remote `GET /api/sites` 200 |
| Tests | full CI suite green; nodeserver/nodesnapshot/clustersync/nodeapi packages green |

## 20. Executed certificate read switch

The certificate read API now runs on the node module (commit `8343518b`):

| Step | Result |
| --- | --- |
| Routes | `GET /api/certs` and `GET /api/certs/:id` are served by `internal/modules/certstore/nodehttp` from the selected node's `cert-store-node`; every other certificate route still uses the controller artifact |
| Local node | 200 with `{"data":[],"pagination":{"total":0,...}}` (the certificate table is empty); the local response keeps the previous shape through `certstore.Transformer` |
| Runtime node | 200 with the same empty page; the request activated and installed `cert-store-node` on `192.168.2.30` (module directory present) and created `/var/lib/nginx-ui-agent/module-data/1/node.db` |
| Not found | `GET /api/certs/999` → 404 "certificate not found on the selected node" |
| Sites | local and `X-Node-ID: 1` `GET /api/sites` still 200 |
| Strict policy | no controller artifact/table fallback on the read path; tests cover 409 when the module cannot be activated |
| Tests | full CI suite green; `./router/` green (the package ran ~5 minutes) |

Remaining in the certificate track: the write/file routes (import, add, modify,
delete, download, self-signed), the bulk material migration and removal of the
controller copy, and the definitive retirement of the `cert-store` artifact.
Pagination total is best-effort until the node module exposes a filtered count.

## 21. Executed ingress site-row write migration

Ingress apply no longer writes controller site rows (commit `b2dbd522`):

| Step | Result |
| --- | --- |
| Node actions | `sites.upsert`, `sites.delete_by_path`, `sites.get_by_path` on `nginx-management-node`; upsert by path with soft-delete restore and managed_by ownership, delete only for the owning `managed_by`, not-found code `site_not_found` |
| Controller client | `internal/modules/nginxmanagement/ingresssite` activates the module, seeds the local node and dispatches with node key 0; strict errors, no controller DB fallback |
| Ingress apply | `finishApplied`/`finishRemoved`/`checkSiteOwnership` use the node actions through a seam; file rendering, marker checks, dry-run and apply reasons unchanged; no `model.Site` write remains in the apply path |
| Action smoke | on a temporary node database: upsert → id 1, get → row, delete → 1, get → `site_not_found` |
| Deploy | controller and the node artifact rebuilt and redeployed; UI 200, local/remote `GET /api/sites` 200, `GET /api/ingresses` 200, controller `sites` rows still 0 |
| Tests | full CI suite green; nodeserver/protocol/client/ingress packages green |

Remaining in the nginx-management track: imports/inventory routes, the
site-check service and site-navigation reader, and then the controller artifact
retirement and controller-table read-only transition.

## 22. Executed nginx-management artifact retirement

The dead controller artifact was removed (commit `ce57f23d`):

| Item | Result |
| --- | --- |
| Catalog/installer | the `nginx-management` entry, installer, switch case and `EnsureBundledControllerModules` call are gone; `cmd/plugins/nginx-management` is deleted |
| Build | controller artifacts still build from the remaining `cmd/plugins/*` directories; the build script no longer names the retired artifact |
| Tests | api/plugins coverage now uses `cert-store`/`nodes` for the generic artifact lifecycle and asserts the retirement; router externalization tests assert no controller legacy routes and that `nginx-management-node` provides the capability; full CI suite green, `./router/` green |
| Deploy | controller rebuilt and redeployed; UI 200, local/remote sites 200, local/remote certificate reads 200 |
| Residual state | the running controller's persisted module state still lists the previously installed `nginx-management` artifact; the router no longer dispatches to it and no code installs it on a fresh deployment, so it is inert. Removing the stale entry/binary is an operational cleanup, not a code path. |

Remaining in the nginx-management track: imports/inventory routes, the
site-check service and site-navigation reader, and the controller-table
read-only transition.

## 23. Executed bulk certificate material migration

The D3 bulk migration is available as an admin endpoint (commit `a66008e4`):

| Step | Result |
| --- | --- |
| Route | `POST /api/cert_material/migrate` on the authenticated group with interactive user, secure session and demo guard |
| Behaviour | walks controller certificates in id order, resolves the owning node, ensures the module and record, probes `certs.material_status` for `dry_run` and otherwise seeds the resource to the owner with the transitional sealing key and verifies the fingerprint; one failure never aborts, per-item statuses `migrated/already_present/failed/skipped` |
| Audit | one `cert-store-node/certs.material.migrate` audit record per run; counts only in the log, no material in the response |
| Live dry run | deployed controller answered `200` with `{"dry_run":true,"checked":0,...}` (the certificate table is empty); local/remote sites and local certificate reads still 200 |
| Tests | full CI suite green; certmigrate/nodeseed/api packages green; `./router/` green |

Remaining in the certificate track: the write/file route switch (import, add,
modify, delete, download, self-signed), then removing the controller material
copy and making the certificate table read-only.

## 24. Executed site-check health state migration

The site-check health-alert state is node-owned (commit `ee45d0ba`):

| Step | Result |
| --- | --- |
| Node actions | `sitecheck.state_get` (absent row → `found:false`, not an error) and `sitecheck.state_upsert` (create/update by `site_key`, preserve id/created_at) on `nginx-management-node` |
| Controller client | `internal/modules/nginxmanagement/sitecheckstate` ensures the module and local seed, dispatches with node key 0 and fails strictly |
| Sitecheck | `evaluateSiteHealthAlert` persists through a store seam whose production default is the node client; controller `site_health_alert_states` is no longer written; threshold/cooldown/recovery notification logic and the alert mutex unchanged |
| Action smoke | on a temporary node database: get → `found:false`; upsert → row id 1; get → `found:true` with the stored fields |
| Deploy | controller and node artifact rebuilt and redeployed; UI 200, local/remote sites 200, local certs 200 |
| Tests | full CI suite green; sitecheck/nodeserver/client/protocol packages green |

Remaining in the sitecheck track: site configs and the site index still use the
controller tables; migrating them (plus the navigation read) is the next slice
before the controller table read-only transition.

## 25. Executed site-check config and site-index migration

Site-check configs and site indexes are node-owned (commit `1bb29dd2`):

| Step | Result |
| --- | --- |
| Node actions | `sitecheck.configs_list`, `config_upsert`, `config_update_fields` (sitelist columns only), `configs_delete_indexes`, `configs_delete_all`, `configs_by_index` and `sites.resolve_index` (reuse the existing site row, create via `sites.upsert`) |
| Controller client | `internal/modules/nginxmanagement/sitecheckconfig` with the sitecheckstate seams; local node key 0, strict errors |
| Sitecheck | `SiteConfigStore` seam defaults to the node client; config load/save/update/ordering/by-index and site-index resolution use it; the legacy controller-table repair helpers are skipped for node-backed stores (debug log observed: "Skipping site config reconciliation - site configs are owned by the node module") |
| Action smoke | on a temporary node database: upsert → id 1, by-index returns the row, update_fields patches `display_url`, list returns the row, delete_all removes 1 |
| Deploy | controller and node artifact rebuilt and redeployed; UI 200, local/remote sites 200, local certs 200; controller and node `site_configs` counts both 0 in this environment |
| Tests | full CI suite green; nodeserver/protocol/client/sitecheck packages green |

Migration note: `EnsureLocalSeeded` only seeds an empty node database. On a
deployment whose local node database already existed when the controller
`site_configs` rows were created, run a one-time `db.seed` for node key 0 (or
reset the local node database) so those configs reach the node before this
cutover; the environment here has no such rows. The in-memory site-check service
still runs on the controller; moving the site-navigation read is the next slice.

## 26. Executed local site-navigation filter fix

After the site-check configs and site indexes moved to the node database, the
navigation filter was still comparing node site ids against controller site ids
(commit `d4953c63`):

| Step | Result |
| --- | --- |
| Change | the targeted-node filter now applies to runtime views only; the local view is already the local node's site-check set. Nil entries stay out. WebSocket clients use the same rule |
| Test | `TestFilterNavigationSites` covers local (all entries, no controller ids), runtime with no allowed ids (none) and runtime with one allowed id |
| Deploy | controller rebuilt and redeployed; UI 200 |
| Environment note | the local site index reported 0 indexed sites in the Docker container ("Found 0 indexed sites"), so `GET /api/site_navigation` still returns an empty list in this environment; that is the site-index/file scan state, not the filter. The unit test pins the filter behaviour |
| Tests | full CI suite green |

Remaining for navigation: the site-index/service read (the site checker still
builds its set from the controller-side file index) and a node-backed runtime
navigation read.

## 27. Executed certificate usage reader migration

The certificate usage/reference reader now uses node-owned data (commit
`a954429c`):

| Step | Result |
| --- | --- |
| Node action | `certs.get_by_path` returns the record whose `ssl_certificate_path` matches, newest first, with a stable `certificate_not_found` code |
| Controller adapter | `nodeapi.GetByPath` uses the same module activation/seed sequence as `Get` |
| Reader | `describeCertificatePair` takes name/key path/key type from the node record (directory-name/empty-key fallback when absent); `referencingNodeIDs` enumerates local node sites/streams from the node snapshot and unions namespace sync ids from the controller namespace table (configuration); file reads and `loadsCertificate` unchanged |
| Failure policy | snapshot/lookup failures are logged and produce no ids/fallback directory, never a controller site/stream read |
| Action smoke | temporary node database: seed a record with `/etc/nginx/ssl/default.pem`, get_by_path returns it with `legacy_id 1`; a missing path returns `certificate_not_found` |
| Deploy | controller and certificate module rebuilt and redeployed; UI 200, local/remote sites 200, local certs 200 |
| Tests | full CI suite green; certnode/nodeapi/module-protocol/internal-cert packages green |

Remaining in the reader track: namespace/global readers outside the cert path
and the runtime-node variants (the local node is covered).

## 28. Executed certificate download route migration

`POST /api/certs/:id/download` now runs on the certificate node module (commit
`59dce908`):

| Step | Result |
| --- | --- |
| Node action | `certs.export` resolves uid/legacy_id, reads the recorded certificate/key files, validates the PEM pair and returns them; missing files/records are clear errors, sealed material is never used |
| Controller adapter | `nodeapi.Export` uses the same module activation/seed sequence as the reads |
| Handler | `nodehttp.ServeDownload` reproduces the crt/key/pfx/zip formats through the exported certstore helpers, with 400/404/409/500 mapping and sensitive request/response audit marking |
| Router | the download route is node-served; a missing module answers 409, no artifact fallback. Add/modify/delete/import/self-signed/sync routes remain on the controller artifact |
| Live check | deployed controller: `POST /api/certs/999/download` → 404 "certificate not found on the selected node"; local sites and certificate reads still 200 |
| Tests | export action/protocol, adapter and download handler tests cover cert-only, cert+key, missing files/record, formats/defaults, runtime node, 400/404/409/500, context-id fallback and audit markers; full CI suite green (a first run failed only because /cache ran out of space while building router-test artifacts; rerun with a roomy TMPDIR passed) |

Remaining certificate writes: add, modify, delete, import, self-signed and the
ACME record surface, then removing the controller material copy and the
read-only controller table transition.

## 29. Executed certificate delete route migration

`DELETE /api/certs/:id` now runs on the certificate node module (commit
`dea56fa5`):

| Step | Result |
| --- | --- |
| Node action | `certs.delete` accepts uid/filename/legacy_id, optional `if_version`, `delete_files` and `allowed_roots`; the record is deleted first, then recorded cert/key files are removed only when under an allowed root; a self-signed auto-cert directory is removed only when both files share a directory strictly below a root; outside-root paths are reported as skipped; missing record keeps `certificate_not_found` |
| Controller adapter | `nodeapi.Delete` mirrors the prepare/ensure/seed path and maps not-found |
| Handler | `nodehttp.ServeDelete` maps 400/404/409/500 and derives allowed roots from the controller nginx configuration/ssl paths |
| Router | `DELETE /certs/:id` is node-served; add/modify/import/self-signed/sync remain on the artifact |
| Live check | deployed controller: `DELETE /api/certs/999` → 404 "certificate not found on the selected node"; local sites, certificate reads and navigation still 200 |
| Tests | store cleanup cases, action/protocol, adapter, handler and router tests; full CI suite green |

Deployment note: the local module host executes installed copies under
`plugins/<name>/<version>/`; replacing only the bundled artifact leaves the
old worker binary active (the first live delete answered 409 from the old
module parameters). The installed copies for `cert-store-node` and
`nginx-management-node` were refreshed with the controller stopped and the
second check returned 404 as expected. A real release must bump the module
version or reinstall the module; runtime agents need the same refresh.

Remaining certificate writes: add, modify, import and self-signed, then the
controller material copy removal and the read-only table transition.

## 30. Executed certificate create/update node actions

The node module can now own certificate creation and modification (commit
`dbde4380`), as the groundwork for the add/modify route switch:

| Step | Result |
| --- | --- |
| Actions | `certs.create` and `certs.update`: record fields plus an optional PEM pair; per-node integer `legacy_id` allocated from a meta counter initialised from the highest stored payload id (monotonic, never reused); new records get a UUIDv4 uid |
| File writes | the PEM pair is validated (x509 cert, private key, matching public keys) and written atomically only under `allowed_roots` (cert 0644/key 0600/dir 0755); fingerprint and file metadata are stored; responses never contain PEMs or material |
| Update | keeps uid/legacy_id/status/fingerprint/material, applies the provided record fields and payload booleans, optionally replaces the PEM pair and refreshes the file set |
| Smoke | temporary node database: create (legacy_id 1, name `new`), update by legacy_id (name `renamed`, two domains, `auto_cert=1`), list shows the updated record |
| Tests | create/update/store/protocol tests cover bounded writes, cross-root rejection, incomplete/mismatched PEM pairs, legacy-id monotonicity, metadata-only update, DB/WAL/log key secrecy; full CI suite green |
| Deploy | the rebuilt module artifact replaced both the bundled and the installed plugin copy (controller stopped) so the new actions are active on the local host |

Remaining for the certificate write switch: the core add/modify handlers that
call these actions (and id-aware responses), then import/self-signed, the
controller material copy removal and the read-only table transition.

## 31. Executed certificate add/modify route migration

`POST /api/certs` and `POST /api/certs/:id` now run on the certificate node
module (commit `45b78390`):

| Step | Result |
| --- | --- |
| Adapter | `nodeapi.Create/Update` map the controller write payload (paths, optional PEM pair, challenge/key type, dns/acme ids, booleans) to `certs.create/update` with allowed roots; `certnode` update merges `dns_credential_id`/`acme_user_id` |
| Handlers | `nodehttp.ServeCreate/ServeUpdate` validate required absolute distinct paths, challenge method and key type, require a paired PEM, return the local Transformer shape (runtime node: record fields only), map 400/404/409/500, best-effort local replica sync |
| Router | add/modify are node-served; import, self-signed and sync remain on the artifact |
| Live end-to-end | `POST /api/certs` → 200, id 1 `smoke`; `POST /api/certs/1` → 200, `smoke2` + second domain; list shows it; `DELETE /api/certs/1` → 200 `{"ok":true}`; list empty. Controller `certs` table still 0 and the local node `certificates` table 0 after the delete |
| Caveats | the renewal cron still enumerates controller rows, so node-only records are not auto-renewed yet (documented in code/docs); a metadata-only create leaves the node fingerprint empty until a PEM pair is supplied |
| Tests | adapter/handler/router tests; full CI suite green |

Remaining certificate work: import and self-signed creation, the renewal/auto-cert
enumeration switch to node records, material-copy removal and the read-only
controller table transition.

## 32. Executed node-only certificate renewal pass

Node-only certificates (created through the node-served add route) are now in
the automatic renewal loop (commit `a2d23cc6`):

| Step | Result |
| --- | --- |
| Node scan | `nodeapi.ListAutoCert` pages `certs.list` with the auto_cert filter |
| Due plan | `noderenewal.Plan` calls `renewal.plan` (threshold-based; no ARI for node-only records) |
| Execution | `noderenewal.RenewRecord` dispatches `renewal.run` by uid/legacy/filename with the node-derived sealer key and a capability built from the node payload; no controller-row seeding or material migration |
| Pass | after the controller-row loop, `internal/cert` scans the local node and every enabled runtime node, skips records covered by a controller row (prevents double renewal), renews due records, and logs/notifies each outcome without aborting; an unavailable module is skipped with a warning |
| Controller rows | keep the existing ARI/threshold path and are never written by the node-only pass |
| Live startup | the AutoCert worker's first run logs "Skip node-only certificate renewal on node 0: ... local module host is not available" because the worker starts before the local module host is initialised; later scheduled runs (every 30 minutes) see the host. UI 200 after deploy |
| Tests | node list/plan/renew, dedupe against controller rows, due/not-due, disabled/offline node, failure continuation, notifications, module-unavailable skip; full CI suite green |

No live ACME renewal was attempted (no test CA). Remaining certificate work:
import and self-signed creation, then material-copy removal and the read-only
controller table transition.

## 33. Executed certificate import route migration

`POST /api/cert_import` now runs on the certificate node module (commit
`e3654bc9`):

| Step | Result |
| --- | --- |
| Handler | `nodehttp.ServeImport` resolves and validates the local certificate/key pair, reads the PEMs and writes through the local node module: an existing node record matched by `ssl_certificate_path` is updated (carrying over filename, challenge/profile, DNS/ACME refs, sync nodes and flags), otherwise one is created. The node validates the pair and records the fingerprint/file metadata |
| Policy | runtime selection and pairs outside the nginx roots answer 400; module failures 409 naming cert-store-node; response is the local Transformer shape; no controller certificate row is written |
| Router | `POST /cert_import` is node-served; discover, sync and self-signed routes remain on the controller artifact |
| Live check | deployed controller: import of a missing path → 400 with the file error; local certificate reads and sites still 200 |
| Tests | import handler, adapter seam and router tests; full CI suite green |

Remaining certificate work: self-signed creation (generate/modify), then the
controller material copy removal and read-only table transition. The
nginx-management import/inventory surface and the site-index/runtime navigation
remain from the other tracks.

## 34. Executed self-signed certificate migration

`POST /api/self_signed_cert` and `POST /api/self_signed_cert/:id` now run on the
certificate node module (commits `cda7228f` and `b4c89db2`):

| Step | Result |
| --- | --- |
| Create | validates name/SAN/key type/validity, generates the pair with the controller crypto helper, creates a metadata-only node record (auto_cert 3, self_signed_config payload) and updates it with the final `<slug>_<legacy_id>` paths and PEM pair; failures delete the record and partial directory; nginx reload and local replica sync are best-effort |
| Modify | requires the self-signed auto-cert record, reuses its paths and key type, regenerates in place, updates name/domains/config/sync ids without changing uid/legacy id |
| Adapter | `CertificateWrite` carries the optional `self_signed_config` payload (ordinary writes keep the stored value) |
| Router | both self-signed routes are node-served; discover, sync and parse-archive remain on the controller artifact |
| Live end-to-end | `POST /api/self_signed_cert` (domains only) → 200 id 2, `/etc/nginx/ssl/smoke-ss_2/fullchain.cer` created (BEGIN CERTIFICATE); modify → 200 name/domains updated, same path; `DELETE /api/certs/2` → 200 and the self-signed directory was removed |
| Regression fix | `buildSelfSignedOptions` indexed `ipAddresses[0]` before checking domains, panicking on domains-only requests; the common name now comes from domains first, then IPs, with domains-only/IP-only tests |
| Tests | create/modify/validation/rollback/runtime rejection/module failure, router coverage, and the regression tests; full CI suite green |

The whole certificate HTTP surface now runs on `cert-store-node` except the
auxiliary discover/sync/parse-archive routes. Remaining certificate work:
remove the controller material copy and make the certificate table read-only.

## 35. Executed site import and runtime inventory migration

Site import and the local site inventory now run on the node module (commits
`4ca1d0e5` and `fc01b1b3`):

| Step | Result |
| --- | --- |
| Node actions | `sites.import` writes the site file and enabled symlink in the node tree, upserts the node site row (namespace/description/sync node) and refuses invalid names/content, a different existing file and ingress-managed rows with stable codes; `sites.inventory` lists the local site files with enabled state |
| Controller client | `internal/modules/nginxmanagement/siteimport` (module activation, local seed, node key 0, strict errors) |
| Handler | `ImportSite` still reads the source inventory/file from the selected runtime node, writes through the local node module and returns the old `{site, warnings}` shape; `GetSiteInventory` uses the node action locally. No controller file or site-row write remains |
| Runtime policy | `/api/site_inventory` and `/api/site_import` were missing from the runtime route allowance (409); both were added and the middleware policy test updated |
| Live check | local `GET /api/site_inventory` → 200 (`default`); with `X-Node-ID: 1` → 200 with the remote site files; `POST /api/site_import` of `/etc/nginx/sites-available/nginxtest.fchscastle.com` → 200, the local site list showed the imported site, then disable + delete cleaned it up. Controller `sites` rows 0; node `sites` 1 (`default`) after cleanup |
| Tests | action/protocol, client, handler fake-seam tests and the middleware policy test; full CI suite green |

Remaining in this track: snippet/access-list/stream imports, `GetNodeInventory`
for the local node, and the remaining site-index/runtime-navigation readers.

## 36. Executed remaining resource imports

Snippet, stream and access-list imports now run on the node module (commit
`a2eec77a`):

| Step | Result |
| --- | --- |
| Node actions | `snippets.import` (file), `streams.import` (file, enabled symlink, node stream row), `access_lists.import` (file, node access-list row from the controller-normalized rules) with stable invalid/conflict codes and identical-import semantics |
| Controller client | `siteimport` gained ImportSnippet/ImportStream/ImportAccessList with the same local node key 0, module activation/seed and strict error mapping |
| Handlers | ImportSnippet/ImportStream/ImportAccessList still read the source inventory/file from the selected runtime node but delegate the writes to the local node module; no controller file or row write remains (asserted in tests) |
| Response shapes | snippet `{name,warnings}`, stream `{stream,warnings}`, access list `{access_list,warnings}`; identical repeat is 200, differing row/file is 409 |
| Deploy | controller and node module rebuilt/redeployed (installed plugin copy refreshed); UI 200, local sites/certs/inventory 200; controller `sites` rows 0 |
| Tests | action/protocol, client, handler fake-seam and middleware coverage; full CI suite green |

Remaining in this track: the local-node `GetNodeInventory` reader, the
certificate material-copy removal/read-only transition, the site-index/runtime
navigation reader and the runtime-node usage reader.

## 37. Executed controller material-copy removal

The D3 cleanup can now drop the controller material copy after verification
(commit `7e8de6ac`):

| Step | Result |
| --- | --- |
| Option | `remove_controller_material` on `POST /api/cert_material/migrate`; after the migration flow a read-only `HasMaterial` probe gates the cleanup |
| Cleanup | only the controller certificate `resource` column is cleared (SQL NULL through the model serializer); the row remains for ARI/scheduler orchestration and the certificate files stay. `updated_at` and every other column are untouched |
| Dry run | with `remove_controller_material` + `dry_run` the result predicts `would_remove` and never writes; verification failure keeps the copy and marks the item failed |
| Response | existing statuses plus `removed`/`would_remove` counters and per-item flags; no material in the result/logs |
| Live check | deployed controller dry run returned `{"dry_run":true,"checked":0,...,"removed":0,"would_remove":0}` (empty certificate table); sites/certs still 200 |
| Tests | DB-fixture tests verify the raw resource column is NULL, the row and other columns are unchanged, dry-run prediction/no-write, owner-without-material failure, skipped nodes keep the copy, mixed results; full CI suite green |

Remaining in the certificate track: enforcing the controller certificate table
read-only (including the auxiliary `cert_sync` route) and the aux discover/sync
routes. Remaining readers: local-node `GetNodeInventory`, site index/runtime
navigation and the runtime-node usage reader.

## 38. Executed certificate sync route migration

`PUT /api/cert_sync` now runs on the certificate node module (commit
`c988927c`):

| Step | Result |
| --- | --- |
| Handler | `nodehttp.ServeSync` validates the payload, resolves the node record by path and writes the pair through the node module with the old nginx test/reload/rollback semantics; identical files take the metadata-only path (no rewrite, no reload). Local-only; runtime selection 400 |
| Controller table | no controller certificate row is written on this path (router test asserts the seeded controller row is intact) |
| Router | `PUT /cert_sync` is node-served; discover, parse-archive and recommendation remain read-only artifact handlers |
| Live check | deployed controller: invalid `PUT /api/cert_sync {}` → 400 "certificate sync is invalid: provide both --cert and --key"; certificate reads and sites still 200 |
| Tests | create/update/identical/runtime rejection/validation/module-failure/rollback and router coverage; full CI suite green |

The certificate HTTP surface is now fully node-owned except the read-only
auxiliary discover/parse-archive/recommendation handlers. Remaining: local-node
node inventory, site index/runtime navigation, runtime-node usage reader, and
the controller table read-only transition (issuance still writes certificate
rows through the ACME flow).

## 39. Executed local node inventory migration

`GET /api/node_inventory` now serves the local full core from the node module
(commit `c8912a8c`):

| Step | Result |
| --- | --- |
| Node action | `inventory.list` scans the node nginx layout into agentapi-compatible entries: sites/streams (available + enabled), snippets (`<conf>/snippets`), access lists (`<conf>/nginx-ui/access`), certificates (`<conf>/ssl`); size/mode/mod_time/sha256, enabled state, 2000-entry bound, kind/name order |
| Controller client | `siteimport.InventoryAll` (local node key 0, ensure/strict); `GetNodeInventory` uses it for the local full core and keeps the agent inventory for a runtime node |
| Runtime policy | `/api/node_inventory` was missing from the runtime route allowance (409); added with the policy test updated |
| Live check | deployed: local `GET /api/node_inventory` → 200 with 3 entries (`default` site, two snippets); with `X-Node-ID: 1` → 200 with the remote agent inventory (two sites) |
| Tests | scanner (empty/kind coverage/enabled/metadata/order/bound), protocol, client and handler selection; full CI suite green |

Remaining readers: the site-check site index / runtime site-navigation path and
the runtime-node certificate usage reader. Remaining certificate work: the
controller table read-only transition once issuance is node-owned.

## 40. Executed runtime certificate usage reader

`referencingNodeIDs` now includes runtime nodes whose configurations load a
certificate (commit `745dce10`):

| Step | Result |
| --- | --- |
| Runtime pass | enabled runtime nodes are loaded, the nginx-management-node site/stream snapshot is read, each configuration file is fetched through the agent and compared with `loadsCertificate`; referencing node ids are merged and deduped with the local result and the namespace sync-id union |
| Failure policy | module unavailable, offline node or unreadable file is logged and that node skipped; no controller site/stream fallback |
| Cache | per-node reference-set cache, 30s TTL, concurrency-safe and bounded (expired-first eviction); successes cached, failures not |
| Local path | unchanged local snapshot + `certs.get_by_path` behaviour; a local-snapshot failure no longer aborts the runtime pass |
| Tests | runtime reference included/excluded, failures, local+runtime merge/dedupe, namespace union, cache reuse/expiry/eviction/race, no controller DB writes; full CI suite green |
| Deploy | controller rebuilt/redeployed; UI 200, local sites/certs/inventory 200. No live runtime reference scenario was available to exercise end-to-end |

Remaining readers: the site-check site index / runtime site-navigation path.
Remaining certificate work: the controller table read-only transition once
issuance is node-owned.

## 41. Executed site-check site source migration

The site-check site list now comes from node-owned inventory instead of the
controller site index (commit `5d2418c5`):

| Step | Result |
| --- | --- |
| Parser | `internal/site.ParseSiteURLs` exposes the existing scanForSite URL rules (server_name/listen/return, included listen files) without touching the cache; scanForSite uses it and keeps the cache behaviour |
| Sitecheck | `CollectSites` reads the local node inventory (`siteimport.InventoryAll`, kind site and enabled), reads each configuration through `nginx.ReadFile` and parses URLs; the controller site index and controller site rows are no longer consulted. An inventory/module failure logs and yields no sites |
| Service | no longer waits for the config-cache initial scan; startup keeps its short module-host retry |
| Live check | deployed: the log reports "Found 3 inventoried files"; the local `default` site is enabled but its configuration has no usable URL (placeholder server_name), so the collected set is still empty. That is site data, not the index dependency |
| Tests | parser (server_name/listen/redirect/includes/cache untouched), enabled-only inventory, multiple URLs, missing inventory, unreadable file, preserved config/probe state, refresh integration; full CI suite green |

Remaining readers: the runtime-node site-navigation path. Remaining certificate
work: the controller table read-only transition once issuance is node-owned.

## 42. Executed cert-store artifact route retirement

The cert-store controller artifact now serves only its read-only auxiliary
routes (commit `ce8a3d9a`):

| Step | Result |
| --- | --- |
| Route table | unregistered cert list/detail/download/add/modify/delete/import/self-signed/sync; recommendation, discover and parse-archive remain. The migrated handlers stay compiled but are no longer mounted |
| Core | the migrated routes remain explicit `certnodehttp` handlers; stale comments/docs updated |
| Tests | artifact route-table test asserts the migrated paths are absent and the auxiliary paths live; middleware sensitive-read fixture mounts the core handler explicitly; full CI suite green after clearing a full Go build cache |
| Deployment lesson | the controller artifact links GORM's go-sqlite3 and must be built with `CGO_ENABLED=1`; a first CGO-free rebuild failed with "Binary was compiled with 'CGO_ENABLED=0', go-sqlite3 requires cgo" and the host answered 502 for `/api/cert_recommendation`. Rebuilding with CGO enabled, refreshing the installed copy and reinstalling the artifact state fixed it |
| Live check | `POST /api/cert_recommendation` → 200 `{"certificate":null}` (artifact auxiliary route), certificate reads 200, sites 200 |

Remaining: the runtime-node site-navigation path and the controller table
read-only transition once issuance is node-owned.

## 43. Executed cert-store manifest trim

The cert-store artifact manifest now claims only the routes it still serves
(commit `1af196c6`):

| Step | Result |
| --- | --- |
| Manifest | `LegacyRoutes` reduced to `/api/cert_recommendation`, `/api/cert_discover_new` and `/api/cert_parse_archive`; the record/file prefixes are core-served and no longer claimed |
| Tests | router externalization asserts the exact auxiliary set; full CI suite green |
| Deploy | controller rebuilt/redeployed, artifact state recreated; installed manifest shows the three auxiliary prefixes |
| Live check | `POST /api/cert_recommendation` → 200 `{"certificate":null}`, certificate reads 200, sites 200 |

Remaining: the runtime-node site-navigation path and the controller table
read-only transition once issuance is node-owned.

## 44. Executed clustersync stream reader migration

Clustersync now enumerates streams from the node snapshot as well (commit
`272a7d48`):

| Step | Result |
| --- | --- |
| Seam | one local node snapshot seam serves both `collectSiteItems` and `collectStreamItems`; snapshot failures propagate, no controller row fallback |
| Streams | `collectStreamItems` reads node-owned streams (path/namespace id/sync ids/remote_enabled), filters by numeric namespace id, keeps file reads/BaseDir/ordering/skip behaviour; the controller namespace policy still supplies names/post-sync actions |
| Enabled intent | remote-deploy namespaces use the snapshot `remote_enabled`; local namespaces use the streams-enabled symlink check on the controller host (the local node) — same as before |
| Tests | node-only stream synced from an empty controller table, controller-only ignored, namespace filter, remote/local enabled, unreadable file, snapshot failure, shared snapshot seam, one injected snapshot for sites+streams; full CI suite green |
| Deploy | controller rebuilt/redeployed; sites/certs 200; `/api/streams` initially 500 because the Docker controller lacked `/etc/nginx/streams-available` (environment data, unrelated to the change); creating the empty streams dirs made it answer 200 |

Remaining: the runtime-node site-navigation path and the controller table
read-only transition once issuance is node-owned.

## 45. Executed runtime site-navigation read

`GET /api/site_navigation` for a selected runtime node now reads and probes the
node's own site inventory (commit `17e9199c`):

| Step | Result |
| --- | --- |
| Parser | `internal/siteurl` holds the neutral URL parser (server_name/listen/return, included listen files); `internal/site.ParseSiteURLs` delegates, so the node module does not import the site cache |
| Node action | `navigation.list`: enabled site inventory → parse → bounded HTTP GET probes (5s, redirects ≤3, concurrency 4), returning status/status_code/response_time/last_checked/error; invalid/unreadable entries skip, deterministic ordering |
| Handler | runtime navigation maps the node entries to `SiteInfo` (no controller site-id filter); the local site-check service view, read-only redaction and response shape are unchanged. The navigation websocket is unchanged |
| Live check | with `X-Node-ID: 1`: 200 with `nginxtest.fchscastle.com` online (200, 33ms) after refreshing the remote agent module; local navigation still 200 |
| Tests | parser (server_name/listen/return/includes), action probing/errors/concurrency/order, client, handler runtime/local selection + redaction; full CI suite green |

Remaining: the navigation websocket runtime feed and the controller table
read-only transition once issuance is node-owned.

## 46. Executed runtime navigation websocket feed

The site-navigation websocket now follows the runtime/Host split (commit
`72322845`):

| Step | Result |
| --- | --- |
| Runtime session | reads `navigation.list` from the node module, sends the initial snapshot, polls on the site-check interval (60s fallback) and sends updates; a client refresh triggers an immediate refetch; fetch errors are logged and the session stays open |
| Isolation | no controller site-id filter and no controller site-check broadcasts; runtime clients are not registered in the shared WS manager. Local sessions keep the service feed unchanged |
| Redaction | read-only service-token redaction still applies per client |
| Lifecycle | the poller is context-canceled and joined before the connection closes; initial snapshot is written before polling |
| Tests | initial/poll/refresh/fetch-error/session-stop/redaction/local feed and ignore-controller-broadcast cases; full CI suite green |
| Live check | dialing `/api/site_navigation_ws` with `X-Node-ID: 1`: initial message with `nginxtest.fchscastle.com` online (200) |

Remaining: the controller certificate table read-only transition (issuance
still writes certificate rows as orchestration metadata).

## 47. Migration completion status

The three tracks are complete and verified on the local Docker controller and the
192.168.2.30 runtime agent:

| Track | Delivered |
| --- | --- |
| Certificate store | every certificate record/file/renewal HTTP path runs on `cert-store-node` (list/get/download/create/update/delete/import/self-signed/sync/renewal), with integer legacy ids allocated per node, node-owned material/files, the verified controller-copy removal option and strict no-fallback errors. The controller artifact keeps only read-only recommendation/discover/parse-archive routes and claims only those prefixes |
| nginx-management | the controller artifact is retired; sites/streams/access lists/snippets, imports, local inventory, ingress site writes, sitecheck configs/health state, site navigation (HTTP and websocket, local and runtime) run on `nginx-management-node` |
| Core readers | ingress apply, clustersync sites and streams, sitecheck's site source, site navigation and certificate usage (local + runtime nodes) read node-owned data; controller tables are no longer read for these paths |

Verification evidence is recorded in §1–§46: full CI suites per slice, live route
smoke tests on the Docker controller, a live remote import/cleanup on
192.168.2.30, live certificate create/modify/delete/self-signed flows, live local
and runtime navigation (HTTP and websocket) and the runtime inventory reads.

Follow-up outside the three tracks: ACME certificate **issuance** still runs in
the controller/ACME artifact and writes controller certificate rows as issuance
orchestration metadata, so the controller certificate table is not yet enforced
read-only. The controller remains the configuration/orchestration plane; moving
issuance records fully to the node is a separate project.


