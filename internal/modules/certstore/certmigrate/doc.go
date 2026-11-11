// Package certmigrate completes the D3 certificate material migration for every
// controller certificate, not only for the ones that renew.
//
// The controller still holds the only copy of certificates issued before the
// node database existed. A migration walks the controller records in id order,
// resolves the owning node of each record, ensures the node record metadata and
// then copies the controller material to that owner through the transitional
// sealing key. A dry run only probes the owner record, so an operator can
// review the work before anything is written.
//
// The controller row is never modified: the node receives a copy until the
// certificate HTTP surface moves to the node.
package certmigrate
