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
| `cert-store` | `nginx-cert-store-module` | certificate record provider, runtime-node fallback, revocation WebSocket | 8 |
| `acme` | `nginx-acme-controller-module` | account/DNS credential storage providers, runtime-node fallback, issuance WebSocket | 9 |
| `nginx-management` | `nginx-nginx-management-module` | site-navigation reads, upstream availability/socket snapshots, site/upstream WebSockets, ingress apply queue, public maintenance pages, runtime-node fallback | 10 |
| `log-store` | `nginx-log-store-module` | daemon runtime, indexer/searcher/analytics ownership, page/feature/WebSocket/geo boundary routes | 11 |
| `backup` | `nginx-backup-module` | archive service, restore routes (`/api/restore`, `/api/setup/restore`), auto-backup cron/runner and storage provider | 12 |
| `host-mode` | `nginx-host-mode-module` | SSH transport (`internal/host/ssh`), setup rendering/verification (`internal/host/setup`), nginx host runner state, host settings ownership, CLI pre-host setup path, runtime-node refusal | 13 |
| `users-ext` | `nginx-users-ext-module` | password sign-in and the user/session store (`users-base`), authentication middleware, the controller-local browser session, runtime-node behavior | 14 |
| `dns` | `nginx-dns-controller-module` | DNS domain storage provider bootstrap, DNS-01 challenge routes and the runtime `dns-node` executor, runtime-node fallback | 15 |
| `nodes` | `nginx-nodes-module` | enabled-node WebSocket (`GET /api/nodes/enabled`), node transport and request authentication, credential crypto helpers, analytic node status poller and `GET /api/node` | 16 |

The `nginx-management` controller artifact is retired: the
`nginx-management-node` module owns the record and file surface now (see the
[Node Database Migration Plan](./node-db-migration-plan.md)).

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


## Phase 8: cert-store — done

Why last: the certificate handlers are the most entangled with the core. They
read and write certificate material under the nginx configuration directory,
run `internal/cert` issuance helpers, publish notifications, sync files to
remote nodes and parse uploads; a rewrite against the storage contract would
have to move all of that behind new bridges.

Delivered:

- `cmd/plugins/cert-store` (`nginx-cert-store-module`) and
  `internal/modules/certstore/moduleapi`. The artifact is a transitional
  lift-and-shift: it links the `internal/modules/certstore` handler package and
  rebuilds only the state those handlers read. It is the cheapest reliable way
  to move the API without changing payloads; the core keeps the same handler
  package for the runtime-node fallback and the revocation WebSocket.
- Artifact initialization is deliberately minimal and side-effect free:
  `settings.Init` from the installer-exported `NGINX_UI_CONFIG_PATH`, the
  in-memory cache, the Gin binding validators, then `cosy.InitDB` on the
  existing core database. The core models are registered **after**
  `cosy.InitDB` returns, so its auto-migration loop sees an empty model set and
  the artifact applies no schema change; no cron job or core service starts.
  `TestServerServesTheCertificateAPI` pins that by comparing `sqlite_master`
  before and after a request. The artifact then registers the certificate record
  provider on its own in-process broker, without a migration, so list/detail use
  the same provider path (domain filter, version, secret encoding) as the core.
- A missing configuration path or database answers 503 instead of crashing the
  worker, matching the upgrade and selfcheck artifacts.
- Manifest: `http`, `ui`; pages `/certificates`; feature `certificates`;
  provides `certificates`; capability `files` scoped `local`; legacy prefixes
  `/api/certs`, `/api/cert_recommendation`, `/api/cert_import`,
  `/api/cert_discover_new`, `/api/cert_parse_archive`, `/api/cert_sync` and
  `/api/self_signed_cert`.
- `router/routers.go` registers every certificate HTTP route explicitly on the
  authenticated proxy group, with the pre-migration `RequireSecureSession`
  gates on the mutations. A `certStoreRouteHandler` wrapper keeps a runtime
  (minimal-agent) node on the core handler, which scopes the view to the
  records synced to that node; every other request dispatches to the artifact.
  Revocation (`GET /api/certs/:id/revoke`) stays core-owned on the WebSocket
  group with `RequireSecureSession` and `RejectInDemo`, because it talks to a
  real ACME CA.
- `internal/builtinmodules` no longer contains cert-store; `internal/modules/certstore`
  keeps only the handlers and the WebSocket.
- The artifact is the only controller artifact built with CGO: it opens the
  SQLite database through gorm's CGO-backed driver. `.github/scripts/build-modules.sh`
  uses the release job's musl compiler and static linker flags when they are
  present, and the router test fixture builds the same artifact with
  `CGO_ENABLED=1`.
