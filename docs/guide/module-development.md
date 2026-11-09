# Module Development

A module is a signed executable that gives a core a capability. The core owns
the node, the module owns the business logic, and the frontend renders whatever
the module registry reports.

## Artifact layout

```text
<modules>/<goos>-<goarch>/<artifact>
```

The core resolves a bundled module from `NGINX_UI_MODULES_DIR` (default
`/etc/nginx-ui/modules`). `bash .github/scripts/build-modules.sh` produces the
layout and ships it in the release archive and the Docker image
(`/etc/nginx-ui/modules`).

Node modules keep the name of their `cmd/<name>` package
(`cmd/nginx-acme-module` -> `nginx-acme-module`). Controller modules live in
`cmd/plugins/<dir>` and are always named `nginx-<dir>-module`: `license` ->
`nginx-license-module`, `geoip` -> `nginx-geoip-module`, `metrics-display` ->
`nginx-metrics-display-module`, `selfcheck-controller` ->
`nginx-selfcheck-controller-module`, `terminal-controller` ->
`nginx-terminal-controller-module`, `upgrade` -> `nginx-upgrade-module`,
`cert-store` -> `nginx-cert-store-module`, `acme-controller` ->
`nginx-acme-controller-module`, `log-store` -> `nginx-log-store-module`,
`backup` -> `nginx-backup-module`, `host-mode` -> `nginx-host-mode-module`,
`users-ext` -> `nginx-users-ext-module`, `dns-controller` ->
`nginx-dns-controller-module`, `nodes` -> `nginx-nodes-module`. The
installer in
`api/plugins/bundled_controller.go` resolves the artifact by that name, and the
build script enumerates every `cmd/plugins/*` directory, so a new controller
artifact only needs its directory and installer.

## Manifest

```json
{
  "name": "nginx-example",
  "version": "1.0.0",
  "api_version": "action.v1",
  "goos": "linux",
  "goarch": "amd64",
  "entry": "example",
  "sha256": "<hex sha256 of the artifact>",
  "runtime": "worker",
  "permissions": ["action", "http"],
  "features": ["example"],
  "dependencies": [],
  "routes": [{ "method": "GET", "path": "example/status" }],
  "menu": [{ "path": "/status", "title": "Example", "icon": "AppstoreOutlined" }],
  "legacy_routes": [{ "prefix": "/api/example" }],
  "env": { "EXAMPLE_MODE": "safe" }
}
```

| Field | Meaning |
| --- | --- |
| `runtime` | `""`/`action` one shot, `worker` JSON lines, `collect` one-shot snapshot, `duplex` stdio transport, `daemon` resident service over a unix socket |
| `permissions` | `action`, `http`, `secrets`, `websocket`, `collect`, `database`, `ui`, `*` |
| `features` | Feature flags the frontend gates pages on |
| `routes` | Routes under `/api/module-api/<name>/...` |
| `menu` | Sidebar entries; the page is served by the module's `http` action |
| `settings` | Editable values the core persists and exports to the module |
| `legacy_routes` | Existing `/api/...` prefixes the module takes over |
| `migrations` | SQL executed when a plugin is installed on a full core |
| `provides` | Capability names this module exposes to other modules; a store collection uses `store:<owner>/<name>` |
| `capabilities` | Capability names this module needs at run time; a store collection uses `store:<owner>/<name>` |
| `capability_scopes` | Where each capability must be provided: `local` on this core, `node` on the selected node; an absent entry allows either |
| `pages` | Frontend route prefixes this module owns; the navigation endpoint reports them with an enabled flag |
| `env` | Extra environment for the module process |

The core refuses an artifact whose SHA-256 does not match the manifest. It
also rejects an invalid contract (unknown permission, bad route method,
mistyped setting and so on), and reinstalls a module whose declared contract
changed even when the version did not.

A `store:<owner>/<name>` entry is a storage grant, not a free-form capability.
The host accepts it in `provides` (the module owns the collection) and in
`capabilities` (the module consumes the collection), validates the owner and
name against the manifest-name rules, and rejects the manifest unless it also
declares the `database` permission. The error names the collection, for example
`store collection "notify/notifications" requires the database permission`.

## Built-in modules

A module that must exist before any artifact can be resolved, or that needs the
core store directly, is compiled into the core instead of shipped as an
executable. It is registered with the same host, so the registry, navigation,
permissions, settings and dependency rules apply unchanged.

