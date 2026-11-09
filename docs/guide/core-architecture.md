# Core, Modules and Frontend

This document defines the target architecture of Nginx UI. It replaces the
earlier "controller / agent" split with three layers only.

## Status

Accepted. Implementation is tracked by the core-unification branch.

## Goal

There is no control plane and data plane. Every deployment is a **core** that
loads **modules** and optionally serves the **frontend**:

```text
frontend (single SPA, optional)
        |
        | /api, /ws
        v
core (one binary, one contract)
        |
        | signed manifest, action / http / ws
        v
modules (all business capabilities)
```

A node that runs the frontend is what used to be called the controller. A node
that does not is what used to be called the agent. They run the same core and
the same modules; only the build profile and the installed modules differ.

## Layers

### Core

The core owns only the infrastructure every node needs:

- HTTP and WebSocket edge, request routing and the module gateway.
- Authentication, sessions, tokens, and a signed principal handed to modules.
- Module lifecycle: install, signature verification, enable, disable, rollback,
  health, worker pool and dependency resolution.
- Node identity, core-to-core pairing, request signing, replay protection.
- Persistence: metadata database, migrations, and a versioned storage API for
  modules that need to store records.
- Audit, rate limiting, and static frontend hosting.

The core contains no nginx, certificate, DNS, site or log business logic.

### Modules

Every capability is a module. A module is a signed artifact with a manifest
that declares:

| Field | Purpose |
| --- | --- |
| `name`, `version`, `api_version` | Identity and contract version |
| `runtime` | `action` (one shot), `worker` (JSON lines), `collect`, `duplex` |
| `routes` | HTTP routes served under `/api/module-api/<name>/...` |
| `legacy_routes` | Existing `/api/...` prefixes the module takes over |
| `menu` | Frontend navigation entries |
| `permissions` | `http`, `action`, `database`, `secrets`, `ws`, `*` |
| `features` | Feature flags consumed by the frontend |
| `dependencies` | Other modules that must be installed and enabled |
| `migrations` | Storage migrations executed by the core |
| `env` | Environment exposed to the module process |

Modules never receive the user's session cookie. The core calls them with a
signed principal that contains the user id, permissions, request id and the
data scope of the request.

A module is either a signed artifact or **built into the core**. A builtin module
is compiled into a full node, has no entry executable and runs in-process, so it
can use core services directly. The host still treats it as a module: it appears
in the registry and navigation, declares permissions, dependencies and menus, and
obeys the same lifecycle. `settings` is the first builtin. Mandatory modules
(`settings`, `users-base`) are builtins because every instance needs them before
any artifact can be resolved, and the plan forbids uninstalling them.

A builtin module mounts its HTTP routes on one of three router groups:
`Public` (reachable before sign-in), `Local` (authenticated, controller-local)
and `Proxy` (authenticated, may target the selected node). The host wraps each
group with an availability gate, so uninstalling an optional builtin stops
serving its routes even though the code stays in the binary.

### Frontend

One SPA. It owns the shell: login, layout, error pages, preferences storage and
the generic module page host. Routes, menus, icons, feature flags and page
ownership come from the module registry; the frontend must not hardcode a
feature to route map or branch on the node kind. Each module declares the route
prefixes it owns in `pages`; the navigation endpoint reports them with an
enabled flag and the SPA gates routes and sidebar entries on the longest
matching prefix.

## Deployment profiles

The core is built from one source tree with two profiles:

| Profile | Includes | Use |
| --- | --- | --- |
| `full` | core + database + frontend assets | UI node, also manageable by another core |
| `headless` | core + module host | execution shell on a managed host |

The profiles are a compile-time choice, not a role. Both expose the same
runtime API, primitive operations and module host. The headless profile is an
execution shell that the controller drives plus the modules that provide its
features: the files page, richer metrics, logs, terminal, node-side ACME, DNS,
self-check and reboot. Nginx control and the apply/read primitives stay in the
core. It keeps only a small local store for applied state and local
inventory, does not replicate the controller database and does not sync back
automatically. The module host is part of the supported profile; the core apply
endpoint remains a compatibility fallback. The profile exists because the agent
size guard (25 MiB) cannot include the database and web framework stack.

## Building modules

```bash
GOOS=linux GOARCH=amd64 bash .github/scripts/build-modules.sh
```