- Router matrix: artifact list/detail/download payloads, anonymous and
  invalid-token rejection, the runtime-node core fallback, the core-owned
  WebSocket route (including after removal), navigation attribution,
  disable/enable, remove, remove + purge, reinstall and post-removal 404.

Limitations: the core and the artifact open the same SQLite file. The artifact
sets `_busy_timeout` to avoid most lock errors, but a write made by the artifact
through the generic GORM path does not bump the versioned certificate provider,
so a concurrent core write can be lost. The artifact also links core packages
(`internal/nginx`, `internal/site`, `internal/cert`, `internal/notification`,
`query`), so the headless agent dependency guard does not apply to it. This is
the transitional cost the storage-contract rewrite would remove.

## Phase 9: acme — done

Why last: ACME mixes three surfaces that cannot move together. The management
HTTP API is a plain controller surface, but certificate issuance is a WebSocket
that talks to a real CA, and the account/DNS credential storage must stay
readable when the artifact is disabled or removed.

Delivered:

- `cmd/plugins/acme-controller` (`nginx-acme-controller-module`) and
  `internal/modules/acme/moduleapi`. The artifact is a transitional
  lift-and-shift like cert-store: it links the `internal/modules/acme` handler
  package and rebuilds only the state those handlers read. It serves the
  account CRUD, registration/rotation, DNS credential CRUD and DNS provider
  catalog HTTP routes through the generic `http` worker action.
- Artifact initialization mirrors cert-store: `settings.Init` from the
  installer-exported `NGINX_UI_CONFIG_PATH`, the in-memory cache, the Gin
  binding validators, then `cosy.InitDB` on the existing core database. The
  core models are registered **after** `cosy.InitDB` returns, so its
  auto-migration loop sees an empty model set and the artifact applies no schema
  change. The ACME account and DNS credential providers are then registered
  through new `InitializeWithoutMigration` / `InitializeDnsCredentialsWithoutMigration`
  entry points on a broker owned by the artifact process, so list/get use the
  production provider path (filters, pagination, secret encoding) without
  migrating. `TestServerServesTheAcmeAPI` pins the schema and the redaction
  behavior.
- The core owns the ACME account and DNS credential storage providers now.
  `acme.Bootstrap` runs from `kernel.InitAfterDatabase` next to
  `certstore.Bootstrap`, so issuance and the runtime-node fallback keep reading
  the stores when the management artifact is disabled or removed. The compiled
  acme builtin is gone from `internal/builtinmodules`; `internal/modules/acme`
  keeps only the handlers, the issuance WebSocket and the bootstrap.
- `router/routers.go` registers every ACME HTTP route explicitly on the
  authenticated proxy group with the pre-migration `RequireSecureSession` gates
  and the `RejectInDemo` gates on registration and rotation. An
  `acmeRouteHandler(runtimeFallback, artifact)` wrapper keeps a runtime
  (minimal-agent) node on the core handler, which dispatches registration,
  rotation and creation to the node's `acme-node` module; every other request
  dispatches to the artifact.
- Certificate issuance (`GET /api/domain/:name/cert`) stays core-owned on the
  WebSocket group with `RequireSecureSession` and `RejectInDemo`, because it
  talks to a real ACME CA and a runtime node keeps the agent-issued path. It
  survives an artifact uninstall.
- Manifest: `http`; provides `acme`; capabilities `dns` and `settings` scoped
  `local`; legacy prefixes `/api/acme_users`, `/api/dns_credentials`,
  `/api/certificate/dns_providers` and the singular
  `/api/certificate/dns_provider` the catalog detail route lives under. The
  installer exports the core config path and reinstalls when it changes; the
  controller catalog can reinstall a removed artifact.
- Router matrix: account and DNS credential list/detail payloads, the DNS
  provider catalog, anonymous and invalid-token rejection, the runtime-node
  fallback surviving the artifact removal, the core-owned issuance WebSocket
  before and after removal, manifest and navigation attribution, the route gate
  audit, disable/enable, remove, remove + purge, reinstall and the post-removal
  404.
- `.github/scripts/build-modules.sh` and the router fixture build this artifact
  with `CGO_ENABLED=1`, like cert-store, because it opens the SQLite database
  through gorm's CGO driver.

Limitations: the artifact shares the core SQLite file (busy timeout only
prevents hard lock errors, and a concurrent core write can be lost), it links
the core handler package (`internal/modules/acme`, `internal/cert`,
`internal/nodemodule`, `query`) as a transitional bridge rather than reading
through the storage contract alone, and it needs CGO. The runtime-node branches
inside the linked handlers are dead code in the artifact process: the core
wrapper intercepts runtime nodes before dispatch, and the artifact process has
no selected-node context.