```go
type Builtin interface {
    Manifest() agentapi.ModuleManifest
}

type BuiltinRouter interface {
    Builtin
    // Mount attaches HTTP routes to the Public, Local or Proxy group.
    Mount(points MountPoints)
}

type BuiltinActioner interface {
    Builtin
    Handle(ctx context.Context, action string, params map[string]any) ([]byte, error)
}

type BuiltinLifecycle interface {
    Builtin
    // Start and Stop are idempotent and own a background service.
    Start(ctx context.Context) error
    Stop(ctx context.Context) error
}
```

Rules:

- Set `builtin: true` in the manifest. Only a builtin may set
  `mandatory: true`, and the host refuses to uninstall or disable it.
- A builtin that declares `features` must also declare the `ui` permission,
  so the frontend keeps gating its page on this core even when a remote node is
  selected.
- A builtin has no `entry` or `sha256`; the host validates the rest of the
  manifest (name, version, permissions, routes, dependencies, settings) with
  the same rules as an artifact.
- Mount public routes (sign-in, callbacks) on `points.Public`, controller-local
  routes on `points.Local`, capability pages on `points.Proxy`, duplex or
  server-push endpoints on `points.WebSocket`, and first-run routes on
  `points.Setup`. The host gates every group on the module's installed and
  enabled state. A nil group stays nil, so a module can tell which levels the
  caller exposes.
- Uninstalling an optional builtin marks it uninstalled and stops its routes;
  installing it again turns it back on. The code stays in the binary.
- A builtin that owns a background service implements `BuiltinLifecycle`. The
  host starts it when the module is installed and enabled, stops it when the
  module is disabled or uninstalled and starts it again on re-enable. Boot-time
  work outside the host (a kernel job or a cron job) reads
  `coremodules.BuiltinEnabled` so a module disabled in the previous run does
  not start before the host exists.
- Add the module to `internal/builtinmodules`. A headless core does not link
  that package, so its binary stays small.

## Pages

A builtin that renders a page declares the route prefixes it owns:

```json
"pages": ["/certificates"]
```

`GET /api/modules/navigation` returns each page with its module and an
`enabled` flag, built from the controller's local modules. The frontend gates a
route on the longest matching prefix, so a sub-page can belong to a different
module than its parent (`/preference` belongs to `settings`,
`/preference/nginx-host-setup` to `host-mode`). A page owned by a disabled or
uninstalled module is not reachable, and the SPA keeps no feature-to-route map
of its own. Each page also carries `missing_capabilities`, the declared
capabilities with no local or selected-node provider; the SPA reports them in an
advisory banner and keeps the page usable.

Features remain capability signals a page may consult; page visibility comes
from `pages`.

## Storage access

A module never receives a database handle or SQL. A module that declares the
`database` permission and one or more `store:<owner>/<name>` entries in
`capabilities` (a consumer) or `provides` (a provider) receives a scoped storage
gateway in its environment. The manifest validator rejects a store grant
without the `database` permission, so a module cannot silently lose its store
when it is installed:

| Variable | Meaning |
| --- | --- |
| `NGINX_UI_STORAGE_ENDPOINT` | Loopback or Unix-socket endpoint of the storage gateway |
| `NGINX_UI_STORAGE_TOKEN` | Short-lived access token scoped to the module, collections, node and secret access |
| `NGINX_UI_STORAGE_REFRESH_TOKEN` | Longer-lived token used by `modulekit.Storage` to renew the access token on a 401 |
| `NGINX_UI_STORAGE_COLLECTIONS` | Comma-separated granted collections |

`modulekit.StorageFromEnv()` returns a `storageapi.Store` over that gateway and
refreshes the access token once if it expires; `modulekit.StorageCollections()`
lists the grants. A module that provides a
collection declares `provides: store:<owner>/<name>`; the full core or the
headless agent registers a file provider for it, rooted at the module data
directory, when the module is installed and enabled. Collections are opaque typed
documents with optimistic versions, cursor pagination, atomic batches and secret
redaction. The contract, providers and migration plan are documented in
[Module Storage Contract](./module-storage-contract.md) and the provider
migration checklist in
[Moving a Store Behind the Storage Contract](./module-store-adoption.md).

