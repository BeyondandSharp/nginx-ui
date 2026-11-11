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
// The controller row itself is never removed: it remains for ARI and scheduler
// orchestration. On request (Options.RemoveControllerMaterial) the run also
// clears the encrypted material column of the row once the owning node reports
// the verified material, so the node holds the only copy. A certificate whose
// owner cannot be addressed or does not report material keeps its controller
// copy and is reported as failed or skipped. The certificate files on the
// controller host are never removed by this package.
//
// In a dry run the removal is a prediction only: the run reports the controller
// copies it would clear as would_remove and never writes. Material the dry run
// would have to copy first cannot be verified, so it is not predicted for
// removal.
package certmigrate
