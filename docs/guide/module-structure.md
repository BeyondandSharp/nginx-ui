# Module Structure (Design Baseline)

> Status: implemented for module surfaces. Every capability in the inventory is
> a built-in or external module with a manifest, dependency rules and capability
> declarations; the migration order is complete. Long-lived stores stay in core
> tables while the [storage contract](./module-storage-contract.md) pilots move
> their reads and writes behind per-module providers, and node-local records
> move into a database owned by each node under the
> [node database migration](./node-db-migration-plan.md); the node-renewal
> artifacts remain design work, as recorded in the implementation status and
> known gaps.

## Principles

- Only the module host and the nginx basic functions are not modules.
- Every other capability is a module that can be installed and uninstalled on
  an instance. An instance is any running core, full or headless.
- `settings` and `users-base` are mandatory modules. They cannot be uninstalled.
- A module that only displays data or manages remote data does not depend on the
  module that collects or stores it. It needs a reachable interface, local or
  remote, at run time.
- Three dependency types are possible:
  - **Module dependency (hard)**: the modules must be installed together and
    share local state. Example: `users-ext` needs `users-base`.
  - **Capability dependency (runtime)**: the module needs a reachable interface,
    local or remote. Example: `metrics-display` needs a metrics interface.
  - **Soft dependency**: the feature degrades when the other module is missing.
    Example: `acme` uses `notify` for renewal alerts.
- A capability is visible on an instance only when the module that provides its
  user-facing part is installed there. Actions resolve to the local provider, a
  reachable remote provider, or the capability is disabled.

## Core

| Core | Capability |
| --- | --- |
| Module host | Install, uninstall, signature, dependency resolution, permissions, schedule, remote interface, module settings registration, navigation |
| Nginx basic | `test`, `reload`, `restart`, `status` |
| Platform primitives | Event bus, encryption parameters and module secrets, audit events, capability resolution |

The nginx basic functions stay in the core so an operator can always test,
reload or restart nginx even when every optional module is uninstalled. Process
start/stop and supervision belong to `nginx-management`.

## Capability map

### Nginx

| Sub-item | Module | Required | Hard dependency | Capability dependency | Uninstall effect |
| --- | --- | --- | --- | --- | --- |
| Basic functions | Core | Core | — | — | Cannot be uninstalled |
| Management | `nginx-management` | No | — | File interface, settings interface | Management pages and API disappear; nginx keeps running and basic functions remain |
| Remote interface | Core (basic) + `nginx-management` (management) | — | — | — | Basic interface remains; management interface follows the module |

`nginx-management` covers process start/stop, configuration parsing, sites,
streams, snippets, access control, upstreams, ingress, templates and maintenance
mode.

### Metrics

| Sub-item | Module | Required | Hard dependency | Capability dependency | Uninstall effect |
| --- | --- | --- | --- | --- | --- |
| Collection | `metrics-collect` | No | — | Settings interface | No local collection or exposure |
| Display | `metrics-display` | No | None | Metrics interface, local or remote | No metrics UI; collection is unaffected |
| Remote interface | Exposed by `metrics-collect` | — | — | — | Follows the module |

Collection covers gathering, snapshots and history, alerting and upstream
health.

### Logs

| Sub-item | Module | Required | Hard dependency | Capability dependency | Uninstall effect |
| --- | --- | --- | --- | --- | --- |
| Store | `log-store` | No | — | Settings interface | Index store disappears |
| Collection | `log-collect` | No | — | `logs` (local) | `log-store` removal is independent; collection stays installed and its scan skips while no local store is available |
| Display | `log-display` | No | None | Log interface, local or remote | Log page disappears; collection is unaffected |
| Management | `log-management` | No | — | Log interface, local or remote | Query, search, analysis and Geo disappear |
| Remote interface | Exposed by `log-store` | — | — | — | Follows the module |

`log-display` has no module dependency: it can render a remote instance's logs.

### Terminal

| Sub-item | Module | Required | Hard dependency | Capability dependency | Uninstall effect |
| --- | --- | --- | --- | --- | --- |
| Local | `terminal` | No | — | Authentication interface | Terminal entry disappears |
| Remote | Exposed by `terminal` | — | — | — | Same as local |

### DNS

| Sub-item | Module | Required | Hard dependency | Capability dependency | Uninstall effect |
| --- | --- | --- | --- | --- | --- |
| Domain store | Core | Yes | — | — | Stays with the core for the DNS-01 challenge actions and the runtime-node fallback |
| Management | `dns` (artifact) | No | — | Settings interface | Domain, record and DDNS API disappears |
| DNS-01 challenge and node execution | Core + `dns-node` | — | — | — | Stays available |