## Dependencies and capabilities

`dependencies` is the list of modules that must be installed and enabled. The
host enforces it:

- Installing or enabling a module fails while a hard dependency is missing.
- Disabling or uninstalling a module fails while an enabled module depends on
  it; the error lists the dependents. Passing `cascade=true` to
  `DELETE /api/modules/<name>` removes the dependents deepest first. A
  mandatory dependent still blocks the cascade.
- A mandatory module cannot be uninstalled or disabled at all.

Capability dependencies, where a display or management module only needs a
reachable provider, are not hard dependencies. Declare what a module exposes in
`provides` and what it needs in `capabilities`; the host resolves a capability
to an enabled and healthy local provider:

```go
providers := host.Providers("files")       // enabled and healthy providers
ok := host.CapabilityAvailable("settings") // at least one provider
```

By default a capability may be satisfied by a local or selected-node provider.
A module narrows that with `capability_scopes`, for example
`{"files": "node", "settings": "local"}` on `nginx-management`: file access is
resolved on the selected node while the settings center stays on this core. The
navigation resolver checks only the allowed side and reports a missing
capability in the page banner.

Resolution order is local provider, then a reachable remote provider, then
disabled. The dispatcher resolves the capabilities of the selected node with
`nodemodule.Capabilities`, and `GET /api/modules/capabilities` exposes the
result to the module manager. A controller preferring a remote provider for one
of its own local features is still pending; a module that reads through the
local files interface falls back to direct I/O when the provider is missing.

## Runtime protocols

### One shot

The core writes one JSON request to stdin and reads one JSON response from
stdout:

```json
{ "action": "example.run", "params": { "key": "value" } }
```

### Worker

Same envelope, one JSON document per line, for as long as the process lives.
The core keeps a small pool per module and restarts it after a failure. Prefer
this for anything called more than once a minute.

### Collect

The core writes a `collectorapi.CollectRequest` and reads a raw JSON snapshot.
Collectors that set `runtime: worker` receive `{"action":"collect", ...}` and
answer `{"ok":true,"snapshot":{...}}`.

### Duplex

The core pipes stdin and stdout of the process to its transport. The terminal
modules use this for a PTY: JSON lines in, raw terminal bytes out. A duplex
module that is started through the WebSocket gateway (`runtime: duplex` plus
the `websocket` permission) has stdout relayed byte for byte, because PTY
output is not line-framed; every other WebSocket artifact keeps the JSON-lines
transport.

### Daemon

`runtime: daemon` starts one supervised process when the module is installed and
enabled, and keeps it running until the module is disabled or uninstalled, or
the host closes. A module that owns background work (a log indexer, a task
scheduler, a connection pool) uses this runtime instead of the request-scoped
protocols. The core exports the usual module environment, including the
storage-gateway grants and settings, plus:

| Variable | Meaning |
| --- | --- |
| `NGINX_UI_MODULE_DAEMON` | Always `1`; marks the process as the supervised daemon |
| `NGINX_UI_MODULE_SOCKET` | Absolute path of the unix socket the daemon must serve |

The daemon must listen on `NGINX_UI_MODULE_SOCKET` and serve HTTP over the unix
socket; it must not write protocol frames to stdout, which the core discards.
The socket path is keyed by module name, version and supervisor PID, so a
graceful restart handover can stop the old daemon without unlinking the socket
the new core just bound.
`log-store` is the reference daemon artifact: it serves the log-management HTTP
API and owns the incremental indexing scheduler, while the core keeps the page,
the public geo boundary route and the log streaming WebSocket.
The core waits for the socket and the live process, bounded by `ExecTimeout`, so
a daemon that never binds fails the install or enable. Stderr is teed to the
core stderr and kept in a bounded buffer for failure messages.

One action is one HTTP request:

```text
POST /action
Content-Type: application/json

{"action":"index.search","params":{"query":"..."}}
```

The response body is returned verbatim by `RunAction`; an HTTP error status
becomes a Go error that carries the body. `InvokeHTTP` sends `action: "http"`
with `method`, `path`, `query` and `body` params, exactly like the one-shot
runtimes. Health is `healthy` while the process is alive and its socket exists,
and `daemon-stopped` when it is gone.

