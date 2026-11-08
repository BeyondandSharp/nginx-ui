# Module Externalization Plan

Status: complete. Every optional controller module now ships as an artifact
instead of being compiled into the core. The core keeps the state a module
cannot own (delivery, recording, collectors, authentication, MCP transport) and
exposes it through least-privilege storage grants.

| Module | Artifact | Core keeps | Phase |
| --- | --- | --- | --- |
| `license` (pilot) | `nginx-license-module` | — | first pilot |
| `geoip` (pilot) | `nginx-geoip-module` | GeoIP database reader | first pilot |
| `notify` | `nginx-notify-module` | delivery, notification/channel providers, test-message route | 1 |
| `metrics-display` | `nginx-metrics-display-module` | collector, analytics history, node map, `GET /api/node`, runtime-node fallback | 2 |
| `audit` | `nginx-audit-module` | recording, JSONL file, rotation, retention, module-action entries | 3 |
| `ai` | `nginx-ai-module` | authentication, service tokens, MCP transport, session/config providers | 4 |
| `selfcheck` | `nginx-selfcheck-controller-module` | setup routes, runtime-node fallback | 5 |
| `terminal` | `nginx-terminal-controller-module` | authentication, caller gates, demo refusal, runtime-agent PTY proxy | 6 |
| `upgrade` | `nginx-upgrade-module` | upgrade execution (`internal/upgrader` -> risefront restart) | 7 |

## Common pattern

Every migrated module uses the same steps. They are now implemented for every
externalized module and are the checklist for the next capability.

1. Build an artifact under `cmd/plugins/<name>`.
2. Declare a manifest:
   - `permissions`: `http`, `websocket` or `database` as needed;
   - `legacy_routes`: the API prefixes the module owns;
   - `capabilities`/`provides`: `store:<collection>` for data access;
   - `pages`/`menu`: frontend routes and navigation.
3. Register explicit routes in `router/routers.go` for each migrated prefix so
   Gin runs the authentication middleware and `LegacyDispatch` before 404.
4. Add an artifact installer in `api/plugins/bundled_controller.go`.
5. Remove the builtin from `internal/builtinmodules`.
6. Add a test fixture that builds and installs the artifact before the router
   test matrix runs.
7. Verify disable, remove, remove + purge, and reinstall.
8. Run the full backend suite and the frontend checks.

Definition of done for one module:

- authenticated HTTP and WebSocket flows keep the same status codes and payloads;
- unauthenticated and invalid-token requests are still rejected;
- secure-session and interactive-user rules are unchanged;
- module data is reachable through storage grants only;
- remove keeps configuration, `purge` removes module-private data;
- the builtin is absent from `builtinmodules`;
- Module Management lists the module as external and enabled;
- artifact build and install are covered by a test or CI step.

## Phase 1: notify — done

Why first: it was the smallest remaining module with a complete storage contract
already bootstrapped by `notifystore.Bootstrap`.

Delivered:

- `cmd/plugins/notify` and `internal/modules/notify/moduleapi`: notification
  list/get/delete/delete-all and external-notification channel CRUD through the
  storage gateway only. The handler package links `storageapi`, `modulekit` and
  the standard library, so the artifact carries no Gin, GORM or core settings.
- Manifest: `http`, `database`, `secrets`; pages `/notifications`; legacy
  prefixes `/api/notifications` and `/api/external_notifies`; grants
  `store:notify/notifications` and `store:notify/channels`.
- Core keeps `notifystore.Bootstrap`, `internal/notification` delivery and the
  test-message route (`internal/modules/notify/testmessage`), which stays out of
  the module dispatcher.
- Mutations keep the builtin gates: channel create/update/delete and the test
  route require an interactive, secure session outside demo mode. Notification
  deletes keep the builtin policy (any authenticated caller); a write-scoped API
  token still deletes, a read-only token is rejected by the shared write-scope
  rule.
- `PUT`/`PATCH` channel updates were added next to the legacy `POST` because the
  frontend `useCurdApi` updates with `PUT`.
- Router matrix: payload shapes, filters, pagination, channel versions, secrets
  redaction for read-only tokens, missing-secret-grant rejection,
  disable/enable, remove, remove + purge, reinstall, post-removal 404, delivery
  after removal.

## Phase 2: metrics-display — done

Why second: the API is HTTP plus WebSocket, and the module WS gateway exists.

Delivered:

- `cmd/plugins/metrics-display` and `internal/modules/metricsdisplay/moduleapi`:
  `GET /api/analytic/init` and the `/api/analytic`, `/api/analytic/intro`,
  `/api/analytic/nodes` streams, with the previous payloads and cadence.
- The collector state, analytics history and node map stay in the core and are
  exposed through a read-only `metrics/analytics` and `metrics/nodes` provider
  (`internal/modules/metricsdisplay/store`).
- Manifest: `http`, `websocket`, `database`, `ui`; pages `/dashboard`; feature
  `dashboard`; capability `metrics` scoped to the node; grants
  `store:metrics/analytics` and `store:metrics/nodes`.
- `GET /api/node` stays core-owned. A runtime (minimal-agent) node does not host
  the artifact, so `/api/analytic/init`, `/api/analytic` and
  `/api/analytic/nodes` fall back to the pre-migration controller-served
  handlers (`internal/modules/metricsdisplay/analytic/runtime.go`). The intro
  stream keeps its pre-migration 409 on runtime nodes because it only renders
  controller-local data; that probe feed is a full-node feature.
- WebSocket artifact processes now receive the storage gateway environment and
  the original path/query, so a module can serve several endpoints.

## Phase 3: audit — done

Why third: recording starts before the module host and cannot move into a
request-triggered artifact.

Delivered:

- `cmd/plugins/audit` and `internal/modules/audit/moduleapi`: `GET
  /api/audit/events`, `GET /api/audit/events/export` (jsonl/csv, same filenames,
  headers and 10 000-entry cap) and `GET /api/audit/module-actions`.
- Request recording, the JSONL audit file, rotation and retention stay in the
  core. `auditmodule.Bootstrap` runs from `InitAfterDatabase`, is independent of
  the artifact and keeps recording when the module is removed.
- A read-only storage provider exposes `audit/events` and
  `audit/module-actions` (`get`/`list`/`count`); the broker and the provider
  reject every write, so the artifact cannot modify the trail.
- Manifest: `http`, `database`; legacy prefix `/api/audit`; no write grants.
- `modulehttp.Envelope` gained optional response headers for the export
  `Content-Disposition`.

## Phase 4: ai — done

Why last: it depends on LLM sessions, MCP endpoints, service tokens, database
state and streaming.

Delivered:

- `cmd/plugins/ai` with `internal/modules/ai/moduleapi`, `store` and
  `llmclient`: session CRUD/duplicate, the legacy `/api/llm_messages` endpoints,
  chat-model settings, provider model listing, title generation, the
  code-completion flag and WebSocket, and the streaming `POST /api/llm` SSE
  frames.
- Streaming transport: `http_stream` is a variant of the `http` action. The core
  starts the artifact once per request, reads a typed `ModuleStreamStart` line
  and relays raw body bytes, flushing as they arrive. A client disconnect
  cancels the request context and kills the process, which cancels the upstream
  provider call. A start line without `"stream": true` is a buffered answer and
  is written exactly like an `http` envelope.
- Core keeps authentication, service-token verification, MCP transport and
  management routes, and exposes `ai/sessions` and `ai/config` through
  least-privilege providers (API tokens travel in `Secrets`).
- Manifest: `http`, `websocket`, `database`, `secrets`; `provides: ai`; legacy
  prefixes `/api/llm`, `/api/llm_sessions`, `/api/llm_messages`,
  `/api/code_completion`, `/api/generate_title`.
- Routes keep their old groups: streaming and local completion on the local
  group, session routes on the authenticated proxy group, code completion on the
  local WebSocket group, MCP on the core root.
- The router matrix covers SSE frames, client-disconnect cancellation, sessions,
  chat models (including the step-up gate), model listing against a mock
  provider, title generation, the code-completion flag and WebSocket, MCP auth,
  scopes and revocation, module lifecycle and unrelated authentication after
  removal.

## Phase 5: selfcheck — done

Why last: it mixes two surfaces that cannot move into an artifact. The setup
routes run before the instance is configured, and a runtime (minimal-agent)
node serves its checks from the `selfcheck-node` module, which a controller
artifact cannot host.

Delivered:

- `cmd/plugins/selfcheck-controller` and
  `internal/modules/selfcheck/moduleapi`: `GET /api/self_check`,
  `GET /api/self_check/timeout`, `POST /api/self_check/:name/fix` and the
  `/api/self_check/websocket` probe, all backed by the in-process task set in
  `internal/self_check`. The error shape of a fix keeps the cosy scope and code
  (`self_check`, `40400`, status 500) and the success answer is 204.