The script writes `dist/modules/<goos>-<goarch>/<module>` for every bundled
module. The core resolves artifacts from `NGINX_UI_MODULES_DIR` (default
`/etc/nginx-ui/modules`), so a release ships the directory next to the binary
and the container image copies it into place.

The release pipeline builds modules for the container platforms
(linux/amd64, linux/arm64, linux/arm, linux/riscv64). The DNS and ACME modules
are large because they link every provider, so the remaining architectures stay
binary-only until needed.

## Storage

Every module gets a private data directory, `NGINX_UI_MODULE_DATA_DIR`, created
and owned by the core. It survives module upgrades and is removed only when the
module is uninstalled. `internal/modulekit` provides the read/write helpers a
module can link without pulling in core dependencies.

The core's relational database is not exposed to modules. Capabilities whose
records must be queried or joined centrally keep that metadata in the core
until a shared storage contract exists; a module on a headless node owns only
its own state. This is deliberate: a reverse database API would let any
installed module read another module's records and would make the signed
module boundary meaningless.

## Route compatibility

Moving a capability into a module must not change the frontend in the same
step. A module may claim an existing prefix through `legacy_routes`; the core
dispatches matching requests to the module before the built-in handler. The
migration order for one capability is:

1. Add `legacy_routes` to the module manifest and enable the module.
2. Verify the module serves the same requests as the built-in handler.
3. Delete the built-in handler.
4. Remove the prefix from `legacy_routes` once the frontend calls the module
   API directly.

## Implementation status

- `internal/coremodules` hosts modules for both a full node and a headless
  node. It owns install, version retention, rollback, workers, permissions,
  health, collect and the per-module data directory.
- `internal/coremodules` also registers built-in modules, refuses to uninstall
  a mandatory module, enforces hard dependencies on install, disable and
  uninstall, and gates the routes of a disabled builtin.
- `internal/builtinmodules` is the canonical list of modules compiled into a
  full node. `settings` and `users-base` are mandatory builtins; `users-ext`
  ships as the optional `nginx-users-ext-module` controller artifact and
  declares a hard dependency on `users-base`. `dns` ships as the optional
  `nginx-dns-controller-module` controller artifact; the core keeps its domain
  storage provider, the DNS-01 challenge routes and the runtime-node fallback.
  `nodes` ships as the optional `nginx-nodes-module` controller artifact; the
  core keeps the enabled-node WebSocket, the node transport and credential
  helpers, and the analytic node status poller.
- `internal/modules/notify` owns the notification and external-notification
  APIs; delivery services stay in the core.
- `internal/modules/certstore` owns the certificate store, basic management
  and revocation; `internal/modules/acme` owns ACME accounts, DNS credentials
  and providers, issuance, account key rotation and the issuance WebSocket.
  The certificate record service itself is core-owned (`internal/certstore`),
  so `acme` no longer depends on the `cert-store` management module. The
  certificate page feature belongs to the store module.
- The external ACME executor is named `acme-node` (formerly `nginx-acme`); the
  old registration is retired on upgrade.
- `internal/modules/nginxmanagement` owns the management API: sites, streams,
  snippets, access control, configuration, templates, upstreams and ingress,
  and the public maintenance page. The record stores stay in the core, and
  nginx basic control is not part of it.
- `internal/moduleio` is the seam a module uses to reach the local files module
  without importing the plugin host, keeping the module package acyclic.
- Modules declare provided and required capabilities, with optional
  per-capability scopes (`local` or `node`). The host resolves local providers,
  and `nodemodule.Capabilities` resolves the selected node's capabilities for
  `GET /api/modules/capabilities`; page resolution checks only the allowed
  side. The module manager shows
  which capabilities are available and which module provides them, and a page
  with a missing declared capability shows an advisory banner. A controller
  preferring a remote provider for one of its own features is still pending.
- Uninstalling a module with enabled dependents is rejected unless the caller
  requests a cascade; a cascade removes dependents deepest first and the module
  manager lists them in the confirmation.
- `internal/modules/settings` owns the settings center API.
  `internal/modules/usersbase` owns local sign-in, account state and user
  management; `internal/modules/usersext` owns OIDC and CASdoor. The account
  store and session service stay in the core, because the authentication
  middleware needs them before a module can be reached.