### Certificates

| Sub-item | Module | Required | Hard dependency | Capability dependency | Uninstall effect |
| --- | --- | --- | --- | --- | --- |
| Store | `cert-store` | No | — | File interface | Certificate store disappears |
| Basic management | `cert-store` | No | — | File interface | Import, export, revoke, archive, self-signed and deployment disappear |
| ACME store | `acme` | No | — | Settings interface | ACME account store disappears |
| ACME issuance | `acme` | No | — | Certificate record interface, DNS provider for DNS-01 | Issuance and renewal disappear |
| Remote interface | Exposed by `cert-store` and `acme` | — | — | — | Follows the modules |

### Self-check

| Sub-item | Module | Required | Hard dependency | Capability dependency | Uninstall effect |
| --- | --- | --- | --- | --- | --- |
| Collection | `selfcheck` | No | — | Settings interface | Self-check execution disappears |
| Display | `selfcheck` | No | — | Local or remote self-check interface | Self-check UI disappears |
| Remote interface | Exposed by `selfcheck` | — | — | — | Follows the module |

### Reboot

| Sub-item | Module | Required | Hard dependency | Capability dependency | Uninstall effect |
| --- | --- | --- | --- | --- | --- |
| Local | `reboot` | No | — | Settings interface | Reboot entry disappears |
| Remote | Exposed by `reboot` | — | — | — | Same as local |

### Files

| Sub-item | Module | Required | Hard dependency | Capability dependency | Uninstall effect |
| --- | --- | --- | --- | --- | --- |
| Management | `files` | No | — | Settings interface | File management and transactional writes disappear |
| Remote interface | Exposed by `files` | — | — | — | Follows the module |

### Users

| Sub-item | Module | Required | Hard dependency | Capability dependency | Uninstall effect |
| --- | --- | --- | --- | --- | --- |
| Store | `users-base` | Yes | — | — | Cannot be uninstalled |
| Management | `users-base` | Yes | — | — | Cannot be uninstalled |
| External identity | `users-ext` (artifact) | No | `users-base` | — | OIDC and CASdoor sign-in disappear; local users and password sign-in are unaffected |

`users-base` keeps only local user management: local accounts, sign-in,
sessions, 2FA, passkeys, API tokens and sign-in protection. `users-ext` adds
OIDC, CASdoor, LDAP and external directory mapping, plus an optional remote user
interface. User management is not exposed remotely by default.

## Module inventory

| Module | Sub-items | Required | Hard dependency |
| --- | --- | --- | --- |
| Core | Nginx basic, basic remote interface, module architecture, built-in module kind, mandatory modules, hard dependency resolution | Core | — |
| `settings` | Settings center, module settings registration | Yes | — |
| `users-base` | User store and management | Yes | — |
| `users-ext` | User remote interface and external identity | No | `users-base` |
| `nginx-management` | Nginx management and management remote interface | No | — |
| `metrics-collect` | Metrics collection and remote interface | No | — |
| `metrics-display` | Metrics display | No | None |
| `log-store` | Log store and remote interface | No | — |
| `log-collect` | Log collection | No | — |
| `log-display` | Log display | No | None |
| `log-management` | Log management | No | — |
| `terminal` | Terminal local and remote | No | — |
| `dns` | DNS management (controller artifact); the store and challenge routes stay core-owned | No | — |
| `cert-store` | Certificate store, basic management and remote interface | No | — |
| `acme` | ACME store, issuance and remote interface | No | — |
| `selfcheck` | Self-check collection, display and remote interface | No | — |
| `reboot` | Reboot local and remote | No | — |
| `files` | File management and remote interface | No | — |

## Additional modules

These capabilities exist in the backend but are not in the ten-row capability
table. They are still modules.

| Capability | Module | Required | Capability dependency |
| --- | --- | --- | --- |
| Settings center | `settings` | Yes | — |
| Nodes and clustering | `nodes` (artifact) | No | File interface, certificate interface (local) |
| Backup, restore and auto backup | `backup` | No | File interface |
| Upgrade, version and channel | `upgrade` | No | File interface |
| Notifications and external notifications | `notify` | No | — |
| Audit records and search | `audit` | No | — |
| License | `license` | No | — |
| LLM and MCP | `ai` | No | Authentication interface |
| GeoIP database | `geoip` | No | Soft dependency of `log-management` |
| Host mode over SSH | `host-mode` | No | File interface |

## Dependency rules