## Phase 10: nginx-management — done

The artifact described in this phase was later retired: the controller no
longer ships `cmd/plugins/nginx-management`, and `nginx-management-node` owns
the record and file surface.

Why last: its HTTP surface is the largest in the codebase and it mixes plain
file/DB management with WebSocket feeds and state held by the running core.
Splitting it needed the artifact infrastructure the previous phases built.

Delivered:

- `cmd/plugins/nginx-management` (`nginx-nginx-management-module`, the
  `nginx-<dir>-module` naming rule; there is no `cmd/nginx-management`
  collision) and `internal/modules/nginxmanagement/moduleapi`. The artifact is
  a transitional lift-and-shift like cert-store/acme: it links the handler
  packages and rebuilds only the state they read.
- Artifact initialization mirrors cert-store/acme: `settings.Init` from the
  installer-exported `NGINX_UI_CONFIG_PATH`, the in-memory cache, the Gin
  binding validators, then `cosy.InitDB` on the existing core database. The
  core models are registered **after** `cosy.InitDB` returns, so its
  auto-migration loop sees an empty model set and the artifact applies no schema
  change. The artifact then performs one synchronous config scan
  (`cache.GetScanner().ScanAllConfigs`) so the scanner-derived caches the
  handlers read (site URLs and proxy targets, external upstream blocks, snippet
  include usage) are populated. It starts no file watcher, periodic scan, cron
  job or core service; scan-derived state refreshes when the worker restarts.
- The cosy GORM logger is re-pointed at stderr before the database opens. Its
  package-level writer targets the process stdout, which in a worker is the
  protocol pipe, and its `\r\n` prefix turned the first protocol line into an
  empty frame.
- The caller is forwarded as action data. `api/modules/legacy.go` adds the
  authenticated user id to the action params and the artifact restores the user
  record before the request runs, because the management handlers resolve the
  caller through `middleware.CurrentUser` for configuration history and sync
  entries.
- Route/gate strategy: each handler package owns one declarative HTTP route
  table (`internal/modules/nginxmanagement/routereg`). The package `InitRouter`
  (used by the route-gate audits), the core registration and the artifact
  registration all register from that table, so a route cannot gain or lose a
  gate in one place only. The core router registers every artifact route
  explicitly on the authenticated proxy group, applies the builtin
  `RequireSecureSession`/`RejectInDemo` gates in the original order, and then
  selects the artifact dispatch or the runtime-node core handler. The artifact
  registers the same handlers without gates because the core has already run
  them.
- WebSockets stay core-owned: `GET /api/site_navigation_ws`,
  `GET /api/sites/:name/https` (with `RequireSecureSession` and
  `RejectInDemo`) and `GET /api/upstream/availability_ws` are mounted directly
  on the authenticated WebSocket group and are not claimed by the manifest.
- Stateful reads stay core-owned because they expose in-memory state a module
  process cannot own: `GET /api/site_navigation`,
  `GET /api/site_navigation/status`, `GET /api/upstream/availability` and
  `GET /api/upstream/sockets`. The ingress mutations also stay core-owned:
  `ingress.Upsert`/`Delete` enqueue work for the core ingress worker, which
  renders the files, tests and reloads nginx once and owns the ACME certificate
  manager. Only the ingress reads move into the artifact. The public
  maintenance pages stay core-owned because they are unauthenticated.
- Manifest: `http`, `ui`; pages `/sites`, `/snippets`, `/streams`,
  `/access-lists`, `/config`, `/upstream`, `/ingresses`; capabilities `files`
  and `settings` with the builtin scopes (`files: node`, `settings: local`); the
  config-path environment; legacy prefixes covering every HTTP path the
  artifact serves.
- `internal/builtinmodules` no longer contains nginx-management and its
  `module.go` is gone; the handler packages remain for the runtime-node fallback
  and the core-owned WebSocket routes.
- Artifact/router initialization tests pin the no-migration contract and the
  read routes. The router matrix covers artifact sites/streams/snippets/config/
  upstreams/ingresses, anonymous and invalid-token rejection, the mutation
  secure-session and demo gates, the route-gate audit, the runtime-node fallback
  before and after removal, WebSocket and stateful-route ownership, manifest and
  navigation attribution, disable/enable, remove, remove + purge, reinstall and
  the post-removal 404.
