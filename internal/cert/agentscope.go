package cert

import (
	"slices"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
)

// Certificate lists of a standalone agent node are scoped to the certificates
// the controller manages for that node. The controller is the only certificate
// authority: an agent has no certificate database and no ACME client, so the
// list it serves is the controller's, optionally narrowed to one node.
//
// The scope is opt-in on purpose. The certificate page of a standalone agent
// asks for it with ?scope=node, while every other caller (the certificate
// picker of the site editor, the recommendation endpoint, the import wizard)
// keeps receiving the full list, so the controller default is unchanged.

// CertIDsForNode returns the certificates this controller manages for nodeID.
//
// A certificate belongs to a node when at least one of the following holds:
//
//  1. the controller issued it for that node and keeps renewing it
//     (cert.DelegatedNodeID);
//  2. the node is one of the explicit sync targets of the certificate
//     (cert.SyncNodeIds);
//  3. a site or stream of the controller loads the certificate and is synced
//     to the node, directly or through its namespace.
//
// The certificate table is small (this project keeps one or two certificates
// per installation), so the relation is evaluated in Go instead of a JSON
// query, which avoids the different JSON syntaxes of SQLite, MySQL and
// PostgreSQL.
func CertIDsForNode(nodeID uint64) (map[uint64]bool, error) {
	ids := make(map[uint64]bool)
	if nodeID == 0 {
		return ids, nil
	}

	models, err := query.Cert.Find()
	if err != nil {
		return nil, err
	}
	for _, certModel := range models {
		if SyncedToNode(certModel, nodeID) {
			ids[certModel.ID] = true
		}
	}
	return ids, nil
}

// SyncedToNode reports whether the certificate belongs to nodeID under the
// same three rules CertIDsForNode applies. It is used where a single record is
// examined, such as deleting the files of a certificate on one node.
func SyncedToNode(certModel *model.Cert, nodeID uint64) bool {
	if certModel == nil || nodeID == 0 {
		return false
	}
	if certModel.DelegatedNodeID == nodeID {
		return true
	}
	if slices.Contains(certModel.SyncNodeIds, nodeID) {
		return true
	}
	return slices.Contains(referencingNodeIDs(certModel), nodeID)
}