- The artifact loads the core settings once before it answers: the installer
  exports `NGINX_UI_CONFIG_PATH` in the manifest `Env` with the core
  `settings.ConfPath`, and the artifact calls `settings.Init` only when that
  path is a readable file. A missing path degrades to the zero-value settings
  so the report still renders. The task list is initialized in the same step.
- The setup routes `/api/setup/self_check*` stay core-owned and are registered
  directly in `router/routers.go` on the setup group with the same `Proxy` and
  `ProxyWs` middleware, so they work before any module host is available.
- `GET /api/self_check` keeps the core handler for runtime nodes: the wrapper
  calls `selfcheckmodule.SelfCheck`, which dispatches the agent's
  `selfcheck-node` module through `nodemodule.Ensure`/`Run`. Fixes stay
  rejected for runtime nodes (501). The WebSocket wrapper keeps the core probe
  for runtime nodes as well.
- Manifest: `http`, `websocket`, `ui`; pages `/system/self_check`; feature
  `selfcheck`; provides `selfcheck`; capability `settings` scoped `local`;
  legacy prefix `/api/self_check`. The page is attributed to the artifact and
  disappears from navigation when the artifact is removed.
- `internal/builtinmodules` no longer contains selfcheck. `internal/modules/selfcheck`
  keeps only the core handlers.
- Router matrix: report payload, fix error shape, anonymous and invalid-token
  rejection, the WebSocket probe, the runtime-node fallback (HTTP, fix and
  WebSocket), the artifact registry listing and page attribution, and
  disable/enable/remove/purge/reinstall with the post-removal 404. A unit test
  of the wrapper pins the runtime-versus-artifact selection.

## Phase 6: terminal — done

Why last: its local PTY is a long-lived interactive duplex process, and the
runtime agent already runs its own `nginx-terminal-module` for the node side.

Delivered:

- `cmd/plugins/terminal-controller` (`nginx-terminal-controller-module`) and
  the `installTerminalModule` installer. The artifact owns the
  controller-local PTY: JSON frames arrive on stdin (type 1 input, type 2
  resize) and raw PTY bytes leave on stdout, the same duplex protocol the
  runtime agent speaks.
- The installer exports `SHELL` from `settings.TerminalSettings.StartCmd`
  through `localTerminalEnv`, so a configured shell keeps working; the
  artifact falls back to `/bin/sh`.
- Manifest: `websocket`, `secrets`, `ui`; runtime `duplex`; pages `/terminal`;
  feature `terminal`; `provides: terminal`; capability `auth` scoped `local`;
  legacy prefix `/api/pty`.
- The core keeps the caller gates (`RequireInteractiveUserOrProxy`,
  `RequireSecureSession`, `ProxyWs`), the demo refusal and `proxyRuntimePty`.
  `router/routers.go` registers `GET /api/pty` on the local WebSocket group and
  selects the runtime-agent proxy or `modules.DispatchLegacyWS` per request; a
  runtime node cannot host a controller artifact, so its PTY keeps the
  pre-migration agent proxy.
- The builtin is gone from `internal/builtinmodules`, so uninstalling the
  artifact removes its files and the page instead of leaving a compiled
  fallback.
- The WebSocket gateway now exports the module manifest environment and relays
  raw stdout for `runtime: duplex` modules: PTY output is not line-framed, so a
  line scanner would hold an interactive prompt until the next newline.
- Router matrix: unauthenticated and invalid tokens, an OTP user without a
  secure session, service-token rejection, runtime-node selection (unit stub
  and end-to-end 502 proxy probe), an end-to-end artifact PTY handshake,
  disable/remove/reinstall and the post-removal 404.

## Phase 7: upgrade — done

Why last: the upgrade endpoint is a WebSocket that runs `internal/upgrader`
and restarts the core process through risefront, which an artifact cannot do.

Delivered:

- `cmd/plugins/upgrade` and `internal/modules/upgrade/moduleapi`:
  `GET /api/upgrade/release`, `GET /api/upgrade/current`, `GET
  /api/upgrade/channel` and `POST /api/upgrade/channel`.
- `POST /api/upgrade/channel` persists the channel with `settings.Update`
  against the same app.ini the core uses; the installer exports its path as
  `NGINX_UI_CONFIG_PATH`. The artifact guards a missing path with 503 instead
  of crashing the worker.