- `.github/scripts/build-modules.sh` and the router fixture build this artifact
  with `CGO_ENABLED=1`, like cert-store/acme, because it opens the SQLite
  database through gorm's CGO driver.

Limitations: the artifact shares the core SQLite file (busy timeout only
prevents hard lock errors; a concurrent core write can be lost), the manager
statements still run through the generic GORM layer rather than the versioned
storage contract, and it needs CGO. It links the core handler packages and the
`sites`, `streams`, `snippet`, `access_list`, `config`, `template`, `upstream`
and `ingress` code as a transitional bridge. The one-shot config scan is a
snapshot: a site/stream edit made through the artifact is not re-indexed until
the worker restarts, so scanner-derived fields (proxy targets, external upstream
groups) can be briefly stale. The runtime branches inside the linked handlers
never run in the artifact process: the core wrapper intercepts a runtime node
before dispatch. A service token with write scope still reaches a mutation that
calls `middleware.CurrentUser`, where it panics just as it did in the core.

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

## Phase 11: log-store — done (resident daemon artifact)

`log-store` is not a request/response API module: its deliverable is the
long-lived nginx log indexer, searcher and analytics service. It is the first
artifact on the supervised `daemon` runtime
(`cmd/plugins/log-store` -> `nginx-log-store-module`): the host starts one
resident process when the module is installed and enabled, waits for its unix
socket, and stops it on disable, uninstall and `Host.Close` with `SIGTERM`, then
`SIGKILL`. `main` now defers `plugins.CloseHost`, so a normal exit and the
risefront restart handover stop the daemon before the next instance starts. A
crashed daemon is not restarted automatically in this revision; health turns
false and the next enable or reinstall starts it.

The daemon owns the whole service and its schedule:

- `internal/modules/logstore/moduleapi` initializes `settings` from
  `NGINX_UI_CONFIG_PATH`, the in-memory cache, validation and the existing
  SQLite database without registering the core models first, so no migration
  runs, then calls `nginxlog.InitializeServices` with a process-scoped
  cancelable context and stops it on SIGTERM;
- it serves `GET /healthz` and `POST /action` over `NGINX_UI_MODULE_SOCKET`;
  the `http` action runs the log-management handlers on a private Gin engine
  and answers with the typed `status/content_type/body/base64` envelope the
  worker artifacts use, so core `DispatchLegacy` is unchanged;
- it creates its own gocron scheduler and registers
  `logcollect.SetupIncrementalIndexingJob`; the core cron no longer registers
  that job, so only one scheduler indexes a log file. It also runs the periodic
  nginx config rescan, because the daemon process does not receive the core
  scanner callbacks that used to populate the discovered log paths;
- the installer exports `NGINX_UI_CONFIG_PATH`, declares `runtime: daemon`,
  provides `logs`, requires `files` and `settings` on the local side, and claims
  the `/api/nginx_log` and `/api/nginx_logs` legacy prefixes.

The core changes that complete the migration:

- `log-store` is removed from `internal/builtinmodules` and its `module.go` is
  deleted; the kernel boot gate that started the service no longer exists;
- `log-management` stays a builtin page/feature module (`/nginx_log`,
  `features: [nginx_log]`) but no longer mounts the HTTP router. Its public geo
  boundary route and the log streaming WebSocket stay core-owned;
- `router/routers.go` registers the log HTTP routes explicitly with
  `logStoreRouteHandler(runtimeFallback, artifact)`: a local full core
  dispatches to the daemon, a runtime node keeps the core handler, the indexing
  and analytics mutations keep `RuntimeLogPageOnly`, and rebuild/enable/disable
  keep `RequireSecureSession`;
- `logapi.EnableAdvancedIndexing` takes its service context from a seam the
  daemon installs, so the core keeps `kernel.Context` and a request-scoped
  context can never stop the services;
- uninstall is real: the host removes the artifact files, sends SIGTERM and
  reaps the daemon, and removes its socket.

The log streaming WebSocket stays core-owned because it does not need the
in-process services: it tails a whitelisted file through the core nginx file
access layer (local or SFTP) and bridges the runtime-agent `log-display` module.
The public geo boundary route stays core-owned because it is an unauthenticated
static map download.

## Phase 12: backup — done

The backup module owned two different capabilities: the archive download, which
is pure request/response work, and restore, which replaces the application
database and files and restarts the core through risefront. Only the first moves
into the artifact (`cmd/plugins/backup` -> `nginx-backup-module`).

