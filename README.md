<div align="center">
      <img src="resources/logo.png" alt="Nginx UI Logo">
</div>

# Nginx UI Lite

English | [简体中文](README.zh-CN.md)

**Nginx UI Lite** is a fork of [Nginx UI](https://github.com/0xJacky/nginx-ui), a web interface for
managing NGINX configurations, certificates, logs, upstreams and nodes. It keeps the upstream web
UI, API, plugins and feature set, and adds a lightweight agent for managing NGINX on remote nodes
together with its own versioning, release and container workflows.

| | |
|---|---|
| Upstream base | Nginx UI **v3.3.0** (`internal/version/upstream.go`) |
| Version | **0.4.0** (`VERSION`) |
| License | AGPL-3.0 (`LICENSE`) |

General documentation of the Nginx UI interface — sites, streams, upstreams, certificates, plugins,
MCP, CLI and configuration reference — is the upstream documentation at
[nginxui.com](https://nginxui.com) (its sources live in `docs/`). This README covers what is
specific to this fork.

## Table of contents

- [What is different from upstream](#what-is-different-from-upstream)
- [Build from source](#build-from-source)
- [Run controller and agent](#run-controller-and-agent)
- [Windows agent](#windows-agent)
- [Agent upgrades](#agent-upgrades)
- [Versioning, release and CI](#versioning-release-and-ci)
- [Development and tests](#development-and-tests)
- [Syncing with upstream](#syncing-with-upstream)
- [Repository layout](#repository-layout)
- [License and credits](#license-and-credits)

## What is different from upstream

### Standalone lightweight agent

- `cmd/agent` builds `nginx-ui-agent`, a small static binary that keeps no database, no user
  accounts and no web UI. It only exposes the primitives a controller needs to manage NGINX on that
  host: nginx status and control (`nginx -t`, reload, restart), configuration read and validation,
  site facts, atomic file transactions with test/reload/rollback, certificate sync records,
  upstream probing, raw NGINX logs, whole-tree configuration restore, self-upgrade and agent info.
- It speaks agent protocol 2 (`internal/agentproto`) and authenticates controller requests with
  signed HTTP messages (`internal/nodeauth`): the shared Node Secret first, then paired Ed25519 keys
  that the controller assigns through the node's pairing endpoint.
- The full `nginx-ui` binary can still run in agent mode: `nginx-ui agent serve` (protocol 1,
  `internal/agentmode`). The controller recognizes both protocols and maps the agent primitives to
  the UI capabilities the web interface uses.

### Controller-side dispatch and node-aware UI

- With a standalone agent node selected, a request is forwarded to the agent only when the agent
  serves that primitive. Everything that belongs to the controller — certificates and their
  issuance/renewal, backups, plugins and the plugin webapp bundles, the live event bus, the NGINX
  directive catalog, settings and templates — is answered locally by the controller, so those pages
  keep working while an agent node is selected (`api/agentnode/`, `internal/agentnode`).
- The web interface reads the node capabilities and hides what the selected node cannot serve: log
  indexing and log analysis, site navigation and health checks, maintenance mode, one-click HTTPS
  onboarding, streams, access lists and password files where the node has no endpoint, and the
  feature differences of the agent upgrade page.
- Read-only users may read the controller-owned endpoints the node pages call
  (`GET /api/agent/info`, `GET /api/agent/cert_sync/status`); the demo-mode and write-access rules
  are enforced against the original caller before anything is forwarded.

### Backup restore to a node

- The Backup page can push a backup to standalone agent nodes (`POST /api/backup/restore_node`,
  `app/src/views/backup/components/RestoreToNode.vue`). The node needs the `restore` capability;
  the controller replaces the node's whole NGINX configuration tree through
  `POST /api/agent/restore` (leaving out `conf.d/nginx-ui.conf` so an agent never starts serving
  the controller's own reverse-proxy configuration), runs `nginx -t` and reloads. Up to four nodes
  are handled at once, each with its own result so partial failures are visible.
- The same dialog can import records from the backup database into the controller without
  overwriting existing rows. Replica, encrypted and delegated cross-instance references are cleared,
  certificate files are copied inside the controller, and the result lists the inserted, skipped
  and failed counts per table.

### Plugins use the upstream version

- The Lite version is what the operator sees (`nginx-ui -v`, the web interface), but the plugin
  system answers with the upstream release this build is based on:
  `internal/version/upstream.go` `UpstreamVersion`. It is used for the `min_nginx_ui_version` gate,
  the catalog releases offered for a plugin, `NGINX_UI_VERSION` and the host version in the plugin
  handshake (`internal/plugin/semver.go`).
- Bump `UpstreamVersion` when a newer upstream release is merged; see
  [Syncing with upstream](#syncing-with-upstream).

### Fork tooling and packaging

- CI/CD runs on Forgejo Actions in `.forgejo/` (release, container publish, promote and delete
  workflows; see `.forgejo/README.md`). The upstream `.github` directory is intentionally absent.
- `Dockerfile.agent` builds the remote-agent image: the standalone agent and the NGINX it manages,
  with no UI, no database and no user accounts (ports 80, 443 and 9000). It runs on
  `nginx:alpine-slim` and keeps only the njs and image-filter dynamic modules; geoip, xslt and acme
  are not in the image. `Dockerfile.alpine` and `Dockerfile.trixie` build the controller image from
  source (frontend, static backend and the bundled DNS-01 plugin); `Dockerfile` remains the
  prepared-context image definition.
- `install-central.sh` installs the controller and/or an agent on Linux (systemd, OpenRC or SysV
  init): `-c` controller only, `-a` agent only, both by default. It configures the controller on
  `--controller-port` (default 9000) and the agent on `--agent-port` (default 9001) as
  `nginx-ui --config .../app.ini agent serve`, and when both are installed on one host it registers
  the agent in the controller. `-l FILE` installs from a local Linux tarball (for example a release
  archive built by this repository); otherwise the archive of the selected channel is downloaded.
- The standalone agent also runs on Windows as a native service, installed with
  `scripts/install-agent-windows.ps1`; see [Windows agent](#windows-agent).
- `scripts/sync-version.sh` propagates `VERSION` to `app/package.json` and the Helm chart
  (`charts/nginx-ui/Chart.yaml`); `--check` verifies they agree.

## Build from source

Prerequisites:

- Go **1.27.5** or newer, as required by `go.mod`
- [Bun](https://bun.sh) — see the `packageManager` field of `package.json` (Bun 1.5.0)
- `musl-gcc` only for a fully static Linux build

```shell
# 1. Frontend (embedded into the Go binary from app/dist)
bun install
bun run build

# 2. Version stamping: derived files and internal/version/version.gen.go
sh scripts/sync-version.sh
go generate ./cmd/version/

# 3. Backend
go build -tags=jsoniter \
  -ldflags "-s -w -X 'github.com/0xJacky/Nginx-UI/settings.buildTime=$(date +%s)'" \
  -o nginx-ui main.go
```

Static Linux binary (fully linked, as used in production):

```shell
CGO_ENABLED=1 CC=musl-gcc go build -trimpath -tags=jsoniter \
  -ldflags "-s -w --extldflags '-static' -X 'github.com/0xJacky/Nginx-UI/settings.buildTime=$(date +%s)'" \
  -o nginx-ui main.go
```

Standalone agent:

```shell
scripts/build-agent.sh --version "v$(cat VERSION)+agent.$(date -u +%Y%m%d%H%M)" --os linux --arch amd64
# → dist/nginx-ui-agent-linux-amd64 (use --out <path> to choose the output file)
```

`go build -tags=unembed ./...` builds the backend without the embedded frontend, which is enough
for running the Go tests before a frontend build exists.

## Run controller and agent

Controller:

```shell
nginx-ui --config /usr/local/etc/nginx-ui/app.ini
```

The first visit to `http://<host>:9000` (the default `[server] Port`) opens the installation wizard
to create the administrator account. `app.example.ini` documents all settings.

Standalone agent (protocol 2): prepare `app.ini` on the node,

```ini
[server]
Port = 9000

[node]
Name = <node name>
Secret = <node secret>
```

and start:

```shell
nginx-ui-agent --config /etc/nginx-ui/app.ini
```

Then add the node in the controller under Preferences → Nodes with the same URL
(`http://<host>:9000`), name and Node Secret.

Legacy agent mode (protocol 1) of the full binary:

```shell
nginx-ui --config /etc/nginx-ui/app.ini agent serve
```

The node secret of this mode is generated on the node at first start; read it with
`nginx-ui agent info --secret` and paste it into the controller's Add Node form. The
"Connect an Agent" guide in the node settings panel shows this flow.

Container images: the controller image variants expose the usual NGINX and nginx-ui ports (80, 443,
9000). The remote-agent image needs an `app.ini` with the node name and secret mounted at
`/etc/nginx-ui`, and keeps `/etc/nginx` (sites and `ssl/`), `/etc/nginx-ui` and `/var/log/nginx`
on volumes:

```yaml
services:
  agent:
    image: beyondandsharp/nginx-ui-lite:<tag>-agent
    restart: unless-stopped
    ports: ["80:80", "443:443", "9000:9000"]
    volumes:
      - ./nginx:/etc/nginx
      - ./nginx-ui:/etc/nginx-ui
      - ./logs/nginx:/var/log/nginx
```

An empty `/etc/nginx` volume is seeded from the image on first start. The `-agent` image has no web
interface.

## Windows agent

The standalone agent builds and runs on Windows as a native service (`windows/amd64` and
`windows/arm64`). Supported versions are Windows 10 or later and Windows Server 2016 or later (the
Go 1.27 toolchain baseline); the port is tested on Windows Server 2025 with nginx 1.30 for Windows.
There is no Windows container image — use the native installer below.

Install from an elevated PowerShell 5.1 session with `scripts/install-agent-windows.ps1`, using
`nginx-ui-agent-windows-amd64.exe` from the release assets or a binary built with
`scripts/build-agent.sh --version <version> --os windows --arch amd64`:

```powershell
powershell -ExecutionPolicy Bypass -File .\install-agent-windows.ps1 `
  -BinaryPath .\nginx-ui-agent-windows-amd64.exe -SeedNginxConf
```

The script copies the binary to `C:\Program Files\nginx-ui-agent`, creates the data directory
`C:\ProgramData\nginx-ui` with its ACL limited to SYSTEM and Administrators, and writes `app.ini`
only when it does not exist (printing the generated Node Secret when it creates one). It registers
the service with `nginx-ui-agent.exe service install --config <absolute path>`, opens the inbound
TCP port in Windows Firewall, starts the service and waits for
`http://127.0.0.1:<port>/healthz`. Re-running it stops and removes the existing service, replaces
the binary, keeps `app.ini` and restarts the service. `-Uninstall` stops and removes the service,
the install directory and the firewall rule, keeping the data directory unless `-Purge` is given.
`-InstallDir`, `-DataDir`, `-NginxDir`, `-Port` (default 9000), `-NodeName` and `-NodeSecret`
override the defaults.

The service (`nginx-ui-agent`, display name "Nginx UI Agent") starts automatically and the Service
Control Manager restarts it after a failure. It runs as LocalSystem and writes its log to
`C:\ProgramData\nginx-ui\nginx-ui-agent.log`; console runs use
`nginx-ui-agent.exe --config <path>` and log to stderr. `Get-Service`, `Start-Service`/`Stop-Service`
or `nginx-ui-agent.exe service uninstall` manage the service.

The agent stores its configuration and state in the data directory, so that directory must stay
writable by the service (LocalSystem). The installer writes `[nginx] SbinPath` (default
`C:\nginx\nginx.exe`), and the agent derives the nginx prefix from it and resolves relative
`nginx -V` paths against it. `-SeedNginxConf` backs up an existing `<NginxDir>\conf\nginx.conf`
(default `C:\nginx\conf\nginx.conf`) to `nginx.conf.bak-<timestamp>`, writes a minimal
configuration and creates `conf.d`, `sites-available`, `sites-enabled`, `streams-available`,
`streams-enabled` and `ssl` under `<NginxDir>\conf`. On Windows every enabled site, stream and
`conf.d` file must end in `.conf`: a
bare `*` include also matches `.` and `..`, which nginx then fails to read as a configuration file,
so the seeded configuration includes `conf.d/*.conf`, `sites-enabled/*.conf` and
`streams-enabled/*.conf`. The stock nginx for Windows `nginx.conf` includes neither directory.

Windows differences:

- Load average is always zero, and metrics Windows does not expose (network fifo/error/drop
  counters, swap cached, virtualization role, some CPU topology fields) are zero or empty.
- Enabling a site or stream creates a symlink when the process may create one; otherwise it writes
  a copy of the target as a regular file and reconciles that copy like any other file.
- POSIX file modes are not tracked; a write is a no-op when its content is unchanged.
- Log rotation: nginx for Windows holds its access and error logs open without delete sharing, so
  renaming a live log is blocked by nginx itself, not by the agent (which opens log files with
  delete sharing). Rotate with copy-and-truncate instead; the agent's live tail follows the
  truncation without replaying content. `nginx -s reopen` only works when issued by the same
  account that runs nginx (the agent runs as LocalSystem).
- Restoring a backup taken from a Linux node onto a Windows node requires a Windows-compatible
  archive (`nginx.conf` with Windows paths and no `modules` symlink to `/usr/lib/nginx/modules`);
  a Windows node's own backup restores normally. The controller rewrites enabled links in the
  archive to `.conf` for a Windows target.
- Wildcard certificate directories use `#` instead of `*` in file names, and paths are
  case-insensitive.

Publish a Windows agent package into the controller's release directory with the `windows` target
OS (also accepted as `--os windows`):

```shell
OUT_DIR=/usr/local/share/nginx-ui/agent-releases \
  scripts/build-agent-release.sh "v$(cat VERSION)+agent.$(date -u +%Y%m%d%H%M)" amd64 stable windows
# → nginx-ui-agent-windows-amd64.exe and a manifest.json entry with "os": "windows"
```

The script records the artifact through `scripts/agent-manifest.py`; pass `--os windows` when
merging an artifact by hand, and `--verify` checks the recorded `os` of every entry. The release
workflow also builds `nginx-ui-agent-windows-amd64.exe` and
`nginx-ui-agent-windows-arm64.exe`.

## Agent upgrades

The controller never downloads agent releases from the internet. It serves standalone-agent upgrades
from a local release directory: `[node] AgentReleaseDir`, default
`/usr/local/share/nginx-ui/agent-releases`, holding `manifest.json` and the binaries. Build and
record a release with:

```shell
# into the controller's release directory (default <repo>/dist/agent-releases for local use;
# override with OUT_DIR)
OUT_DIR=/usr/local/share/nginx-ui/agent-releases \
  scripts/build-agent-release.sh "v$(cat VERSION)+agent.$(date -u +%Y%m%d%H%M)" amd64 stable
```

`scripts/build-agent-release.sh` builds `cmd/agent` and updates the manifest through
`scripts/agent-manifest.py`. Agent versions have the form `v<version>+agent.<YYYYMMDDHHMM>` and
carry a channel (`stable`, `prerelease` or `dev`); pass `windows` as the target OS to publish a
Windows binary (see [Windows agent](#windows-agent)).

On the Upgrade page of an agent node the controller lists the releases from that manifest, saves the
channel and pushes the chosen binary. The agent replaces itself, and a watchdog rolls the binary
back if the new version does not report the target version in time
(`[node] AgentUpgradeDeadlineSeconds`, default 120 seconds, range 30–600). Upgrades require a paired
node; `[node] AgentUpgradeAllowLegacy` is a development-only switch.

## Versioning, release and CI

- `VERSION` is the only place the version is set. `./version.sh bump <version>` writes it, syncs the
  derived files (`scripts/sync-version.sh`), builds the frontend and runs `go generate`.
  `scripts/sync-version.sh --check` reports derived files that are out of date.
- Release tags must be `v<version>` (or `<version>`) and agree with `VERSION`. The Forgejo release
  workflow (`.forgejo/workflows/release.yml`) runs `.forgejo/release/preflight.sh` before
  publishing and `.forgejo/release/prepare.sh` to build the assets: `nginx-ui-<NAME>.tar.gz` static
  binaries, `app-dist.tar.gz`, `nginx-ui-agent-linux-amd64` and `nginx-ui-agent-linux-arm64` (raw
  standalone agent binaries), `nginx-ui-agent-windows-amd64.exe` and
  `nginx-ui-agent-windows-arm64.exe` (Windows agent binaries), and `SHA256SUMS`.
- Container images are built by `.forgejo/workflows/docker-publish.yml` from `Dockerfile.alpine`,
  `Dockerfile.trixie` and `Dockerfile.agent`. Repository settings, variables and tag rules are
  described in `.forgejo/README.md`.

## Development and tests

- Go tests (CI-equivalent command, see `AGENTS.md`):
  `GOWORK=off go test -tags=unembed -race -cover -count=1 ./...`
- Frontend: `bun run typecheck`, `bun run lint`, and
  `cd app && bun test --isolate --define import.meta.env.DEV=false tests`. `bun run dev` starts the
  Vite dev server (it proxies `/api` to `VITE_PROXY_TARGET`, default `http://localhost:9001`).
- Code style and project conventions are described in `AGENTS.md`.
- `nginx-ui ctl` manages a running instance through its API from the command line — tokens, nodes,
  certificates, users, nginx control and generic API requests. See `docs/guide/cli.md`.

## Syncing with upstream

Remotes:

- `upstream` → `https://github.com/0xJacky/nginx-ui.git`
- `origin` → this fork

```shell
git fetch upstream --tags
git merge upstream/dev      # or a release tag, e.g. v3.3.0
```

When resolving conflicts, keep the Lite behavior and take upstream's new work:

- agent-mode gating in `internal/kernel/boot.go`, the standalone-agent dispatch registry
  (`api/agentnode/`, `internal/agentnode/`) and the exported controller-side handlers used by
  dispatch (for example `api/cert_deploy/cert_deploy.go`)
- hijacked-connection tracking and the capped graceful drain in `main.go`
- `VERSION` as the single version source (`app/package.json`, `charts/nginx-ui/Chart.yaml` follow it)
  and the plugin host version in `internal/version/upstream.go`
- after the merge, set `UpstreamVersion` in `internal/version/upstream.go` to the merged upstream
  release and run the Go and frontend test suites above

## Repository layout

| Path | Description |
|---|---|
| `main.go`, `api/`, `internal/`, `model/`, `router/`, `settings/`, `template/` | Go backend (Nginx UI plus the Lite additions) |
| `cmd/agent/` | Standalone lightweight agent (`nginx-ui-agent`, protocol 2) |
| `internal/agentmode/`, `internal/agentproto/`, `internal/agentnode/`, `internal/agentupgrade/`, `internal/nodeauth/`, `api/agentnode/` | Agent protocols, controller-side dispatch, pairing and upgrades |
| `api/backup/restore_node.go`, `internal/backup/`, `internal/backup/filetree/`, `cmd/agent/restore.go` | Backup import and restore-to-node |
| `internal/version/upstream.go` | Upstream release the plugin system reports |
| `app/` | Vue 3 + TypeScript frontend, embedded into the binary (`app/dist`) |
| `scripts/` | `sync-version.sh`, standalone agent build and manifest scripts, Windows installer `install-agent-windows.ps1` |
| `.forgejo/` | Forgejo Actions workflows and release hooks |
| `Dockerfile`, `Dockerfile.alpine`, `Dockerfile.trixie`, `Dockerfile.agent` | Controller and remote-agent images |
| `charts/nginx-ui/` | Helm chart (version synced from `VERSION`) |
| `docs/`, `resources/` | Documentation sources and assets |
| `install-central.sh`, `install.sh` | Linux installer for controller/agent (Lite) and the upstream installer |
| `VERSION`, `version.sh` | Version source and maintenance script |

## License and credits

Nginx UI Lite is licensed under the GNU Affero General Public License v3.0 — see [LICENSE](LICENSE).
Nginx UI was created by [0xJacky](https://jackyu.cn/), [Hintay](https://blog.kugeek.com/) and
[Akino](https://github.com/akinoccc), and is developed with its contributors at
[0xJacky/nginx-ui](https://github.com/0xJacky/nginx-ui); this fork is maintained by BeyondandSharp.
Upstream documentation is available at [nginxui.com](https://nginxui.com). The Chinese translation
of this README is [README.zh-CN.md](README.zh-CN.md); translations of the upstream README are kept
under `resources/readme/`, and the upstream documentation sources under `docs/` (including
`docs/zh_CN` and other locales).
