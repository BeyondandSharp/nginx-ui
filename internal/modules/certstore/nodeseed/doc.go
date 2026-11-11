// Package nodeseed builds the controller-side certificate slice that belongs on
// one node and seeds the certificate node database through the
// cert-store-node module.
//
// The controller never opens a node database. Build only reads its own
// certificate rows; the runner sends the result as the certs.seed action to the
// node module, and the node module's certs.status counts are the idempotency
// marker, so seeding a node twice is safe and the controller never writes a row
// to record progress. The renewal dispatcher probes certs.get for one record
// before a renewal and seeds exactly that record when it is missing.
//
// # Ownership
//
// A certificate belongs to the node recorded in issue_node_id, or to the local
// full core (node key 0) when no issue node is set. sync_node_ids are
// deployment targets, not owners: the seeder never copies a record to a node
// that merely receives the files. Certificate material is excluded by default;
// the metadata query does not even select the encrypted resource column. An
// explicit material request is honored only for the owning local node, so a
// private key never travels to a runtime node. A caller that lifts that rule
// (AllowNonLocalMaterial) is an audited migration or a test, not production
// code; the node-side seed helper refuses material for every non-local node
// key.
//
// # Material sealing
//
// The controller derives a per-node sealing key from the controller crypto
// secret (see SealerKey) and passes it as the optional sealer_key action
// parameter whenever material is written to or read from the local node
// database. The key is deterministic, so a seed written now can be read by a
// later renewal, and nothing is persisted on either side. A runtime node keeps
// its own node database key; no controller-derived key is sent to it.
//
// # Action payload
//
// Every seed record carries the deterministic external uid, the transitional
// legacy_id (the controller integer id) in its payload, and the ACME resource
// identifiers (cert URL, stable URL, domain) when the resource column was
// loaded. File entries record the certificate and private-key paths with their
// SHA-256 and size when the controller can read them.
//
// This package does not wire the controller certificate HTTP routes. It is the
// building block the renewal dispatcher (internal/modules/certstore/noderenewal)
// and the later record surface use.
package nodeseed