- The artifact is built separately from the core, so the installer also
  exports the running build and process instance id. `GET /api/upgrade/current`
  keeps returning the core's payload and `Cache-Control: no-store`; the UI
  detects the restart after an upgrade by the instance id changing.
- `GET /api/upgrade/perform` stays core-owned. It is registered explicitly in
  `router/routers.go` on the authenticated WebSocket group with
  `RequireSecureSession` and `RejectInDemo`, exactly as the builtin mounted it.
  The artifact claims only the HTTP `/api/upgrade` prefix.
- Manifest: `http`; pages `/system/upgrade`; provides `upgrade`; legacy prefix
  `/api/upgrade` (HTTP).
- `/api/upgrade` is not a runtime route prefix, so the Proxy middleware keeps
  answering 409 for a runtime node before the artifact dispatch.
- Router matrix: current payload and cache header, release through a local
  mocked proxy, channel read/save and validation, anonymous/invalid-token
  rejection, runtime-node conflict, core-owned WebSocket route ownership,
  disable, remove, artifact-file removal, purge and reinstall.


## Shared infrastructure follow-ups — done

- CI builds every artifact under `cmd/plugins/` and includes the directory in
  the image (`.github/scripts/build-modules.sh`, existing workflow step and
  `Dockerfile` copy).
- Tests build an artifact once per package and install it into the plugin host
  (`router.InstallArtifactModule` / `UninstallArtifactModule`, backed by
  `plugins.UninstallArtifactModuleForTest`).
- The manifest validator accepts and validates `store:<owner>/<name>` in
  `provides`/`capabilities`, requires the `database` permission for any store
  grant, and rejects a malformed owner or collection with the collection named
  in the error.
- The navigation resolver ignores `store:` grants when reporting
  `missing_capabilities`; they are served by the core storage host, not by a
  module provider.
- The UI reports a page whose owning module is not installed or enabled, names
  the module to install, links to the module manager and clears the notice when
  the module becomes available.
- The artifact path layout for offline installs is documented in
  [Module Development](./module-development.md): `<modules>/<goos>-<goarch>/`
  with `nginx-<dir>-module` for controller artifacts.
- The module registry includes uninstalled controller artifacts from a
  catalog, so a real uninstall removes the files and the manager can still
  reinstall the artifact from the bundled modules directory.

## Testing

```bash
export PATH="$(go env GOROOT)/bin:$PATH"   # Go 1.27.3 toolchain
GOWORK=off go build -tags=unembed ./...
GOWORK=off go test -tags=unembed -race -cover -count=1 ./...
cd app && bun run typecheck && bun run lint && bun test --isolate tests
```

The router packages build each artifact once per test package and install it
through the same path production uses, so a broken bundle or manifest fails the
suite.

## Known limitations

- A controller artifact is installed by a full core. A runtime (minimal-agent)
  node cannot host one, so a controller route that runtime nodes are allowed to
  call needs a core fallback. Metrics-display and selfcheck have one; the other
  migrated APIs were already rejected or hidden for runtime nodes before the
  migration.
- Remote module streaming is not tunneled. `DispatchLegacyStream` answers 501
  when a remote node is selected; the AI streaming route is controller-local.
- An artifact cannot read the core `AppSettings.PageSize`, so notify falls back
  to the cosy default (20) when a request omits `page_size`. The UI sends it.
- The selfcheck artifact loads app.ini once when its worker starts, because the
  manifest `Env` only carries the config path. An nginx-path or log-indexing
  change made later in Preference reaches the checks after that worker is
  restarted, for example with the module manager's restart action.
- A missing notify or channel record now answers 404 with the cosy error shape.
  Before the migration the provider path surfaced it as a 500; the direct-table
  fallback already answered 404.
- A module-level feature flag (code completion disabled) cannot reject a
  WebSocket handshake before the gateway upgrades the connection. The artifact
  closes the upgraded connection instead. Uninstalled or disabled modules are
  still rejected before the upgrade.

## Rollback

- Re-enable one builtin module by reverting its removal (restore the
  `builtinmodules` entry and its `Mount`) and drop the migrated routes and the
  installer call for its artifact. The code of a builtin is not deleted with the
  migration; delete the artifact and its `cmd/plugins/<name>` tree.
- Remove the migrated routes from `router/routers.go` together with the builtin.
- Keep the module's configuration and data; only artifact removal is destructive
  when `purge` is requested.