A crashed daemon is not restarted automatically in this runtime revision. Health
turns false, and the next enable or reinstall starts a fresh process (the same
is true after `Host.Close`). `RunActionStream` answers a
clear "not supported" error for a daemon, because the plain HTTP action response
is one complete body; streaming needs a framed socket endpoint first. Disable,
uninstall and `Host.Close` send `SIGTERM`, wait a bounded time, fall back to
`SIGKILL`, reap the process and remove the socket. The socket path is keyed by
module name and version under the module data root, so a version change gets a
new path and a stale path left by a crash is removed before start.

### WebSocket

An artifact module with the `websocket` permission is started once per upgrade.
Because a module may serve several endpoints (`metrics-display` serves
`/api/analytic`, `/api/analytic/intro` and `/api/analytic/nodes`; `ai` serves
`/api/code_completion`), the core exports the original request to the process:

| Variable | Meaning |
| --- | --- |
| `NGINX_UI_PLUGIN` | Manifest name of the module |
| `NGINX_UI_PLUGIN_PATH` | Original request path, for example `/api/analytic/nodes` |
| `NGINX_UI_PLUGIN_QUERY` | Raw query string without `?`, for example `node_id=7&limit=5` |
| `NGINX_UI_PLUGIN_READ_ONLY_TOKEN` | `1` when the caller used a read-only service token; unset otherwise |
| `NGINX_UI_PLUGIN_USER_ID` | Authenticated user id of the caller, when the handshake carried a user |

The gateway also exports the module's manifest `env`, so a WebSocket artifact
sees the same settings an HTTP action receives; the terminal uses it to start
the configured shell. The gateway keeps the WebSocket alive for the module: it
pings the peer every 30 seconds, requires a pong or data message within 60
seconds and bounds every frame write by 10 seconds. A module process is started
once per upgrade and is killed when the connection ends.

A feature flag that would refuse the handshake cannot be checked through the
gateway: the core upgrades the connection before it starts the process, so a
module that is disabled at run time answers by closing the upgraded connection
instead of returning an HTTP error. The difference is limited to that case; a
module that is not installed or not enabled is rejected before the upgrade,
because the route dispatch finds no claiming module.

## HTTP responses

An action with the `http` permission may return either a plain body (JSON and
bytes are detected) or a typed envelope:

```json
{ "status": 200, "content_type": "text/html", "body": "<h1>hi</h1>" }
```

The `http` action params carry `read_only_token` (boolean) alongside `method`,
`path`, `query` and `body`. It is true when the caller authenticated with a
service token that lacks write scope; the module must then keep hiding stored
secrets exactly as the in-core handler did. An artifact cannot read the core's
Gin context, so this flag is the only service-token signal it receives.

### Streaming HTTP

A route that streams (server-sent events) is dispatched through
`modules.DispatchLegacyStream`, which runs the artifact as a one-shot child
bound to the request context: when the client disconnects the context is
cancelled and the process is killed, which cancels the upstream provider call.
The action is `http_stream` and the params are the same as `http`.

The artifact answers with one typed start line on stdout:

```json
{ "stream": true, "status": 200, "content_type": "text/event-stream",
  "headers": { "Cache-Control": "no-cache" } }
```

The start line is followed by the raw body bytes until EOF. The core writes the
status and headers, flushes every chunk it reads, and never buffers the body.
Any start line without `"stream": true` is a complete buffered answer and is
written like the `http` envelope, so a validation error can still answer with a
status and a JSON body. A module must flush each chunk to stdout explicitly;
the pipe has no line buffering.

## Environment

| Variable | Meaning |
| --- | --- |
| `NGINX_UI_MODULE_NAME` | Manifest name |
| `NGINX_UI_MODULE_VERSION` | Installed version |
| `NGINX_UI_MODULE_DATA_DIR` | Private data directory (see below) |
| `NGINX_UI_MODULE_WORKER` | `1` when the process runs as a worker |
| `NGINX_UI_STORAGE_ENDPOINT`, `NGINX_UI_STORAGE_TOKEN`, `NGINX_UI_STORAGE_REFRESH_TOKEN`, `NGINX_UI_STORAGE_COLLECTIONS` | Storage gateway grant (see [Module Storage Contract](./module-storage-contract.md)) |
| `NGINX_CONF_PATH`, `NGINX_CONFIG_DIR`, `NGINX_SBIN_PATH` | nginx installation |
| `NGINX_ACCESS_LOG_PATH`, `NGINX_ERROR_LOG_PATH`, `NGINX_LOG_DIRS` | logs |

