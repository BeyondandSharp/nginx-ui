# Core Migration Notes

This page records what changed when the controller/agent split became the
core/modules/frontend split. It is for operators upgrading an installation and
for developers porting code onto the branch.

## Concepts

| Before | After |
| --- | --- |
| Controller, agent, runtime node | core (full or headless profile), node |
| Local plugin, collector module | module |
| Plugin list APIs per node kind | one module registry |

A node is a core plus the modules installed on it. A full core serves the
frontend; a headless core runs the same modules without the database and UI.

## Environment

| Variable | Meaning |
| --- | --- |
| `NGINX_UI_MODULES_DIR` | Bundled module artifacts, layout `<goos>-<goarch>/<binary>` |
| `NGINX_UI_PLUGINS_DIR` | Module install root of this core (default `/etc/nginx-ui/plugins`) |
| `NGINX_UI_MODULE_DATA_ROOT` | Per-module data directories (default `/etc/nginx-ui/module-data`) |
| `NGINX_UI_MODULE_AUDIT_PATH` | Optional audit log path for sensitive module actions |
| `NGINX_UI_PLUGIN_PUBLIC_KEY` | Optional Ed25519 key for third-party plugin signatures |

A module process also receives `NGINX_UI_MODULE_NAME`,
`NGINX_UI_MODULE_VERSION`, `NGINX_UI_MODULE_DATA_DIR` and
`NGINX_UI_SETTING_<KEY>` for every declared setting.

## APIs

| Endpoint | Purpose |
| --- | --- |
| `GET /api/modules/registry` | Modules of the selected node, including bundled modules not installed |
| `GET /api/modules/navigation` | Node kind, feature flags, module menus and unsupported pages |
| `GET/PUT /api/modules/<name>/settings` | Settings schema and values |
| `DELETE /api/modules/<name>` | Uninstall |
| `POST /api/modules/<name>/enable`, `/disable`, `/rollback`, `/restart` | Lifecycle |
| `GET /api/modules/<name>/http/<path>` | Module page or HTTP API |
| `POST /api/module-api/<path>` | Manifest-declared module routes |

## Behavior changes

- **Disable keeps the artifact.** Disabling a module keeps its files and data
  directory; uninstalling removes both. Before, disable removed the files on a
  headless node.
- **Module pages render inside the shell** at `/module/<name>`.
- **Menus and features come from the registry.** A module that is disabled or
  unhealthy disappears from the navigation, and its feature flag turns off.
- **Permissions are enforced on both node kinds.** An `http` action needs the
  `http` permission; any other action needs `action`; a sensitive action also
  needs `secrets` and is audited.
- **A module owns its data directory.** The core database is not exposed to
  modules.
- **Installing a bundled module is on demand.** The first feature call installs
  it from `NGINX_UI_MODULES_DIR`; the module manager can also install it.
  Uninstalling a bundled module removes it from the node, but the next feature
  call installs it again. Uninstall is persistent for third-party plugins.
- **Contract changes reinstall.** A changed permission, route, menu, feature or
  dependency reinstalls the module even when the version did not change.

## Build and release

```bash
GOOS=linux GOARCH=amd64 bash .github/scripts/build-modules.sh
```

The release pipeline builds modules for the container platforms and the Docker
image copies them into `/etc/nginx-ui/modules`. The demo image does not bundle
modules; features fall back to their in-process implementation there.

## Compatibility

- Modules installed in the old per-module directories are not migrated. The
  controller reinstalls them on demand.
- `internal/localmodules` and the per-module hosts inside `internal/agent` are
  gone; `internal/coremodules` is the only host.
- Module Management is the single UI for built-in modules and artifact
  modules. `api/modules` exposes the registry, artifact installation, enable,
  uninstall and purge; `api/plugins` remains a compatibility alias for the
  local module host.
- Log indexing and analytics remain in the core and stay unavailable on a
  headless node.
- Local certificate issuance still runs in the core; issuance on a node uses
  the `acme-node` module.

## Verification

```bash
GOWORK=off go build -tags=unembed ./...
GOWORK=off go test -tags=unembed -race -count=1 ./...
```

Frontend:

```bash
bun run lint
bun run typecheck
bun run build
```
