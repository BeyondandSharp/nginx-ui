// Package nodeseed builds the controller-side certificate slice that belongs on
// one node and seeds the certificate node database through the
// cert-store-node module.
//
// The controller never opens a node database. Build only reads its own
// certificate rows; the runner sends the result as the certs.seed action to the
// node module, and the node module's certs.status counts are the idempotency
// marker, so seeding a node twice is safe and the controller never writes a row
// to record progress.
//
// A certificate is included when it was issued on the node (issue_node_id) or
// was copied to it (sync_node_ids). The local full core owns every record.
// Certificate material is excluded by default: the metadata query does not even
// select the encrypted resource column. A caller that explicitly asks for
// material reads the row through the model json[aes] serializer, which decrypts
// it, and forwards it so the node can seal it with its own node-database key.
// The package never logs material.
//
// This package does not wire the controller certificate HTTP routes or the
// renewal cron. It is the building block those adapters use next.
package nodeseed