The process also inherits the core's own environment. Treat any inherited value
as available to the module; do not rely on it for isolation.

### Artifacts that link core settings

An artifact that runs code which reads the core `settings` package cannot resolve
those values on its own. The installer exports the core configuration path as a
manifest `Env` entry, for example `NGINX_UI_CONFIG_PATH: <settings.ConfPath>`
(the `selfcheck` controller artifact uses this for `internal/self_check`). The
artifact should call `settings.Init(path)` once at startup, only when the path
names a readable file, and fall back to the zero-value settings when it does
not: a missing configuration must degrade the feature, not kill the process.
Because the module process starts in the artifact directory, the installer
should export an absolute path.

## Settings

A module can declare values the operator edits from the module manager:

```json
"settings": [
  { "key": "resolver", "title": "DNS resolver", "type": "string",
    "description": "Empty uses the system resolver." },
  { "key": "retries", "title": "Retries", "type": "int", "default": "3" },
  { "key": "mode", "title": "Mode", "type": "select", "default": "fast",
    "options": ["fast", "safe"] }
]
```

The core validates the type and stores the values in the host state, then
exports each as `NGINX_UI_SETTING_<KEY>` (upper case, non-alphanumerics become
`_`). `internal/modulekit` leaves reading them to the module:

```go
resolver := os.Getenv("NGINX_UI_SETTING_RESOLVER")
```

Changing a value restarts the module's workers so the next action sees the new
environment. The same form works on a headless node: the core forwards the
read and the write to the node that hosts the module.

## Storage

A module may only write inside `NGINX_UI_MODULE_DATA_DIR`. The directory
survives upgrades and is removed when the module is uninstalled.

```go
import "github.com/0xJacky/Nginx-UI/internal/modulekit"

var state State
found, err := modulekit.LoadJSON("state", &state)
if !found {
    state = defaultState()
}
err = modulekit.SaveJSON("state", state)
```

The core database is not exposed. A module that needs relational storage
should keep that data in its own data directory.

## Permissions

| Permission | Grants |
| --- | --- |
| `action` | The core may invoke actions |
| `http` | The core may serve HTTP through the module |
| `websocket` | The core may connect a duplex WebSocket |
| `secrets` | Actions may carry credentials (audited) |
| `collect` | The core may ask for a collector snapshot |

A module without a permission list keeps legacy access. Declare the narrowest
list that works; an unknown permission is rejected when the module is
installed. The other manifest fields are validated too: route methods, menu
titles, dependency names and setting types must be well formed.

An action named `http` is covered by the `http` permission; every other action
requires `action`. A sensitive action additionally requires `secrets`, and the
core audits it. The same rule is enforced on a full core and on a node.

## Signing and installation

A controller signs the manifest with the node credential; the node verifies it
before installing. Bundled modules on a full core are installed from the
artifact directory without a signature because the distribution is trusted.
Third-party module artifacts are installed from Module Management or through
`POST /api/modules/install`, and may be signed with
`NGINX_UI_PLUGIN_PUBLIC_KEY`. `POST /api/plugins/install` remains a
compatibility alias for the local module host.

## Minimal worker

```go
package main

import (
    "bufio"
    "encoding/json"
    "os"
)

type request struct {
    Action string         `json:"action"`
    Params map[string]any `json:"params"`
}

func main() {
    scanner := bufio.NewScanner(os.Stdin)
    worker := os.Getenv("NGINX_UI_MODULE_WORKER") == "1"
    for scanner.Scan() {
        var req request
        if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
            break
        }
        json.NewEncoder(os.Stdout).Encode(map[string]any{"ok": true, "action": req.Action})
        if !worker {
            return
        }
    }
}
```

## Testing a module

```bash
GOOS=linux GOARCH=amd64 bash .github/scripts/build-modules.sh
NGINX_UI_MODULES_DIR=$PWD/dist/modules ./nginx-ui
```

The module manager lists bundled modules even before they are installed and
offers Install and Uninstall actions. Disabling keeps the artifact so the module
can be re-enabled; uninstalling removes it together with the module data
directory. Both behave the same on a full and a headless node. Feature flags, menus and pages appear as soon as the
module is enabled.