- A module with a hard dependency cannot be installed without it.
- Uninstalling a module that has installed dependents is rejected with the list
  of dependents, or requires an explicit cascade confirmation.
- Mandatory modules cannot be uninstalled.
- Capability dependencies are checked at run time: the local provider is used
  when it is installed and healthy; otherwise a reachable remote interface is
  used; otherwise the capability is disabled.
- A display or management module must never list a collector or store module as
  a hard dependency. It may only declare a capability dependency.
- A provider module exposes its remote interface independent of whether a
  display module is installed on the same instance.

## Capability resolution

```text
local module (installed, enabled, healthy)
        │ yes
        ▼
   local provider
        │ no
        ▼
remote interface reachable ──► remote provider
        │ no
        ▼
    disabled
```

Examples:

- An instance with `metrics-display` shows local metrics when it also has
  `metrics-collect`, and remote metrics when a reachable instance exposes the
  metrics interface. Without either, the page reports the capability as
  disabled.
- An instance with `log-display` can show logs from a remote `log-store`; it
  does not need `log-collect` installed.
- An instance with `nginx-management` and no local file module sends the file
  operations to a reachable file interface; without one, the action is disabled.

## Uninstall behavior

| Action | Result |
| --- | --- |
| Uninstall `nginx-management` | Site, stream, snippet, access control, upstream, ingress, template and maintenance pages and API disappear; nginx keeps running; basic test/reload/restart remain |
| Uninstall `metrics-collect` | Local collection and the metrics remote interface stop; remote display modules lose the data source |
| Uninstall `metrics-display` | Metrics UI disappears; collection keeps running |
| Uninstall `log-display` | Log page disappears; collection and store are unaffected |
| Uninstall `log-collect` | Indexing stops; existing index data remains |
| Uninstall `cert-store` while `acme` is installed | Allowed: issuance uses the core certificate record service, so `acme` keeps working |
| Uninstall `files` while a module that needs the file interface is installed | Rejected or requires cascade confirmation |
| Uninstall `users-base` or `settings` | Not allowed |

## users-base and users-ext

`users-base` (mandatory):

- Local user store and management UI.
- Password sign-in, sessions, 2FA, passkeys, recovery codes.
- API tokens, sign-in protection, ban list.
- No external identity provider and no remote user interface.

`users-ext` (optional, hard dependency on `users-base`):

- OIDC, CASdoor and LDAP providers.
- External directory mapping and optional synchronization.
- Optional remote user interface, disabled by default.

## Implementation gap

| Target module | Current state |
| --- | --- |
| Core nginx basic | Done. The core runs `test`, `reload` and `restart` locally and exposes them on the node API; the `nginx-control` module is gone |
| `nginx-management` | Partial. Built-in module owns the API of sites, streams, snippets, access control, config, templates, upstreams and ingress plus the public maintenance page. The record stores and file orchestration remain in the core |
| `metrics-collect` | Done. The collector module is named `metrics-collect` and provides the `metrics` capability; the external interface is unchanged |
| `metrics-display` | Partial. A builtin display module owns the dashboard feature and the analytics API/WebSocket. The page itself is still an SPA route, and the module needs the `metrics` capability at run time |
| `log-store`, `log-collect`, `log-management` | The log API (raw page, search, analytics, geo, index administration) is a built-in `log-management` module. `log-store` provides the log-store capability and owns the indexer lifecycle; `log-collect` declares a local `logs` capability (soft dependency) and owns the periodic incremental indexing job, which checks both module states on each run |
| `log-display` | Partial. The external raw-log reader is named `log-display` and provides the `logs` capability. The page itself is still an SPA route gated by `log-management` |
| `reboot`, `files` | Existing modules, mostly aligned |
| `cert-store` | Partial. The built-in module in `internal/modules/certstore` owns the certificate store and basic management (import, export, archive, revoke, self-signed, deployment). The certificate store service stays in the core |
| `acme` | Partial. The built-in `acme` module owns ACME accounts, DNS credentials/providers, issuance and account key rotation; the node-side executor is `acme-node` (formerly `nginx-acme`). Automatic renewal and ARI are implemented in the core cert service; a node-issued certificate's renewal is dispatched to its origin node and synced to explicit `SyncNodeIds` replicas. Discovering referencing nodes, the node renewal spec and handover remain pending |
| `users-base`, `users-ext` | API split: `users-base` stays a mandatory builtin so the authentication middleware and the mandatory modules keep direct access; `users-ext` is a controller artifact that reads the builtin's user and session records |
| `audit` | Partial. The built-in module owns a local JSONL trail of mutating requests (`GET /api/audit/events` with method/user/path/since filters, rotated at 8 MB, no bodies or headers), the sensitive module-action read API (`GET /api/audit/module-actions`) and the module-manager view of recent entries. The trail records only while the module is enabled, keeps 30 days by default (`NGINX_UI_AUDIT_RETENTION_DAYS`, 0 keeps indefinitely) and prunes on enable and rotation; the module manager filters and exports JSONL |