- `internal/modules/backup/moduleapi` initializes `settings` from
  `NGINX_UI_CONFIG_PATH`, the in-memory cache, validation and the existing
  SQLite database before registering the core models, so no migration runs. It
  then registers the auto-backup provider through
  `backupstore.InitializeWithoutMigration` on its own broker, so list filters,
  versioned writes and secret encoding stay on the provider path.
- It serves the `http` worker action on a private Gin engine with the typed
  `status/content_type/headers/body/base64` envelope, because the archive
  download is a ZIP stream. `POST /api/restore` and `POST /api/setup/restore`
  are deliberately not mounted, and no restore middleware is linked into the
  artifact route table.
- The installer exports `NGINX_UI_CONFIG_PATH`, declares `runtime: worker`,
  permissions `http` and `secrets`, provides `backup`, requires `files` scoped
  `local`, and claims only `/api/backup` and `/api/auto_backup`.
- `router/routers.go` registers the moved routes explicitly with
  `backupRouteHandler(runtimeFallback, artifact)`. A local full core dispatches
  to the artifact; a runtime node keeps the core handler. `GET /api/backup`
  keeps `RequireSecureSession` + `RejectInDemo`; the auto-backup mutations keep
  `RequireSecureSession`, and the run/S3/undelete routes keep `RejectInDemo`.
  The runtime route allowlist now covers both prefixes, preserving the
  controller-local behavior the builtin had.
- The core-owned restore routes are registered directly in their original
  groups, with the original `RequireInteractiveUser`, `RequireSecureSession`,
  `RejectInDemo` and `EncryptedForm` order. Setup restore keeps the install
  secret authentication of the setup group.
- `internal/kernel/boot.go` now bootstraps the auto-backup storage provider in
  `InitAfterDatabase`, like cert-store and acme, because the cron runner and the
  runtime-node fallback read it after the builtin is disabled or removed.
- `backup` is removed from `internal/builtinmodules` and its `module.go` is
  deleted; the handler packages stay for the restore routes and the runtime-node
  fallback.

## Phase 13: host-mode — done

The host-mode builtin owned the host setup wizard: SSH key generation and
deletion, target discovery, the connection test, the verification pipeline and
host key scan/trust/replace/delete. The SSH transport, the setup rendering and
verification service, the nginx host runner state and the settings fields the
wizard finally saves stay in the core, because the nginx control path and the
settings module use them independently of the wizard.

- `cmd/plugins/host-mode` -> `nginx-host-mode-module` is a worker artifact built
  without CGO. `internal/modules/hostmode/moduleapi` loads `settings` from
  `NGINX_UI_CONFIG_PATH`, the in-memory cache and the binding validators, and
  deliberately does not open the controller database: no host setup handler
  reads a database record, and the SQLite file named in app.ini is never
  touched. The artifact serves the `http` worker action on a private Gin engine
  under `/api` and mounts only the `/api/host/setup` surface.
- The core route table in `router/routers.go` registers every moved route
  explicitly on the explicit migrated group, with the exact builtin gates:
  `RejectInDemo` and `RequireSecureSession` on the whole wizard, and
  `RequireVerifiedTwoFactorOrProxy` on every mutation and every outbound SSH
  probe. The read-only preview and the public-key reader keep the weaker
  secure-session gate, and the reader keeps its own conditional verified-two-
  factor check for an unmanaged key path.
- `hostModeRouteHandler(runtimeFallback, artifact)` selects the handler: a local
  full core dispatches to the artifact, while a runtime node keeps the core
  handler. A runtime node does not reach that branch today because
  `/api/host/setup` is not a runtime route prefix, so `Proxy` answers the
  capability error exactly as before. The core handler stays as the fallback
  should the prefix become reachable.
- The dispatcher forwards the caller's verified two-factor state as action data
  (`verified_two_factor`), because the artifact rebuilds the Gin context and
  the public-key handler reads the marker `RequireSecureSession` sets. The value
  is computed from the authenticated request; the proof query field the proxy
  signs is validated by the core and cannot be supplied by a client.
- The installer exports `NGINX_UI_CONFIG_PATH`, declares `runtime: worker`,
  permissions `http` and `secrets`, provides `host-mode`, requires `files`
  scoped `local`, claims the page `/preference/nginx-host-setup` and the single
  legacy prefix `/api/host/setup`.
- `host-mode` is removed from `internal/builtinmodules` and its `module.go` is
  deleted. The handlers and the route surface definition
  (`hostmode.InitArtifactRouter`) stay for the runtime fallback. The module
  manager catalog, the bundled installer list, the artifact fixture and the
  router and middleware route audits cover the new ownership.

## Phase 14: users-ext — done