- `internal/nodemodule` returns one neutral module view for a local and a
  remote node, and dispatches a capability action to the module of the
  selected node. Handlers call `Ensure`/`Run`/`RunInto` once instead of
  branching on the node kind; the core injects the runner for modules it hosts.
- `GET /api/modules/navigation` is the single source for the node kind, feature
  flags, module menus, page ownership and the pages a node cannot serve. The
  frontend keeps no local copy of that knowledge.
- The module manager drives every node through the module API; it no longer
  picks between a plugin endpoint and a node endpoint.
- A module serves its page or API through `/api/modules/<name>/http/<path>`.
  The gateway works for a core-hosted module and for a remote node, so a menu
  a module declares renders wherever the module runs.
- Metrics are split: `metrics-display` (builtin) owns the dashboard feature and
  the analytics API, and `metrics-collect` (worker) provides the data. The
  collector runs as a persistent worker, so a refresh does not start a process.
  The dashboard falls back to the in-process collector only when the artifact
  is missing, and still renders when no provider is reachable so it can report
  the capability as disabled.
- The dashboard features of a local display module stay authoritative when a
  remote node is selected: a module with the `ui` permission contributes its
  feature flags to the frontend on either node kind.
- The terminal page is served by the built-in `terminal` module; a node runs
  the `terminal-node` duplex executor (formerly `nginx-terminal`) with the same
  contract. The in-process PTY remains the fallback.
- The `files` module owns allowlisted file reads and transactional writes on
  both node kinds; it replaced the separate `nginx-files` and `nginx-apply`
  artifacts, and the core retires the old registrations on upgrade. A shell
  with no modules installed still serves the core apply endpoint, which the
  controller uses for basic site deployment.
- Nginx basic `test`, `reload` and `restart` run in the core on both node kinds.
  The agent exposes them under `/agent/v1/nginx/*`; the controller keeps the
  caller's restart operation id and translates the agent snapshot on status
  polls, so the frontend poller is unchanged.
- Raw log reads on a node come from the `log-display` module (formerly
  `nginx-log`) with the same byte paging; the in-process reader remains the
  fallback. The log page, search, analytics, geo maps and index administration
  are served by the built-in `log-management` module.
- DNS record management and ACME challenge handling go through the built-in
  `dns` module; a node runs the `dns-node` executor (formerly `nginx-dns`) and
  provider credentials travel with the action.
- `internal/localmodules` is gone; the controller's local modules use the same
  host as a headless node.
- `legacy_routes` in the manifest lets a module take over an existing `/api`
  prefix while the built-in handler is retired.

## Capability status

| Capability | Module | Local | Remote |
| --- | --- | --- | --- |
| Dashboard metrics | `metrics-collect` (worker) | module, in-process fallback | module |
| Dashboard display | `metrics-display` (builtin) | module | not available |
| Server dashboard | `metrics-display` + `metrics-collect` | module, fallback | module |
| Web terminal | `terminal` (builtin) + `terminal-node` | module, fallback | `terminal-node` |
| nginx test/reload/restart | Core | core | core |
| Self check | `selfcheck` (builtin) + `selfcheck-node` | module, fallback | `selfcheck-node` |
| File reads and transactional writes | `files` | module hooks | module |
| Raw log page | `log-display` | module, fallback | module |
| Log management | `log-management` (builtin) | module | not available |
| DNS management and challenges | `dns` (artifact) + `dns-node` | module, fallback | `dns-node` |
| ACME accounts, issuance and key rotation | `acme` (builtin) | module, core pipeline | `acme-node` |
| Log store | `log-store` (builtin) | module (lifecycle) | not available |
| Log collection | `log-collect` (builtin) | module (cron runs it) | not available |
| Log indexing, search, analytics | `log-store` + `log-management` (builtin) | module (kernel-started indexer) | not available |
| Sites, streams, snippets, config | `nginx-management` (builtin) | module | not available |
| Certificate store and deployment | `cert-store` (builtin) | module | not available |
| Settings center | `settings` (builtin) | module | not available |
| Users and auth | `users-base` (builtin), `users-ext` (artifact) | module | not available |
| Notifications | `notify` (builtin) | module | not available |
| Audit records | `audit` (builtin) | module | not available |
| License inventory | `license` (builtin) | module | not available |
| GeoIP database download | `geoip` (builtin) | module | not available |
| Upgrade and release channel | `upgrade` (builtin) | module | not available |
| Backup, restore and auto backup | `backup` (builtin) | module | not available |
| LLM sessions and completions | `ai` (builtin) | module | not available |
| Host setup over SSH | `host-mode` (builtin) | module | not available |
| Nodes and clustering | `nodes` (artifact) | module, controller-local | not available |
| MCP server and tokens | `ai` (builtin) | module | not available |

