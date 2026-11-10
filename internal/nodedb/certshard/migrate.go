package certshard

import "github.com/0xJacky/Nginx-UI/internal/nodedb"

// Module is the migration namespace owned by this shard. It is registered in
// the node database ledger as "cert-store".
const Module = "cert-store"

// SchemaVersion is the highest migration version shipped by this package.
const SchemaVersion int64 = 2

// createCertificates declares the certificate record table. The integer "id"
// is a node-local row identity; "uid" is the external identity. The payload
// column holds the non-secret certificate fields without a dedicated column,
// and sealed_material holds the Sealer envelope of the certificate resource.
const createCertificates = `CREATE TABLE certificates (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	uid TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL DEFAULT '',
	filename TEXT NOT NULL DEFAULT '',
	ssl_certificate_path TEXT NOT NULL DEFAULT '',
	ssl_certificate_key_path TEXT NOT NULL DEFAULT '',
	fingerprint TEXT NOT NULL DEFAULT '',
	domains TEXT NOT NULL DEFAULT '[]',
	auto_cert INTEGER NOT NULL DEFAULT 0,
	challenge_method TEXT NOT NULL DEFAULT '',
	profile TEXT NOT NULL DEFAULT '',
	key_type TEXT NOT NULL DEFAULT '',
	issue_node_id INTEGER NOT NULL DEFAULT 0,
	sync_node_ids TEXT NOT NULL DEFAULT '[]',
	status TEXT NOT NULL DEFAULT '',
	last_error TEXT NOT NULL DEFAULT '',
	last_attempt_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	version INTEGER NOT NULL DEFAULT 1,
	payload TEXT NOT NULL DEFAULT '{}',
	sealed_material TEXT NOT NULL DEFAULT ''
)`

// createCertificatesIndexes keeps the filters List and Count support indexed.
const createCertificatesIndexes = `CREATE INDEX idx_certificates_name ON certificates (name, uid)`

const createCertificatesStatusIndex = `CREATE INDEX idx_certificates_status ON certificates (status)`

const createCertificatesFilenameIndex = `CREATE INDEX idx_certificates_filename ON certificates (filename)`

const createCertificatesIssueNodeIndex = `CREATE INDEX idx_certificates_issue_node_id ON certificates (issue_node_id)`

const createCertificatesFingerprintIndex = `CREATE INDEX idx_certificates_fingerprint ON certificates (fingerprint)`

// createCertFiles declares the certificate file metadata table. The foreign key
// cascades from the certificate uid so deleting a record removes its file rows.
// The material itself stays in the file referenced by path; this table stores
// metadata only.
const createCertFiles = `CREATE TABLE cert_files (
	cert_uid TEXT NOT NULL REFERENCES certificates(uid) ON DELETE CASCADE,
	kind TEXT NOT NULL,
	path TEXT NOT NULL,
	sha256 TEXT NOT NULL DEFAULT '',
	size INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (cert_uid, kind, path)
)`

// Migrations is the ordered, additive migration set of the cert-store shard.
// The node bootstrap registers it and then runs nodedb.DB.Migrate.
var Migrations = []nodedb.Migration{
	{
		Module:  Module,
		Version: 1,
		Name:    "create_certificates",
		SQL: []string{
			createCertificates,
			createCertificatesIndexes,
			createCertificatesStatusIndex,
			createCertificatesFilenameIndex,
			createCertificatesIssueNodeIndex,
			createCertificatesFingerprintIndex,
		},
	},
	{
		Module:  Module,
		Version: 2,
		Name:    "create_cert_files",
		SQL:     []string{createCertFiles},
	},
}

// Register registers the shard migrations on an open node database. It does not
// apply them; the node bootstrap calls Migrate afterwards. Registering the same
// versions twice returns nodedb.ErrMigrationOrder.
func Register(db *nodedb.DB) error {
	return nodedb.RegisterMigrations(db, Migrations...)
}
