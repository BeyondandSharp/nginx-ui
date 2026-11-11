# Remaining Node-Owned Reader Migration

> Status: in progress. This page tracks the work left after the nginx-management
> and certificate HTTP cutovers: the auxiliary certificate routes and the core
> readers that still read controller tables (ingress apply, clustersync,
> sitecheck/site-navigation and certificate usage). The nginx-management
> controller artifact is retired and `nginx-management-node` owns the HTTP
> surface; the `cert-store` artifact is auxiliary-only. It complements the
> [Per-Node Database and Node-Owned Module Migration Plan](./node-db-migration-plan.md)
> and the [Certificate Store and Renewal Node Migration](./cert-store-node-migration.md).

## Ownership rule

The node database is the only persistent owner of the node-owned records:
sites, streams, access lists, upstreams, site-check configuration and health
state, certificates, files and sealed material. The controller keeps
configuration (namespaces, nodes, ACME accounts, DNS credentials, policy),
aggregation and audit. A controller reader that needs node records asks the
node module; when the module is unavailable the reader fails with a clear
error, never with a controller-table fallback.

## Track A - certificate HTTP surface

The certificate record and file API moved from the `cert-store` controller
artifact to `cert-store-node`. The artifact now serves only the auxiliary
recommendation, discover and parse-archive routes; no certificate record or
file route remains on it:

1. **Read adapter** - done: `internal/modules/certstore/nodeapi` maps the node
   record view (`certs.list/get`, integer `legacy_id`, payload fields) to the
   controller HTTP shape; download moved too (`certs.export` plus
   `nodehttp.ServeDownload`).
2. **Read switch** - done: `GET /api/certs` and `GET /api/certs/:id` are served
   by `internal/modules/certstore/nodehttp` from the selected node's
   certificate module (local and runtime), with a strict 409 when it is
   unavailable. The local node keeps the previous response shape by running
   `certstore.Transformer` (files, certificate info, deployment status and
   `used_by` from the controller usage index); a runtime node returns the
   record fields only because its files are not on the controller. Pagination
   total is best-effort until the module exposes a filtered count.
3. **File and write switch** - done: download, delete, add, modify, import,
   self-signed, sync and the renewal node-only pass run on the node. The
   cert-store artifact now serves only the auxiliary discover, parse-archive
   and recommendation handlers; it registers no certificate record or file
   route. Material stays in the node database; file reads are node actions.
4. **Bulk material migration** - `POST /api/cert_material/migrate` (admin,
   secure session, `dry_run` supported) walks every certificate to its owning
   node, seeds the resource and verifies the fingerprint; the lazy renewal path
   covers certificates renewed before the bulk run. The controller keeps its
   copy until the write/file route switch, then the copy is removed and the
   table becomes read-only.

## Track B - nginx-management artifact retirement

Done: the controller artifact is retired (its catalog entry, installer and
`cmd/plugins/nginx-management` are gone) and `nginx-management-node` owns the
record and file surface for runtime nodes and the local full core. The router
dispatches the claimed prefixes to the node module, and a missing module answers
409 instead of falling back to the controller tables. The remaining surface is:

1. **Site snapshot read** - `site.snapshot` action on the node module plus a
   controller client (`internal/modules/nginxmanagement/nodesnapshot`) so
   readers no longer query the controller site tables.
2. **Site navigation and health state** - the health-alert state, site configs
   and the site list live in the node database (`sitecheck.state_*`,
   `sitecheck.config_*`, `siteinventory`); the site-check service no longer reads
   the controller site index or writes the controller tables, and the local
   navigation view uses the node-owned set. A runtime navigation read calls
   `navigation.list` on the node module (inventory + URL probes) and needs no
   controller site ids; the navigation websocket polls the same node action for
   a runtime view (initial snapshot, interval updates, refresh).
3. **Ingress writes** - done for the record: ingress apply writes node-owned
   site rows through the `nginx-management-node` `sites.upsert` / `sites.delete_by_path`
   / `sites.get_by_path` actions on the local node, and no controller
   `model.Site` write remains in the apply path. Files are still rendered on the
   controller host, which is the local node; moving the render into a node file
   action is a later optimisation. The ingress policy and queue stay
   controller-owned.
4. **Imports and inventory** - site, snippet, stream and access-list imports
   are node-served: the handlers read the source inventory/file from the selected
   runtime node and write through the local node module (`sites.import`,
   `snippets.import`, `streams.import`, `access_lists.import`), with no
   controller file or row write. The local site inventory uses
   `sites.inventory` and the local node inventory uses `inventory.list`
   (sites/streams/snippets/access lists/certificates under the node nginx
   configuration); runtime requests keep the agent inventory. The runtime route
   allowance includes `/api/site_inventory`, `/api/site_import` and
   `/api/node_inventory`.

## Track C - core readers

| Reader | Current source | Target |
| --- | --- | --- |
| clustersync site/stream enumeration | `query.Site`/`query.Stream` | done: one node `site.snapshot` serves both collectors; namespace policy stays controller config |
| certificate usage / replica references | controller sites and streams | done: local node snapshot + `certs.get_by_path`, plus enabled runtime nodes scanned through `nginx-management-node` snapshots and agent file reads (30s cache); namespace sync ids still come from the controller namespace table |
| sitecheck service | controller site/config tables and files | done for the local node: health-alert state, configs and the site list come from node actions/inventory (site files read on the local node); the in-memory service still runs on the controller. Runtime navigation is node-owned too: `navigation.list` reads the node inventory and probes each URL, and the handler maps the result |
| site-navigation route | in-memory sitecheck service | local view no longer reads controller site ids (sitecheck service + node configs/state); runtime view still filters by controller-targeted ids until the runtime read moves to the node module |
| ingress apply | controller site rows, controller files | done: site rows via node `sites.*` actions; files still rendered on the controller host (the local node) |

## Contracts

- `site.snapshot` (node action): stable JSON snapshot of node-owned sites,
  streams, access lists, upstreams and site-check state; no file contents.
- `certs.list/get` (node action): node certificate records with `legacy_id`;
  the controller adapter maps them to the HTTP shape; never returns material.
- Write actions for ingress and imports: node-owned record plus file write in
  one idempotent action, with the controller policy and audit kept outside.

## Sequence

1. `site.snapshot` + controller client; migrate clustersync (done: the action,
   `internal/modules/nginxmanagement/nodesnapshot`, and the clustersync reader
   are on the branch; the certificate read adapter groundwork
   `internal/modules/certstore/nodeapi` landed with it). The clustersync test
   seam projects controller rows onto the snapshot only in tests; production
   reads the node module and fails strictly when it is unavailable.
2. Certificate read adapter + read switch; bulk material migration.
3. Ingress writes (done), imports/inventory, artifact retirement (done).
4. Sitecheck service and site-navigation; certificate usage reader.
5. Controller table read-only transition and cleanup.

## Test strategy

- Each slice: unit tests with a fake module runner (no live agent), existing
  package tests kept green, full CI suite before publishing.
- Integration: local Docker controller and the paired remote node
  `192.168.2.30`; verify the reader works with the controller table empty and
  the node snapshot populated, and that a missing module fails clearly.
- Regression: the controller certificate table and site tables must not be
  written by the migrated readers.