The remaining core capabilities are either central services (authentication,
settings, database-backed records) or features whose data model is the core's
database. Moving them into modules needs a shared storage contract; a private
module data directory cannot join or query core records.

## Branch status

The core/modules/frontend split was implemented on the `core-unification`
branch. The phases landed incrementally, each one building and testing clean.

| Phase | Status | Result |
| --- | --- | --- |
| 0 contract | done | Signed manifest with routes, legacy routes, menu, settings, permissions, dependencies; ADR |
| 1 core merge | done | One module host (`coremodules`), one dispatcher (`nodemodule`), one neutral module view for local and remote nodes |
| 2 local parity | done | Every bundled module installs and runs on a full core; lifecycle, settings and pages match a headless node |
| 3 feature modules | partial | Module-backed: dashboard metrics, terminal, self-check, file I/O, raw log page, log store lifecycle and log collection, DNS records and challenges. Core-owned: nginx basic control. Still core: local ACME issuance, log analytics, database-backed records |
| 4 manifest-driven frontend | done | The frontend reads node kind, features, menus, page ownership and unsupported pages from the registry; no local copies of route/feature maps |
| 5 build/release | done | Module build script, per-platform release jobs and Docker bundling |
| 6 cleanup | partial | Permissions enforced on both node kinds, disable/uninstall separated, legacy dispatch unified, platform layer free of node-kind branches; feature handlers still carry capability gates |
| 7 built-in modules | done | Builtin module kind, mandatory modules, hard dependency rules and local capability resolution are in place; `settings`, `users-base`, `users-ext`, `nginx-management`, `metrics-display`, `log-management`, `cert-store`, `acme`, `notify`, `license`, `geoip`, `upgrade`, `backup`, `ai`, `host-mode`, `dns`, `terminal`, `selfcheck`, `audit`, `log-store` and `log-collect` are builtins |

### Verification

- `GOWORK=off go build -tags=unembed ./...`
- `GOWORK=off go build -tags=jsoniter ./...` (release build tags)
- `GOWORK=off go test -tags=unembed -race -cover -count=1 ./...` (128 packages, no data race)
- `GOWORK=off go vet -tags=unembed ./...`
- `bun run lint`, `bun run typecheck`, `bun run test`, `bun run build`

### Known gaps

- Module state is node-local. A shared storage contract for database-backed
  capabilities is not implemented. Built-in modules can use the core services
  directly, but moving their stores out of the core still needs that decision.
- Certificate issuance still runs in the core for the local node. A certificate
  issued through a node's ACME module records its `IssueNodeID`; auto-renew
  asks that node for the leaf certificate and dispatches `acme.issue` there.
  Short-lived node certificates use the ARI schedule, longer-lived ones the
  renewal threshold. The renewed material is copied to explicit `SyncNodeIds`
  replicas; discovering referencing nodes, the node-side renewal spec and the
  handover flow remain pending.
- The log indexer lives in `internal/modules/logstore/nginxlog` and its
  lifecycle is owned by `log-store` (the host starts and stops it, and boot-time
  start is gated by the persisted module state). A headless node still cannot
  index logs. `log-collect` declares a local `logs` capability instead of a hard
  dependency and checks both module states at the start of a cron run, so the
  store can be removed alone and toggling either module takes effect on the
  next run.
- The audit trail is a bounded local JSONL file with rotation, a 30-day default
  retention (configurable, 0 keeps indefinitely) and JSONL export; it records
  mutating requests only while the audit module is enabled and supports method,
  user, path and since filters.
- Modules installed in the pre-branch per-module directories are not migrated;
  the core reinstalls them on demand.

## Reviewing this branch

The implementation is concentrated in a few packages:

| Path | Role |
| --- | --- |
| `internal/coremodules` | Module host: install, validation, workers, rollback, settings, data directories |
| `internal/nodemodule` | Dispatcher: neutral module view, actions, permissions, lifecycle |
| `internal/agent`, `internal/agentapi`, `internal/agentclient` | Node API, wire contract, client |
| `api/modules` | Registry, navigation, HTTP gateway, settings, legacy dispatch |
| `api/plugins` | bundled module table, builtin registration and mounting, local runner, file/read hooks, local module host and compatibility install API |
| `internal/builtinmodules` | Modules compiled into a full node |
| `internal/modules/settings` | Built-in settings module and its routes |
| `internal/modules/nginxmanagement` | Built-in management module: sites, streams, snippets, access control, config, templates, upstreams, ingress |
| `internal/modules/metricsdisplay` | Built-in dashboard display module: feature, analytics API and analytics WebSocket |
| `internal/modules/logmanagement` | Built-in log management module: raw page, search, analytics, geo maps, index administration |
| `internal/modules/logstore` | Built-in log store module: log-store capability |
| `internal/modules/logstore/nginxlog` | Log parser, indexer, searcher and analytics service used by the store |
| `internal/modules/logcollect` | Built-in log collection module: incremental indexing job |
| `internal/modules/certstore` | Built-in certificate store module: import, export, archive, revoke, self-signed, deployment |
| `internal/modules/certstore/store` | Certificate record storage provider (`cert-store/certificates`) |
| `internal/modules/acme` | Built-in ACME module: accounts, DNS credentials and providers, issuance WebSocket |
| `internal/modules/acme/store` | ACME account and DNS credential storage providers (`acme/accounts`, `acme/dns_credentials`) |
| `internal/modules/notify` | Built-in notify module: in-app and external notification APIs |
| `internal/modules/notify/store` | Notification per-domain storage provider (`notify/notifications`) and the core write client |
| `internal/modules/audit` | Built-in audit module: sensitive module-action audit read API |
| `internal/modules/license` | Built-in license inventory module |
| `internal/modules/license/store` | Embedded license inventory storage provider (`license/components`) |
| `internal/modules/geoip` | Built-in GeoIP database status and download module |
| `internal/modules/upgrade` | Built-in upgrade module: release discovery, channel, upgrade WebSocket |
| `internal/modules/backup` | Built-in backup module: backup, restore (setup included), auto backup |
| `internal/modules/backup/store` | Auto-backup per-domain storage provider (`backup/auto_backup`) |
| `internal/modules/ai` | Built-in AI module: LLM sessions, completions, models, code completion WebSocket, MCP server and tokens |
| `internal/modules/hostmode` | Built-in host-mode module: SSH setup wizard and host key trust |
| `internal/modules/nodes` | Node and namespace management handlers served by the `nginx-nodes-module` artifact; the enabled-node WebSocket handler stays core-owned |
| `internal/modules/dns` | Built-in DNS module: domains, records, DDNS, ACME challenges |
| `internal/modules/terminal` | Built-in terminal module: PTY endpoint and page feature |
| `internal/modules/selfcheck` | Built-in self-check module: API, probe WebSocket and page feature |
| `internal/moduleio` | Local files module seam for in-core modules |
| `internal/storageapi` | Standard-library-only storage contract types and interfaces (Phase 0) |
| `internal/storage` | Host-side storage broker with grants, routing, audit and an in-memory provider (Phase 0) |
| `internal/storage/fileprovider` | AES-GCM file-backed storage provider for module data directories |
| `internal/storagehost` | Gateway, broker and provider registration shared by the full core and the headless agent |
| `internal/storage/dbprovider` | Database-backed storage provider over the `storage_records` table with AES-encrypted secrets |
| `internal/modules/usersbase`, `internal/modules/usersext` | Built-in user modules: local sign-in and account management, external identity providers |
| `internal/authredirect` | Shared SPA login redirects for callbacks and MFA pre-auth |
| `app/src/lib/node/navigation.ts` | Frontend navigation, feature flags and page gating |
| `.github/scripts/build-modules.sh` | Bundled module artifacts |
| `docs/guide/module-development.md`, `docs/guide/core-migration.md` | Module contract and upgrade notes |

## Consequences

- `controller`, `agent`, `runtime node` disappear from code and documentation.
- `IsRuntime` branches, the runtime route allowlist and node scoping are
  deleted once the frontend talks to a node directly.
- Feature flags are derived from installed modules; there is no separate
  feature table.
