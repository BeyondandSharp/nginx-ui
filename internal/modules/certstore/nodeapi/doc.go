// Package nodeapi is the controller-side adapter for the certificate records
// owned by the cert-store-node module.
//
// The node database is the only persistent owner of certificate records, so a
// controller reader or writer asks the node module instead of the certificate
// table. List, Get, Create and Update activate the module, seed the node
// database when it is still empty, run certs.list, certs.get, certs.create or
// certs.update through the module runner and map the node record view to the
// controller HTTP shape the certificate UI consumes. A missing module or a
// failed seed is a hard error: this package has deliberately no controller-table
// fallback.
//
// # Contract
//
//   - List maps one page of certs.list to ListResult. The transitional integer
//     identity is payload.legacy_id; it is exposed as both legacy_id and id so
//     the current HTTP surface keeps addressing records by integer id
//     (decision D2B). The external identity uid is preserved, and node_key
//     records the node the record was read from.
//   - ListAutoCert scans the module-side auto_cert filter page by page and maps
//     every auto-cert record of the node, dropping a record whose auto_cert
//     state is not enabled should the module ignore the filter. It has the same
//     activation and seed sequence as List and returns an empty, never nil,
//     slice.
//   - Get resolves one record by its transitional legacy id through certs.get,
//     rejects a zero id and reports a missing record as ErrNotFound.
//   - Export resolves one record by its transitional legacy id through
//     certs.export and returns the PEM certificate and private key read from the
//     files recorded on the node. It has the same activation and seed sequence
//     as Get, rejects a zero id and reports a missing record as ErrNotFound. The
//     PEMs are the recorded file contents; the sealed material is never read.
//   - Delete removes one record by its transitional legacy id through
//     certs.delete and returns the deleted uid together with the files and the
//     self-signed directory the node removed. It has the same activation and
//     seed sequence as Get, rejects a zero id and reports a missing record as
//     ErrNotFound. The controller passes the allowed roots, so file removal
//     stays bounded to the controller-computed nginx directories; an empty root
//     list deletes the record only.
//   - Create builds one certs.create record from CertificateWrite and returns
//     the created node record. The node allocates the uid and the transitional
//     legacy id, and the caller passes the allowed roots that bound an optional
//     PEM pair write. The record is built from the request alone: no controller
//     certificate row is read or written.
//   - Update applies one CertificateWrite to the record of a transitional
//     legacy id through certs.update and maps the result back. A missing record
//     is reported as ErrNotFound, and an optional PEM pair replaces the recorded
//     files under the caller's allowed roots.
//   - A CertificateWrite may carry SelfSignedConfig. When it is set, the
//     adapter writes payload.self_signed_config so the IP SANs and validity
//     period of a self-signed record survive the update; an ordinary ACME write
//     leaves it unset and therefore keeps the stored value. The node view maps
//     the payload key back into the response for the edit form.
//   - No mapped field is certificate material. certs.list and certs.get carry
//     record metadata only, and this package never decodes a material field;
//     the payload is read only for the known non-secret metadata keys. The
//     create/update request carries an optional PEM pair only so the node can
//     write it, and the returned certificate never echoes it.
//
// # Renewal
//
// ListAutoCert reads every auto-cert record of a node through the module-side
// certs.list auto_cert filter, page by page. The certificate renewal cron uses
// it for the node-only renewal pass: records without a controller certificate
// row are planned and renewed through the node module by package noderenewal,
// while records that a controller row covers stay with the controller ARI and
// remaining-validity loop. The node-side decision is threshold-based and has no
// ARI schedule. This package never writes a controller row to bridge that gap.
//
// # Pagination total
//
// certs.list returns only the requested page. Its count field is the page
// length, not a filter-aware total, and the only count action (certs.status)
// counts every record on the node without honouring list filters, so it is not
// a substitute. List therefore uses a total when the module returns one, and
// otherwise reports the number of rows known through the requested page
// (offset + page length): exact when the page is partial, a lower bound when
// the page is full. A future module change that adds a filter-aware total to
// certs.list is used without an adapter change.
//
// # Domain filter
//
// The node list action has no domain filter (its filters are name_like,
// filename, status, auto_cert and issue_node_id). To keep page offsets and the
// total consistent for a domain search, List scans the node list pages up to
// maxDomainScanPages and matches the mapped domains case-insensitively. That
// reads the node records instead of filtering them; a domain filter at scale
// needs a module-side filter. A scan that exceeds the bound fails with
// ErrDomainScanLimit instead of returning a truncated total.
package nodeapi