## Implementation status

| Item | Status |
| --- | --- |
| Built-in module kind | Done. The host registers compiled-in modules, refuses to uninstall mandatory ones, enforces hard dependencies and gates their routes on the enabled state |
| Core nginx basic | Done. `test`, `reload` and `restart` live in the core on both node kinds; the controller translates the remote restart operation id to the agent's |
| `settings` | Done. Built-in mandatory module; the settings center API lives in `internal/modules/settings` and mounts on the authenticated API group |
| `users-base` | Done. Built-in mandatory module in `internal/modules/usersbase`: local accounts, sign-in, sessions, 2FA, passkeys, recovery codes, API tokens, sign-in protection and user management |
| `users-ext` | Done. Controller artifact `nginx-users-ext-module` in `cmd/plugins/users-ext`: the public OIDC and CASdoor routes, with a hard dependency on the `users-base` builtin. The handler package stays in `internal/modules/usersext`; removing the artifact answers 404 on the five public routes |
| `files` | Done. One external module named `files` owns allowlisted reads and transactional writes on both node kinds; `nginx-files` and `nginx-apply` are gone, and their left-over registrations are retired on upgrade |
| `nginx-management` | Partial. Built-in module in `internal/modules/nginxmanagement` owns the management API (sites, streams, snippets, access control, config, templates, upstreams, ingress), the WebSocket routes of sites and upstreams and the public maintenance page. The record stores remain core, and the management interface is not exposed remotely yet |
| `metrics-collect` | Done. External collector module (formerly `nginx-performance`) provides the `metrics` capability and the remote interface |
| `cert-store` | Partial. Built-in module owns the certificate store, basic management and revocation WebSocket, provides the `certificates` capability and gates the certificate page. The store service stays in the core; ACME accounts and issuance are owned by the `acme` module |
| `acme` | Partial. Built-in module in `internal/modules/acme` owns the ACME account API, DNS credentials/providers, issuance, account key rotation and the issuance WebSocket. It has no hard dependency on `cert-store`: the certificate record service is core-owned, so the store can be removed alone. The external node executor is `acme-node`. Automatic renewal and ARI scheduling run in the core cert service; a node-issued certificate records `IssueNodeID`, its renewal is dispatched to that node, short-lived node certificates use ARI, and renewed material is synced to explicit `SyncNodeIds` replicas. Discovering referencing nodes, the node renewal spec and handover remain pending |
| `notify` | Partial. Built-in module in `internal/modules/notify` owns the notification and external-notification APIs and provides the `notify` capability. Delivery services and their stores stay in the core |
| `license` | Partial. Built-in module in `internal/modules/license` owns the component license inventory API; the inventory service stays in the core |
| `geoip` | Partial. Built-in module in `internal/modules/geoip` owns the database status and download endpoints; the database reader stays in the core for log analytics |
| `upgrade` | Partial. Built-in module in `internal/modules/upgrade` owns release discovery, the upgrade channel and the upgrade WebSocket; the upgrader service stays in the core |
| `backup` | Partial. Built-in module in `internal/modules/backup` owns backup, restore (including the setup-time restore), and auto backup; the archive service stays in the core |
| `ai` | Partial. Built-in module in `internal/modules/ai` owns LLM sessions, chat completions, model listing, title generation, the code completion WebSocket and the MCP server and token management. The provider and MCP services stay in the core |
| `host-mode` | Partial. Built-in module in `internal/modules/hostmode` owns the host setup wizard (SSH key management, discovery, connection test, host key trust); the SSH transport stays in the core |
| `nodes` | Done. Controller artifact `nginx-nodes-module` in `cmd/plugins/nodes` serves the node and namespace management HTTP API (pairing, credentials, reload/restart, sync, reboot, namespaces). The handler package stays in `internal/modules/nodes`; the core keeps the enabled-node WebSocket, node transport/authentication, credential crypto helpers and the analytic status poller. The routes are controller-local and are not dispatched to a runtime agent |
| `dns` | Done. Controller artifact `nginx-dns-controller-module` in `cmd/plugins/dns-controller`: the domain, record and DDNS API. The handler package stays in `internal/modules/dns`; the core owns the DNS domain storage provider, the DNS-01 challenge actions and the runtime-node fallback. Removing the artifact answers 404 on the CRUD prefixes and keeps the challenge actions |
| `terminal` | Partial. Built-in module in `internal/modules/terminal` owns the PTY endpoint and terminal page feature; the node executes the `terminal-node` duplex module, and the in-process PTY remains a fallback |
| `selfcheck` | Partial. Built-in module in `internal/modules/selfcheck` owns the self-check API, probe WebSocket and page feature; the node executes the `selfcheck-node` task set, and the in-process checks remain a fallback |
| `metrics-display` | Partial. Built-in module owns the dashboard feature, the analytics API and the analytics WebSocket. It declares the `metrics` capability dependency; the module manager reports the resolved provider, while a page-level disabled state is still pending |
| `log-management` | Partial. Built-in module in `internal/modules/logmanagement` owns the log API: raw page, search, analytics, geo maps and index administration, plus the log WebSocket. `log-store` provides the log-store capability and owns the indexer lifecycle; `log-collect` owns the incremental indexing job, declares a local `logs` capability and checks both module states on each run |
| `log-display` | Partial. The external raw-log reader (formerly `nginx-log`) provides the `logs` capability. The page feature is owned by `log-management` until the display/management split is complete |
| Capability resolution | Partial. Modules declare `provides`, `capabilities` and optional per-capability `capability_scopes` (`local` or `node`); the host resolves local providers, the dispatcher resolves the capabilities of the selected node, `GET /api/modules/capabilities` exposes them, the module manager shows availability and the SPA shows an advisory banner when a page's declared capability has no provider on the scope it allows |
| Frontend page ownership | Done. Modules declare the route prefixes they own; the navigation endpoint reports each page with its module and enabled flag, and the SPA gates routes and sidebar entries from that data instead of a hardcoded feature-to-route map |
| Dependency rules | Partial. Hard dependencies, mandatory modules and cascade uninstall (dependents first) are enforced in the host; `users-ext` depends on `users-base`, so the base cannot be removed alone. The node API and the module manager support the cascade confirmation. Capability providers such as `files` still degrade instead of blocking, and a remote cascade reports only the target state |
| Migration order | Done. Steps 1-6 are executed: settings/users-base/files, nginx-management, the metrics and log split, cert-store/acme with renewal, account rotation and ARI, the remaining modules, and the dependency rules. Stores that still live in the core and the node-renewal design are tracked as known gaps |
| Storage contract | Partial. The broker, gateway, DB/file providers and per-module providers exist; notify, backup, license, cert-store, acme, dns and users-base now read or write through them, with GORM fallbacks before registration. The remaining gaps are listed in the storage contract status and the adoption guide |
| Node database | Phase 0 and Phase 1 done: the [ownership contract](./node-db-ownership.md), the frozen [schema snapshot](./node-db-schema-snapshot.md) (SHA-256 `e4bd7b607cec36eaf02854c25305fd82855b06fe1d78b482df52645068413f55`), the [rollback runbook](./node-db-rollback.md) and the [operations guide](./node-db-operations.md) are published; `internal/nodedb` is CGO-free and its race suite passes; the controller CLI (`nginx-ui node-db`) and the static node module exist. Phase 2 is partial (`nginx-management` v1-v4 shard, store, `storageapi.Provider` and import/verify landed; controller adapters and the read-only transition pending); Phase 3 is partial (`cert-store` v1-v2 shard, sealed material, provider and import/verify landed; ACME issuance/renewal and the artifact switch pending); Phase 4 is partial (`node-db-export/v1` export/import/verify-import tooling landed; task dispatch, retry and offline handling pending); Phase 5 is pending. The controller still writes the current tables until the cutover. Known gaps are listed in the [migration plan](./node-db-migration-plan.md#known-gaps) |

## Migration order

1. Extract the core services into mandatory and optional modules, starting with
   `settings`, `users-base`, `files`.
2. Move nginx basic functions from `nginx-control` into the core; build
   `nginx-management` on top of the file interface.
3. Split the metrics display and the log store, collection, management and
   display.
4. Move the certificate store, then add renewal, account rotation and ARI to
   `acme`.
5. Add the remaining modules: `nodes`, `backup`, `upgrade`, `notify`, `audit`,
   `license`, `ai`, `geoip`, `host-mode`.
6. Enforce the dependency rules in the module host: hard dependencies, cascade
   uninstall, mandatory modules, capability resolution.