The users-ext builtin owned the public external identity routes: OIDC URI and
callback, CASdoor URI and callback. It was the only public API at the boundary
between the SPA and the controller authentication path.

- `cmd/plugins/users-ext` -> `nginx-users-ext-module` is a CGO worker artifact.
  `internal/modules/usersext/moduleapi` loads `settings` from
  `NGINX_UI_CONFIG_PATH`, the in-memory cache and the binding validators, then
  opens the existing core SQLite database before the core models are registered,
  so `cosy.InitDB` applies no migration. The handlers read the user, session,
  passkey and MFA records the builtin `users-base` owns; the artifact therefore
  keeps the hard dependency on `users-base` in its manifest. It serves the
  generic `http` worker action on a private Gin engine under `/api`.
- The core registers the five routes explicitly on the public group:
  `GET /api/casdoor_uri`, `POST /api/casdoor_callback`, `GET /api/oidc_uri`,
  `GET|POST /api/oidc_callback`. They keep no session gate because the provider
  redirects the browser back before a session exists, and they are
  controller-local: a runtime node cannot host a controller artifact, and the
  state cookie belongs to the controller that issued it.
- The dispatcher forwards the caller's request headers the handlers need
  (`Cookie` among them) as action data, because the artifact rebuilds the Gin
  request. It deliberately does not forward `Authorization`: the public
  surface is unauthenticated and an artifact must not receive credentials it
  never used.
- The response envelope gains `header_values` (`http.Header`). A successful
  callback answers 302 with a `Location` and several `Set-Cookie` lines (the
  cleared state cookie and the session-binding cookie); the core dispatch path
  writes every value back instead of joining them with commas. The envelope
  test and the router matrix pin multiple cookies and the redirect.
- The installer exports `NGINX_UI_CONFIG_PATH`, declares `runtime: worker`,
  permissions `http`, dependencies `users-base`, and the four distinct legacy
  prefixes that cover the five routes (`/api/oidc_callback` serves GET and
  POST). It declares no page and no feature.
- `users-ext` is removed from `internal/builtinmodules` and its `module.go` is
  deleted. The handler package and its security tests stay, and
  `usersext.InitPublicRouter` is the single route-surface definition the
  artifact mounts.
- The public login surface now depends on the artifact. Removing or disabling
  it answers 404 for all five routes and leaves password sign-in intact; there
  is no core handler fallback. This is the explicit tradeoff the operator
  accepts by installing the artifact.

## Phase 15: dns — done

The dns builtin owned the DNS domain, record and DDNS management API plus the
DNS-01 challenge actions.

- `cmd/plugins/dns-controller` -> `nginx-dns-controller-module` is a CGO worker
  artifact. `internal/modules/dns/moduleapi` loads `settings` from
  `NGINX_UI_CONFIG_PATH`, the in-memory cache and the binding validators, then
  opens the existing core SQLite database before the core models are registered,
  so `cosy.InitDB` applies no migration. The DNS domain storage provider is
  registered through `dnsstore.InitializeWithoutMigration`, then the artifact
  mounts `dnsmodule.InitRouter` on a private Gin engine under `/api` and serves
  the generic `http` worker action with the base64 envelope.
- The core registers the domain, record and DDNS routes explicitly with their
  original gates: reads stay authenticated by the group, every mutation keeps
  `RequireSecureSession` and `RejectInDemo`, and a runtime node is served by the
  core handler because a minimal agent cannot host a controller artifact.
- The DNS-01 challenge actions (`POST /api/dns/challenge/present|cleanup|check`)
  stay core-owned. They dispatch to the selected node's runtime `dns-node`
  executor and keep `RequireSecureSession`; the artifact never mounts them and
  the manifest claims `/api/dns/domains` and `/api/dns/ddns` instead of the whole
  `/api/dns` tree.
- The DNS domain storage provider bootstrap moves to the core
  (`kernel.InitAfterDatabase` -> `dnsstore.Bootstrap`, like cert-store and
  backup), so the challenge actions, the DDNS cron runner and the runtime-node
  fallback keep reading the table after the builtin is removed.
- `dns` leaves `internal/builtinmodules` and its `module.go` is deleted. The
  handler and store packages stay, and the artifact reuses `dnsmodule.InitRouter`
  as the single route-surface definition.
- The installer exports `NGINX_UI_CONFIG_PATH`, declares `runtime: worker`,
  permissions `http`, `ui` and `secrets`, pages `/dns`, feature `dns`, provides
  `dns`, capability `settings` scoped `local` and the two CRUD legacy prefixes.
  It is added to the catalog, `getHost`, the artifact fixture and the build
  script (CGO_ENABLED=1).

