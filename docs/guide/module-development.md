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
layout.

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
| `runtime` | `""` one shot, `worker` JSON lines, `collect`, `duplex` |
| `permissions` | `action`, `http`, `secrets`, `websocket`, `collect`, `database`, `ui`, `*` |
| `features` | Feature flags the frontend gates pages on |
| `routes` | Routes under `/api/module-api/<name>/...` |
| `menu` | Sidebar entries; the page is served by the module's `http` action |
| `settings` | Editable values the core persists and exports to the module |
| `legacy_routes` | Existing `/api/...` prefixes the module takes over |
| `migrations` | SQL executed when a plugin is installed on a full core |
| `provides` | Capability names this module exposes to other modules |
| `capabilities` | Capability names this module needs at run time |
| `capability_scopes` | Where each capability must be provided: `local` on this core, `node` on the selected node; an absent entry allows either |
| `pages` | Frontend route prefixes this module owns; the navigation endpoint reports them with an enabled flag |
| `env` | Extra environment for the module process |

The core refuses an artifact whose SHA-256 does not match the manifest. It
also rejects an invalid contract (unknown permission, bad route method,
mistyped setting and so on), and reinstalls a module whose declared contract
changed even when the version did not.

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
gateway in its environment:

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
module uses this for a PTY: JSON lines in, raw terminal bytes out.

## HTTP responses

An action with the `http` permission may return either a plain body (JSON and
bytes are detected) or a typed envelope:

```json
{ "status": 200, "content_type": "text/html", "body": "<h1>hi</h1>" }
```

## Environment

| Variable | Meaning |
| --- | --- |
| `NGINX_UI_MODULE_NAME` | Manifest name |
| `NGINX_UI_MODULE_VERSION` | Installed version |
| `NGINX_UI_MODULE_DATA_DIR` | Private data directory (see below) |
| `NGINX_UI_MODULE_WORKER` | `1` when the process runs as a worker |
| `NGINX_CONF_PATH`, `NGINX_CONFIG_DIR`, `NGINX_SBIN_PATH` | nginx installation |
| `NGINX_ACCESS_LOG_PATH`, `NGINX_ERROR_LOG_PATH`, `NGINX_LOG_DIRS` | logs |

The process also inherits the core's own environment. Treat any inherited value
as available to the module; do not rely on it for isolation.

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
Third-party plugins are installed through `POST /api/plugins/install` and may be
signed with `NGINX_UI_PLUGIN_PUBLIC_KEY`.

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
