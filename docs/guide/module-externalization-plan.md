# Module Externalization Plan

Status after the first pilots:

- `license` is a controller-side artifact.
- `geoip` is a controller-side artifact for both HTTP and WebSocket.
- The legacy WebSocket dispatcher exists.
- Controller storage grants exist.
- Remove keeps configuration; `purge` removes module data.

The remaining optional controller modules are moved out of the compiled core in
the order below. Each module is independent; a failed pilot does not block the
next one, but a module is only removed from `builtinmodules` after its artifact
passes the full acceptance list.

## Common pattern

Every migrated module uses the same steps.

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
- Plugin Host lists the module as external and enabled;
- artifact build and install are covered by a test or CI step.

## Phase 1: notify

Why first: it is the smallest remaining module with a complete storage contract
already bootstrapped by `notifystore.Bootstrap`.

Artifact surface:

- `GET /api/notifications`
- `GET /api/notifications/:id`
- `DELETE /api/notifications/:id`
- `DELETE /api/notifications`
- `GET /api/external_notifies`
- `GET /api/external_notifies/:id`
- `POST /api/external_notifies`
- `PUT /api/external_notifies/:id`
- `DELETE /api/external_notifies/:id`

Manifest:

```json
{
  "permissions": ["http", "database", "secrets"],
  "legacy_routes": [
    { "prefix": "/api/notifications" },
    { "prefix": "/api/external_notifies" }
  ],
  "capabilities": [
    "store:notify/notifications",
    "store:notify/channels"
  ]
}
```

Core work:

- keep `notifystore.Bootstrap` in `InitAfterDatabase`;
- keep notification delivery services in the core;
- move only the read/write API and channel CRUD;
- preserve interactive-user and secure-session middleware on mutations.

Acceptance:

- notification list/get/delete shapes match the current cosy response;
- channel create/update/delete writes through the storage gateway;
- secrets are readable only with the `secrets` permission;
- provider and channel versioning is exercised;
- notification delivery still works with the module removed (delivery is core).

## Phase 2: metrics-display

Why second: the API is HTTP plus WebSocket, and the WS gateway now exists.

Artifact surface:

- `/api/analytic/*` routes owned by the dashboard;
- dashboard analytics WebSocket;
- optional dashboard page assets.

Manifest:

```json
{
  "permissions": ["http", "websocket", "database"],
  "legacy_routes": [{ "prefix": "/api/analytic" }],
  "capabilities": ["store:metrics/<collection>"]
}
```

Core work:

- keep collector and analytics storage in the core;
- expose analytics collections through storage grants;
- keep the `metrics` capability scoped to the node;
- preserve the feature flag that hides the dashboard when no provider exists.

Acceptance:

- dashboard HTTP and WS payloads unchanged;
- dashboard is unavailable when collector is not installed;
- module removal hides the page without breaking other analytics consumers.

## Phase 3: audit

Why third: recording starts before the module host and cannot move into a
request-triggered artifact.

Artifact surface:

- `/api/audit/*` read endpoints.

Core work:

- keep request recording, the audit file and rotation in the core;
- expose the audit store through a read-only collection or a dedicated bridge;
- move only the audit query API;
- preserve module-action audit entries.

Acceptance:

- requests are still recorded when the module is removed;
- audit reads require the same authentication;
- rotation and file retention are unchanged;
- the artifact cannot write audit records.

## Phase 4: ai

Why last: it depends on LLM sessions, MCP endpoints, service tokens, database
state and streaming.

Artifact surface:

- `/api/llm*`;
- `/api/llm_sessions*`;
- `/api/code_completion`;
- MCP and service-token routes where they belong to the AI capability.

Core work:

- keep authentication, service-token verification and MCP transport in the core;
- expose AI session/configuration collections with least privilege;
- keep streaming responses and cancellation semantics;
- migrate route ownership only after the HTTP and stream tests exist.

Acceptance:

- LLM completion and streaming work;
- MCP authentication and token scopes are unchanged;
- service-token revocation still applies;
- removing AI does not affect unrelated authentication.

## Shared infrastructure follow-ups

- CI builds every artifact under `cmd/plugins/` and includes it in the image.
- Tests build the artifact once per package and install it into the plugin host.
- Add a test helper for "install artifact, run router matrix, remove artifact".
- Add a manifest check: data consumers must declare `database` and `store:`
  collections; otherwise registration fails with a clear error.
- Add a UI indicator when a migrated page is unavailable because its artifact is
  not installed.
- Document the exact artifact path layout for offline installs.

## Rollback

- Re-enable the builtin by reverting its removal commit; no artifact is needed.
- Remove the migrated routes from `router/routers.go` together with the builtin.
- Keep the module's configuration and data; only artifact removal is destructive
  when `purge` is requested.