## Phase 16: nodes — done

The nodes builtin owned node pairing, credentials, cluster sync, namespaces,
reboot and the enabled-node WebSocket.

- `cmd/plugins/nodes` -> `nginx-nodes-module` is a CGO worker artifact.
  `internal/modules/nodes/moduleapi` loads `settings` from
  `NGINX_UI_CONFIG_PATH`, the in-memory cache and the binding validators, then
  opens the existing core SQLite database before the core models are registered,
  so `cosy.InitDB` applies no migration. It mounts `nodesmodule.InitRouter` and
  `nodesmodule.InitRebootRouter` on a private Gin engine under `/api` and serves
  the generic `http` worker action with the base64 envelope. No storage provider
  is needed: the handlers use the shared core tables directly.
- The core keeps the enabled-node WebSocket: `router/routers.go` registers
  `GET /api/nodes/enabled` on the WebSocket group with its original middleware,
  and the artifact never claims it. The node card at `GET /api/node` also stays
  core-owned, so the manifest claims `/api/node/pair` and `/api/node/credentials`
  instead of the whole `/api/node` tree.
- Node transport, request authentication and the credential crypto helpers
  (`internal/nodeauth`) stay core libraries. Node credential migration likewise
  stays in the core: the hourly maintenance job upgrades legacy nodes, and the
  artifact's in-process queue is only a hint.
- The core registers every moved HTTP route explicitly with its original gates:
  pairing and the reads stay on the group authentication, the administrator
  surface keeps `RequireInteractiveUser` + `RequireSecureSession`, and the
  remaining mutations keep `RequireSecureSession`. Node management is
  controller-local, so `DispatchNodesLegacy` serves a runtime node from the
  controller (never the minimal agent); a path the pre-migration `Proxy`
  refused for runtime nodes (for example `POST /api/namespace/sync`) keeps its
  409.
- The core dispatcher forwards the verified node principal (for the legacy
  pairing upgrade), the selected runtime node id (for the namespace scope) and a
  read-only snapshot of the analytic node status (for the list and detail
  responses). It also invalidates its own node cache and poller after a node
  registry mutation, because the artifact's invalidation only clears the
  artifact process cache.
- The artifact returns the audit redaction markers a handler set, so a node
  secret revealed through the artifact is still redacted from the core audit
  record. cosy's shared GORM logger is pointed at stderr before the database
  opens, so a SQL log line can never be read as an action response on the
  worker protocol pipe.
- `nodes` leaves `internal/builtinmodules` and its `module.go` is deleted. The
  handler and WebSocket packages stay, and the artifact reuses
  `nodesmodule.InitRouter` as the single HTTP route-surface definition.
- The installer exports `NGINX_UI_CONFIG_PATH`, declares `runtime: worker`,
  permissions `http`, `websocket` and `secrets`, pages `/nodes` and
  `/namespaces`, provides `nodes`, capabilities `files` and `certificates`
  scoped `local`, and the HTTP legacy prefixes only. It is added to the catalog,
  `getHost`, the artifact fixture and the build script (CGO_ENABLED=1).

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
- The host-mode artifact loads app.ini once when its worker starts, so a host
  private-key or known_hosts path saved later in Preference reaches the wizard
  after that worker restarts, for example with the module manager's restart
  action. The saved values still reach the core nginx control path immediately.
- The host-mode runtime-node branch is unreachable: `Proxy` refuses
  `/api/host/setup` for a runtime node before the wrapper runs, which is the
  pre-migration behavior as well. The moved handlers stay in the core only as
  the documented fallback.
- A missing notify or channel record now answers 404 with the cosy error shape.
  Before the migration the provider path surfaced it as a 500; the direct-table
  fallback already answered 404.
- The cert-store artifact shares the core SQLite database and writes records
  through the generic GORM layer, bypassing the versioned certificate provider.
  Concurrent core issuance and an artifact management write can lose an
  update; the busy timeout only prevents hard lock errors.
- The cert-store, acme-controller, nginx-management, log-store, backup,
  users-ext and dns-controller artifacts require CGO because they open the core
  SQLite database through gorm's driver.
  Release builds use the musl cross compiler and static linker flags the core
  build job already installs; a non-Linux developer build needs a working C
  toolchain for those artifacts.
- The log-store daemon discovers its own nginx log paths (initial scan plus a
  five-minute rescan) and does not subscribe to the core scanner's file watcher.
  A new site is discovered at the next rescan, not immediately after the config
  write.
