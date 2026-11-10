package archive

import (
	"fmt"

	"github.com/google/uuid"
)

// UIDNamespace is the fixed RFC 4122 namespace used to derive the external uid
// of every exported record. It must never change: changing it would change the
// uid of every migrated record and break the idempotency of the import.
//
// The constant is a normal RFC 4122 UUID and is part of the node-db-export/v1
// compatibility contract, like the format id itself.
var UIDNamespace = uuid.MustParse("8b9c0d1e-2f3a-4b5c-9d6e-7f8091a2b3c4")

// Record kinds used by DeriveUID. The stable key of a record is "<kind>:<id>".
const (
	// UIDKindSite is the kind of a site record; its key is "site:<id>".
	UIDKindSite = "site"
	// UIDKindStream is the kind of a stream record; its key is "stream:<id>".
	UIDKindStream = "stream"
	// UIDKindAccessList is the kind of an access list record; its key is
	// "access_list:<id>".
	UIDKindAccessList = "access_list"
	// UIDKindUpstreamConfig is the kind of an upstream config record; its key
	// is "upstream_config:<id>".
	UIDKindUpstreamConfig = "upstream_config"
	// UIDKindCertificate is the kind of a certificate record; its key is
	// "cert:<id>".
	UIDKindCertificate = "cert"
	// UIDKindNamespace is the kind of a controller namespace; its key is
	// "namespace:<id>".
	UIDKindNamespace = "namespace"
)

// DeriveUID returns the deterministic external identity of one controller
// record: the RFC 4122 name-based UUID version 5 (SHA-1) of UIDNamespace over
// the stable key "<kind>:<legacyID>". The uid is therefore stable across
// processes, machines and repeated exports of the same controller rows, which
// is what makes the import idempotent and keeps a replica's uid identical on
// every node.
func DeriveUID(kind string, legacyID uint64) string {
	return uuid.NewSHA1(UIDNamespace, []byte(fmt.Sprintf("%s:%d", kind, legacyID))).String()
}

// DeriveNamespaceUID returns the deterministic namespace_uid of one controller
// namespace ("namespace:<id>"). Namespaces stay on the controller; only this
// external key travels with the records that reference the namespace.
func DeriveNamespaceUID(legacyID uint64) string {
	return DeriveUID(UIDKindNamespace, legacyID)
}