- The demo providers are installed in the core process, so the demo's fabricated
  GeoIP service and log fixtures do not reach the log-store daemon. The daemon
  indexes the fixture files if the configured default log paths point at them,
  but its geo enrichment uses the embedded database.
- The daemon and the core both write `app.ini` when advanced indexing is switched
  from the UI and settings change elsewhere at the same time; the settings
  package only locks writers inside one process.
- The acme-controller artifact shares the core SQLite database and writes
  accounts and DNS credentials through the generic GORM layer. Concurrent core
  issuance and an artifact management write can lose an update; the busy
  timeout only prevents hard lock errors.
- The backup artifact updates the auto-backup table but cannot reach the core's
  cron scheduler. A create, modify, delete or undelete changes what the next
  core start schedules; the running core keeps its previous job set until it
  restarts. Manual runs (`/api/auto_backup/:id/run`) execute in the artifact and
  are unaffected.
- The backup download answers a base64-encoded ZIP inside one worker protocol
  frame. The artifact raises its frame limit to 256 MiB, but a very large
  installation archive is still buffered in memory end to end.
- The acme-controller artifact links the core handler package as a transitional
  bridge. The runtime-node branches inside it never run in the artifact
  process: the core wrapper intercepts a runtime node before dispatch and the
  artifact has no selected-node context. The account and DNS credential reads
  go through the unversioned storage providers the artifact registers on its
  own broker, so the version field stays 1 and a concurrent core write is not
  detected by optimistic concurrency.
- A module-level feature flag (code completion disabled) cannot reject a
  WebSocket handshake before the gateway upgrades the connection. The artifact
  closes the upgraded connection instead. Uninstalled or disabled modules are
  still rejected before the upgrade.
- The nginx-management artifact keeps the site-navigation and upstream
  availability reads in the core. Those pages combine artifact data with a
  core-owned WebSocket feed, so the page must keep working while a stateful read
  is served by the core and the list itself comes from the artifact.
- The nginx-management artifact performs one synchronous scan at worker start.
  A configuration change made through the artifact is visible to the direct-file
  reads immediately, but scanner-derived fields (proxy targets, external
  upstream groups) update only when the worker restarts. No watcher or periodic
  scan runs in the artifact process.
- The nginx-management artifact does not own the ingress apply queue or its
  certificate manager, so ingress mutations stay core-owned while the reads move
  into the artifact. An ingress write therefore still succeeds after the
  artifact is removed, which is the transitional cost until the queue gets a
  module bridge.
- OIDC and CASdoor sign-in depend on the users-ext artifact being installed,
  enabled and healthy. A missing artifact answers 404 on the five public routes
  and the SPA cannot start an external login; password sign-in and local
  accounts keep working because they live in the mandatory `users-base`
  builtin. There is deliberately no compiled-in fallback.
- The users-ext artifact shares the core SQLite database. A login issued by the
  artifact writes the token row through the generic GORM layer, while the core
  may write sessions concurrently; the busy timeout prevents hard lock errors,
  not lost updates.
- The dns artifact persists DDNS configuration, but the resident scheduler that
  runs the updates belongs to the core process. A DDNS change made through the
  artifact is picked up by the core on its next restart; the same limitation
  applies to the auto-backup artifact.
- The nodes artifact enqueues an automatic legacy credential upgrade in its own
  process, but the upgrade worker belongs to the core. The core's node
  credential maintenance job upgrades a queued legacy node on its next run
  (immediately at core start, then hourly), so the relationship is repaired
  without operator action but not in the same request that added the node.
- The nodes artifact recomputes no live node status: the analytic poller is
  core-owned, so the core forwards a status snapshot with each dispatch. A node
  status changed between the snapshot and the response is one poll interval
  stale. The enabled-node WebSocket remains the core's live feed.
- The nodes artifact shares the controller SQLite database and writes node,
  credential and namespace rows through the generic GORM layer, while the core
  writes the same tables (credential maintenance, analytic cache). The busy
  timeout prevents hard lock errors, not lost updates.
- The nodes artifact declares the `websocket` permission for contract parity
  with the builtin it replaced, but it serves no WebSocket route: the enabled
  node stream stays core-owned.

## Rollback

- Re-enable one builtin module by reverting its removal (restore the
  `builtinmodules` entry and its `Mount`) and drop the migrated routes and the
  installer call for its artifact. The code of a builtin is not deleted with the
  migration; delete the artifact and its `cmd/plugins/<name>` tree.
- Remove the migrated routes from `router/routers.go` together with the builtin.
- Keep the module's configuration and data; only artifact removal is destructive
  when `purge` is requested.
