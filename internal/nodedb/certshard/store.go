package certshard

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// selectCertColumns lists the certificate columns in scan order. It is shared
// by the read helpers and the insert so the two cannot drift apart.
const selectCertColumns = `uid, name, filename, ssl_certificate_path, ssl_certificate_key_path,
	fingerprint, domains, auto_cert, challenge_method, profile, key_type,
	issue_node_id, sync_node_ids, status, last_error, last_attempt_at,
	created_at, updated_at, version, payload, sealed_material`

const insertCertificate = `INSERT INTO certificates (` + selectCertColumns + `)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

const updateCertificate = `UPDATE certificates SET
	name = ?, filename = ?, ssl_certificate_path = ?, ssl_certificate_key_path = ?,
	fingerprint = ?, domains = ?, auto_cert = ?, challenge_method = ?, profile = ?,
	key_type = ?, issue_node_id = ?, sync_node_ids = ?, status = ?, last_error = ?,
	last_attempt_at = ?, updated_at = ?, version = version + 1, payload = ?,
	sealed_material = ?
	WHERE uid = ? AND version = ?`

const selectCertFiles = `SELECT cert_uid, kind, path, sha256, size, updated_at
	FROM cert_files`

// dbHandle is the shared surface of a database pool and a transaction.
type dbHandle interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// scanner is implemented by both *sql.Row and *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

// loadedCert is a certificate row together with its sealed material envelope.
// The envelope is kept unexported so a normal read never exposes it.
type loadedCert struct {
	cert   Cert
	sealed string
}

// Store reads and writes the certificate tables of a node shard. It is safe for
// concurrent use because every write runs in its own node database transaction.
type Store struct {
	db  *nodedb.DB
	now func() time.Time
}

// New returns a store over an open node database. The caller registers and
// applies Migrations before using the store; New does not run migrations.
func New(db *nodedb.DB) (*Store, error) {
	if db == nil {
		return nil, errors.New("certshard: database is required")
	}
	return &Store{db: db, now: time.Now}, nil
}

// DB returns the node database the store reads and writes.
func (s *Store) DB() *nodedb.DB {
	return s.db
}

// timestamp returns the current UTC time in RFC 3339 form.
func (s *Store) timestamp() string {
	return s.now().UTC().Format(time.RFC3339)
}

// Create inserts a certificate record. An empty uid is generated as an RFC 4122
// version 4 UUID; a caller may supply one so a replica keeps the source uid. The
// version starts at one and CreatedAt/UpdatedAt are set to the current time.
func (s *Store) Create(ctx context.Context, cert Cert) (Cert, error) {
	return s.create(ctx, cert, nil)
}

// create implements Create and the provider create path with optional sealed
// material written in the same transaction.
func (s *Store) create(ctx context.Context, cert Cert, material *Material) (Cert, error) {
	if strings.TrimSpace(cert.UID) == "" {
		uid, err := NewUID()
		if err != nil {
			return Cert{}, err
		}
		cert.UID = uid
	}
	prepared, err := s.prepare(cert)
	if err != nil {
		return Cert{}, err
	}
	var out Cert
	err = s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		written, err := s.insertTx(ctx, tx, prepared, material)
		if err != nil {
			return err
		}
		out = written.cert
		return nil
	})
	if err != nil {
		return Cert{}, err
	}
	return out, nil
}

// Get returns one certificate record and its file metadata. It never returns
// certificate material. It returns ErrNotFound when the uid is unknown.
func (s *Store) Get(ctx context.Context, uid string) (Cert, error) {
	normalized, err := NormalizeUID(uid)
	if err != nil {
		return Cert{}, err
	}
	loaded, err := loadCert(ctx, s.db.SQL(), normalized)
	if err != nil {
		return Cert{}, err
	}
	return loaded.cert, nil
}

// List returns one page of certificate records ordered by uid or name. It never
// returns certificate material.
func (s *Store) List(ctx context.Context, options ListOptions) ([]Cert, error) {
	orderBy, desc, limit, offset := options.normalized()
	rows, err := s.listRows(ctx, s.db.SQL(), options.Filters, orderBy, desc, limit, offset, "")
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return []Cert{}, nil
	}
	files, err := loadFiles(ctx, s.db.SQL(), uidsOf(rows))
	if err != nil {
		return nil, err
	}
	out := make([]Cert, 0, len(rows))
	for _, row := range rows {
		row.cert.Files = files[row.cert.UID]
		out = append(out, row.cert)
	}
	return out, nil
}

// Count returns the number of records matching the filters.
func (s *Store) Count(ctx context.Context, filters Filters) (int64, error) {
	where, args := filters.clause()
	query := "SELECT count(*) FROM certificates"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	var count int64
	if err := s.db.SQL().QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("certshard: count certificate records: %w", err)
	}
	return count, nil
}

// Update writes an existing certificate record. Cert.Version is the expected
// stored version; a different stored version returns ErrVersionConflict. A
// successful update increments the stored version. A nil Files field leaves the
// stored file set untouched and a non-nil field replaces it.
func (s *Store) Update(ctx context.Context, cert Cert) (Cert, error) {
	return s.update(ctx, cert, nil)
}

// update implements Update and the provider update path with optional sealed
// material written in the same transaction.
func (s *Store) update(ctx context.Context, cert Cert, material *Material) (Cert, error) {
	prepared, err := s.prepare(cert)
	if err != nil {
		return Cert{}, err
	}
	if prepared.Version == 0 {
		return Cert{}, fmt.Errorf("%w: update requires the current version", ErrVersionConflict)
	}
	var out Cert
	err = s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		written, err := s.updateTx(ctx, tx, prepared, prepared.Version, material)
		if err != nil {
			return err
		}
		out = written.cert
		return nil
	})
	if err != nil {
		return Cert{}, err
	}
	return out, nil
}

// Delete removes one certificate record and, through the cascading foreign key,
// its certificate file rows. A non-nil ifVersion is the expected stored version;
// a different stored version returns ErrVersionConflict.
func (s *Store) Delete(ctx context.Context, uid string, ifVersion *uint64) error {
	normalized, err := NormalizeUID(uid)
	if err != nil {
		return err
	}
	return s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if ifVersion != nil {
			current, err := loadCert(ctx, tx, normalized)
			if err != nil {
				return err
			}
			if current.cert.Version != *ifVersion {
				return fmt.Errorf("%w: stored version %d, expected %d", ErrVersionConflict, current.cert.Version, *ifVersion)
			}
		}
		result, err := tx.ExecContext(ctx, "DELETE FROM certificates WHERE uid = ?", normalized)
		if err != nil {
			return fmt.Errorf("certshard: delete certificate: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("certshard: delete certificate: %w", err)
		}
		if affected == 0 {
			return fmt.Errorf("%w: %s", ErrNotFound, normalized)
		}
		return nil
	})
}

// SetMaterial seals the certificate material and stores the envelope. It
// returns ErrNoSealer when the node database has no Sealer. The stored version
// is incremented so readers observe the material change.
func (s *Store) SetMaterial(ctx context.Context, uid string, material Material) error {
	normalized, err := NormalizeUID(uid)
	if err != nil {
		return err
	}
	sealed, err := s.seal(material)
	if err != nil {
		return err
	}
	return s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx,
			"UPDATE certificates SET sealed_material = ?, updated_at = ?, version = version + 1 WHERE uid = ?",
			sealed, s.timestamp(), normalized)
		if err != nil {
			return fmt.Errorf("certshard: store certificate material: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("certshard: store certificate material: %w", err)
		}
		if affected == 0 {
			return fmt.Errorf("%w: %s", ErrNotFound, normalized)
		}
		return nil
	})
}

// GetMaterial opens and returns the sealed certificate material. It returns
// ErrNoSealer when the node database has no Sealer and ErrNotFound for an
// unknown uid. A record without material returns an empty Material.
func (s *Store) GetMaterial(ctx context.Context, uid string) (Material, error) {
	normalized, err := NormalizeUID(uid)
	if err != nil {
		return Material{}, err
	}
	if s.db.Sealer() == nil {
		return Material{}, ErrNoSealer
	}
	sealed, err := s.sealedMaterial(ctx, normalized)
	if err != nil {
		return Material{}, err
	}
	if sealed == "" {
		return Material{}, nil
	}
	return s.openMaterial(sealed)
}

// Import inserts or updates records idempotently by uid inside one transaction.
// An unchanged record keeps its version and is reported as skipped; a changed
// record is rewritten with a new version. An imported record without material
// leaves the stored sealed material untouched.
func (s *Store) Import(ctx context.Context, records []ImportCert) (ImportReport, error) {
	report := ImportReport{}
	if len(records) == 0 {
		return report, nil
	}
	err := s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for _, record := range records {
			outcome, err := s.importOne(ctx, tx, record)
			if err != nil {
				return err
			}
			switch outcome {
			case importCreated:
				report.Created++
			case importUpdated:
				report.Updated++
			default:
				report.Skipped++
			}
		}
		return nil
	})
	if err != nil {
		return ImportReport{}, err
	}
	return report, nil
}

// importOutcome is the result of importing one record.
type importOutcome int

const (
	importSkipped importOutcome = iota
	importCreated
	importUpdated
)

// importOne imports one record inside an existing transaction.
func (s *Store) importOne(ctx context.Context, tx *sql.Tx, record ImportCert) (importOutcome, error) {
	cert := record.Cert
	if strings.TrimSpace(cert.UID) == "" {
		uid, err := NewUID()
		if err != nil {
			return importSkipped, err
		}
		cert.UID = uid
	}
	prepared, err := s.prepare(cert)
	if err != nil {
		return importSkipped, err
	}
	current, err := loadCert(ctx, tx, prepared.UID)
	if errors.Is(err, ErrNotFound) {
		if _, err := s.insertTx(ctx, tx, prepared, record.Material); err != nil {
			return importSkipped, err
		}
		return importCreated, nil
	}
	if err != nil {
		return importSkipped, err
	}
	same := certEqual(current.cert, prepared)
	if same && prepared.Files != nil {
		same = filesEqual(current.cert.Files, prepared.Files)
	}
	if same && record.Material != nil {
		same, err = s.materialEqual(current, record.Material)
		if err != nil {
			return importSkipped, err
		}
	}
	if same {
		return importSkipped, nil
	}
	if _, err := s.updateTx(ctx, tx, prepared, current.cert.Version, record.Material); err != nil {
		return importSkipped, err
	}
	return importUpdated, nil
}

// insertTx inserts one prepared record in tx.
func (s *Store) insertTx(ctx context.Context, tx *sql.Tx, cert Cert, material *Material) (loadedCert, error) {
	now := s.now().UTC()
	cert.CreatedAt = now
	cert.UpdatedAt = now
	cert.Version = 1
	sealed := ""
	if material != nil {
		var err error
		sealed, err = s.seal(*material)
		if err != nil {
			return loadedCert{}, err
		}
	}
	values, err := encodeRowValues(cert, sealed)
	if err != nil {
		return loadedCert{}, err
	}
	if _, err := tx.ExecContext(ctx, insertCertificate, values.insertArgs(cert.UID)...); err != nil {
		if isUniqueViolation(err) {
			return loadedCert{}, fmt.Errorf("%w: %s", ErrAlreadyExists, cert.UID)
		}
		return loadedCert{}, fmt.Errorf("certshard: insert certificate: %w", err)
	}
	if cert.Files != nil {
		if err := s.replaceFilesTx(ctx, tx, cert.UID, cert.Files); err != nil {
			return loadedCert{}, err
		}
	}
	return loadCert(ctx, tx, cert.UID)
}

// updateTx updates one prepared record with an optimistic version guard in tx.
func (s *Store) updateTx(ctx context.Context, tx *sql.Tx, cert Cert, expected uint64, material *Material) (loadedCert, error) {
	current, err := loadCert(ctx, tx, cert.UID)
	if err != nil {
		return loadedCert{}, err
	}
	if current.cert.Version != expected {
		return loadedCert{}, fmt.Errorf("%w: stored version %d, expected %d", ErrVersionConflict, current.cert.Version, expected)
	}
	cert.CreatedAt = current.cert.CreatedAt
	cert.UpdatedAt = s.now().UTC()
	cert.Version = current.cert.Version
	sealed := current.sealed
	if material != nil {
		sealed, err = s.seal(*material)
		if err != nil {
			return loadedCert{}, err
		}
	}
	values, err := encodeRowValues(cert, sealed)
	if err != nil {
		return loadedCert{}, err
	}
	args := append(values.updateArgs(), cert.UID, expected)
	result, err := tx.ExecContext(ctx, updateCertificate, args...)
	if err != nil {
		return loadedCert{}, fmt.Errorf("certshard: update certificate: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return loadedCert{}, fmt.Errorf("certshard: update certificate: %w", err)
	}
	if affected == 0 {
		return loadedCert{}, fmt.Errorf("%w: stored version changed", ErrVersionConflict)
	}
	// Only rewrite the file rows when their content changed, so a metadata
	// update preserves the recorded file timestamps.
	if cert.Files != nil && !filesEqual(current.cert.Files, cert.Files) {
		if err := s.replaceFilesTx(ctx, tx, cert.UID, cert.Files); err != nil {
			return loadedCert{}, err
		}
	}
	return loadCert(ctx, tx, cert.UID)
}

// certValues holds the encoded non-identity column values of one record. The
// insert and update statements consume them through insertArgs and updateArgs,
// so the column list and the bound arguments cannot drift apart.
type certValues struct {
	name            string
	filename        string
	sslCertPath     string
	sslCertKeyPath  string
	fingerprint     string
	domains         string
	autoCert        int
	challengeMethod string
	profile         string
	keyType         string
	issueNodeID     int64
	syncNodeIDs     string
	status          string
	lastError       string
	lastAttemptAt   string
	createdAt       string
	updatedAt       string
	version         uint64
	payload         string
	sealed          string
}

// insertArgs returns the arguments of insertCertificate in column order.
func (v certValues) insertArgs(uid string) []any {
	return []any{
		uid, v.name, v.filename, v.sslCertPath, v.sslCertKeyPath, v.fingerprint,
		v.domains, v.autoCert, v.challengeMethod, v.profile, v.keyType,
		v.issueNodeID, v.syncNodeIDs, v.status, v.lastError, v.lastAttemptAt,
		v.createdAt, v.updatedAt, v.version, v.payload, v.sealed,
	}
}

// updateArgs returns the arguments of updateCertificate without the WHERE
// values. The update statement never rewrites created_at.
func (v certValues) updateArgs() []any {
	return []any{
		v.name, v.filename, v.sslCertPath, v.sslCertKeyPath, v.fingerprint,
		v.domains, v.autoCert, v.challengeMethod, v.profile, v.keyType,
		v.issueNodeID, v.syncNodeIDs, v.status, v.lastError, v.lastAttemptAt,
		v.updatedAt, v.payload, v.sealed,
	}
}

// encodeRowValues renders the non-identity column values of a record.
func encodeRowValues(cert Cert, sealed string) (certValues, error) {
	domains, err := json.Marshal(nonNilStrings(cert.Domains))
	if err != nil {
		return certValues{}, fmt.Errorf("certshard: encode certificate domains: %w", err)
	}
	syncNodeIDs, err := json.Marshal(nonNilUint64s(cert.SyncNodeIDs))
	if err != nil {
		return certValues{}, fmt.Errorf("certshard: encode certificate sync node ids: %w", err)
	}
	payload, err := json.Marshal(payloadOrEmpty(cert.Payload))
	if err != nil {
		return certValues{}, fmt.Errorf("certshard: encode certificate payload: %w", err)
	}
	lastAttemptAt := ""
	if cert.LastAttemptAt != nil {
		lastAttemptAt = cert.LastAttemptAt.UTC().Format(time.RFC3339)
	}
	return certValues{
		name:            cert.Name,
		filename:        cert.Filename,
		sslCertPath:     cert.SSLCertificatePath,
		sslCertKeyPath:  cert.SSLCertificateKeyPath,
		fingerprint:     cert.Fingerprint,
		domains:         string(domains),
		autoCert:        cert.AutoCert,
		challengeMethod: cert.ChallengeMethod,
		profile:         cert.Profile,
		keyType:         cert.KeyType,
		issueNodeID:     int64(cert.IssueNodeID),
		syncNodeIDs:     string(syncNodeIDs),
		status:          cert.Status,
		lastError:       cert.LastError,
		lastAttemptAt:   lastAttemptAt,
		createdAt:       cert.CreatedAt.UTC().Format(time.RFC3339),
		updatedAt:       cert.UpdatedAt.UTC().Format(time.RFC3339),
		version:         cert.Version,
		payload:         string(payload),
		sealed:          sealed,
	}, nil
}

// replaceFilesTx replaces the complete file set of one certificate.
func (s *Store) replaceFilesTx(ctx context.Context, tx *sql.Tx, uid string, files []CertFile) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM cert_files WHERE cert_uid = ?", uid); err != nil {
		return fmt.Errorf("certshard: reset certificate files: %w", err)
	}
	now := s.timestamp()
	for _, file := range files {
		updatedAt := now
		if file.UpdatedAt != nil {
			updatedAt = file.UpdatedAt.UTC().Format(time.RFC3339)
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO cert_files (cert_uid, kind, path, sha256, size, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
			uid, file.Kind, file.Path, file.SHA256, file.Size, updatedAt); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: duplicate certificate file %s/%s", ErrInvalidRecord, file.Kind, file.Path)
			}
			return fmt.Errorf("certshard: insert certificate file: %w", err)
		}
	}
	return nil
}

// prepare normalizes the identity and validates the fields that the tables
// constrain. It never touches material.
func (s *Store) prepare(cert Cert) (Cert, error) {
	uid, err := NormalizeUID(cert.UID)
	if err != nil {
		return Cert{}, err
	}
	cert.UID = uid
	if err := validatePayload(cert.Payload); err != nil {
		return Cert{}, err
	}
	seenFiles := make(map[string]struct{}, len(cert.Files))
	for index := range cert.Files {
		file := &cert.Files[index]
		if !validFileKind(file.Kind) {
			return Cert{}, fmt.Errorf("%w: unknown certificate file kind %q", ErrInvalidRecord, file.Kind)
		}
		if strings.TrimSpace(file.Path) == "" {
			return Cert{}, fmt.Errorf("%w: certificate file path is required", ErrInvalidRecord)
		}
		file.CertUID = uid
		key := file.Kind + "|" + file.Path
		if _, duplicate := seenFiles[key]; duplicate {
			return Cert{}, fmt.Errorf("%w: duplicate certificate file %s/%s", ErrInvalidRecord, file.Kind, file.Path)
		}
		seenFiles[key] = struct{}{}
	}
	return cert, nil
}

// seal wraps a Material in the node database Sealer envelope.
func (s *Store) seal(material Material) (string, error) {
	sealer := s.db.Sealer()
	if sealer == nil {
		return "", ErrNoSealer
	}
	raw, err := json.Marshal(material)
	if err != nil {
		return "", fmt.Errorf("certshard: encode certificate material: %w", err)
	}
	sealed, err := sealer.Seal(raw)
	if err != nil {
		return "", fmt.Errorf("certshard: seal certificate material: %w", err)
	}
	return sealed, nil
}

// openMaterial opens a sealed envelope and decodes the material.
func (s *Store) openMaterial(sealed string) (Material, error) {
	sealer := s.db.Sealer()
	if sealer == nil {
		return Material{}, ErrNoSealer
	}
	raw, err := sealer.Open(sealed)
	if err != nil {
		return Material{}, fmt.Errorf("certshard: open certificate material: %w", err)
	}
	var material Material
	if err := json.Unmarshal(raw, &material); err != nil {
		return Material{}, fmt.Errorf("certshard: decode certificate material: %w", err)
	}
	return material, nil
}

// sealedMaterial reads the sealed envelope of one record.
func (s *Store) sealedMaterial(ctx context.Context, uid string) (string, error) {
	var sealed string
	err := s.db.SQL().QueryRowContext(ctx,
		"SELECT sealed_material FROM certificates WHERE uid = ?", uid).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: %s", ErrNotFound, uid)
	}
	if err != nil {
		return "", fmt.Errorf("certshard: read certificate material: %w", err)
	}
	return sealed, nil
}

// materialEqual reports whether the stored material matches the candidate.
func (s *Store) materialEqual(current loadedCert, material *Material) (bool, error) {
	if current.sealed == "" {
		return material.Empty(), nil
	}
	stored, err := s.openMaterial(current.sealed)
	if err != nil {
		return false, err
	}
	return stored.equalMaterial(*material), nil
}

// equalMaterial reports whether two materials carry the same bytes.
func (m Material) equalMaterial(other Material) bool {
	return m.Domain == other.Domain &&
		bytes.Equal(m.PrivateKey, other.PrivateKey) &&
		bytes.Equal(m.Certificate, other.Certificate) &&
		bytes.Equal(m.IssuerCertificate, other.IssuerCertificate) &&
		bytes.Equal(m.CSR, other.CSR)
}

// listRows reads one page of certificate rows. afterUID, when non-empty, keeps
// only uids greater than it and is used by the storage provider cursor.
func (s *Store) listRows(ctx context.Context, handle dbHandle, filters Filters, orderBy string, desc bool, limit, offset int, afterUID string) ([]loadedCert, error) {
	where, args := filters.clause()
	if afterUID != "" {
		where = append(where, "uid > ?")
		args = append(args, afterUID)
	}
	query := "SELECT " + selectCertColumns + " FROM certificates"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY " + orderClause(orderBy, desc) + " LIMIT ? OFFSET ?"
	args = append(args, limit, offset)
	rows, err := handle.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("certshard: list certificate records: %w", err)
	}
	defer rows.Close()
	out := make([]loadedCert, 0, limit)
	for rows.Next() {
		item, err := scanCert(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("certshard: list certificate records: %w", err)
	}
	return out, nil
}

// loadCert reads one record and its file metadata.
func loadCert(ctx context.Context, handle dbHandle, uid string) (loadedCert, error) {
	row := handle.QueryRowContext(ctx, "SELECT "+selectCertColumns+" FROM certificates WHERE uid = ?", uid)
	item, err := scanCert(row)
	if errors.Is(err, sql.ErrNoRows) {
		return loadedCert{}, fmt.Errorf("%w: %s", ErrNotFound, uid)
	}
	if err != nil {
		return loadedCert{}, err
	}
	files, err := loadFiles(ctx, handle, []string{uid})
	if err != nil {
		return loadedCert{}, err
	}
	item.cert.Files = files[uid]
	return item, nil
}

// loadFiles reads the file metadata of several certificates in one query.
func loadFiles(ctx context.Context, handle dbHandle, uids []string) (map[string][]CertFile, error) {
	out := make(map[string][]CertFile, len(uids))
	if len(uids) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(uids)), ",")
	args := make([]any, len(uids))
	for index, uid := range uids {
		args[index] = uid
	}
	rows, err := handle.QueryContext(ctx,
		selectCertFiles+" WHERE cert_uid IN ("+placeholders+") ORDER BY cert_uid ASC, kind ASC, path ASC",
		args...)
	if err != nil {
		return nil, fmt.Errorf("certshard: read certificate files: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			file      CertFile
			updatedAt string
		)
		if err := rows.Scan(&file.CertUID, &file.Kind, &file.Path, &file.SHA256, &file.Size, &updatedAt); err != nil {
			return nil, fmt.Errorf("certshard: read certificate files: %w", err)
		}
		parsed, err := decodeOptionalTime(updatedAt)
		if err != nil {
			return nil, fmt.Errorf("certshard: read certificate file %s: %w", file.Path, err)
		}
		file.UpdatedAt = parsed
		out[file.CertUID] = append(out[file.CertUID], file)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("certshard: read certificate files: %w", err)
	}
	return out, nil
}

// scanCert decodes one certificate row in selectCertColumns order.
func scanCert(row scanner) (loadedCert, error) {
	var (
		item                                         loadedCert
		domains, syncNodeIDs                         string
		lastAttemptAt, createdAt, updatedAt, payload string
		autoCert, issueNodeID, version               int64
	)
	if err := row.Scan(
		&item.cert.UID,
		&item.cert.Name,
		&item.cert.Filename,
		&item.cert.SSLCertificatePath,
		&item.cert.SSLCertificateKeyPath,
		&item.cert.Fingerprint,
		&domains,
		&autoCert,
		&item.cert.ChallengeMethod,
		&item.cert.Profile,
		&item.cert.KeyType,
		&issueNodeID,
		&syncNodeIDs,
		&item.cert.Status,
		&item.cert.LastError,
		&lastAttemptAt,
		&createdAt,
		&updatedAt,
		&version,
		&payload,
		&item.sealed,
	); err != nil {
		return loadedCert{}, err
	}
	item.cert.AutoCert = int(autoCert)
	item.cert.IssueNodeID = uint64(issueNodeID)
	item.cert.Version = uint64(version)
	decodedDomains, err := decodeStringSlice(domains)
	if err != nil {
		return loadedCert{}, fmt.Errorf("certshard: decode certificate %s domains: %w", item.cert.UID, err)
	}
	item.cert.Domains = decodedDomains
	decodedSyncNodeIDs, err := decodeUint64Slice(syncNodeIDs)
	if err != nil {
		return loadedCert{}, fmt.Errorf("certshard: decode certificate %s sync node ids: %w", item.cert.UID, err)
	}
	item.cert.SyncNodeIDs = decodedSyncNodeIDs
	item.cert.LastAttemptAt, err = decodeOptionalTime(lastAttemptAt)
	if err != nil {
		return loadedCert{}, fmt.Errorf("certshard: decode certificate %s last attempt: %w", item.cert.UID, err)
	}
	item.cert.CreatedAt, err = decodeTime(createdAt)
	if err != nil {
		return loadedCert{}, fmt.Errorf("certshard: decode certificate %s created_at: %w", item.cert.UID, err)
	}
	item.cert.UpdatedAt, err = decodeTime(updatedAt)
	if err != nil {
		return loadedCert{}, fmt.Errorf("certshard: decode certificate %s updated_at: %w", item.cert.UID, err)
	}
	decodedPayload, err := decodePayload(payload)
	if err != nil {
		return loadedCert{}, fmt.Errorf("certshard: decode certificate %s payload: %w", item.cert.UID, err)
	}
	item.cert.Payload = decodedPayload
	return item, nil
}

// decodeStringSlice decodes a JSON string array; an empty value is nil.
func decodeStringSlice(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" || raw == "null" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// decodeUint64Slice decodes a JSON number array; an empty value is nil.
func decodeUint64Slice(raw string) ([]uint64, error) {
	if strings.TrimSpace(raw) == "" || raw == "null" {
		return nil, nil
	}
	var out []uint64
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// decodePayload decodes the non-secret payload object; an empty or "{}" value is
// nil.
func decodePayload(raw string) (Payload, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return nil, nil
	}
	var out Payload
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// decodeTime parses a stored RFC 3339 timestamp.
func decodeTime(raw string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, err
	}
	return parsed, nil
}

// decodeOptionalTime parses a stored timestamp; an empty value is nil.
func decodeOptionalTime(raw string) (*time.Time, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parsed, err := decodeTime(raw)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}

// clause renders the SQL predicate of the filters and its arguments.
func (f Filters) clause() ([]string, []any) {
	where := make([]string, 0, 5)
	args := make([]any, 0, 5)
	if f.NameLike != "" {
		where = append(where, "name LIKE ? ESCAPE '!'")
		args = append(args, "%"+escapeLike(f.NameLike)+"%")
	}
	if f.Filename != "" {
		where = append(where, "filename = ?")
		args = append(args, f.Filename)
	}
	if f.Status != "" {
		where = append(where, "status = ?")
		args = append(args, f.Status)
	}
	if f.AutoCert != nil {
		where = append(where, "auto_cert = ?")
		args = append(args, *f.AutoCert)
	}
	if f.IssueNodeID != nil {
		where = append(where, "issue_node_id = ?")
		args = append(args, int64(*f.IssueNodeID))
	}
	return where, args
}

// escapeLike escapes the LIKE wildcards in a literal filter. The escape
// character declared by the query is "!".
func escapeLike(value string) string {
	replacer := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	return replacer.Replace(value)
}

// orderClause renders the stable ORDER BY of a list.
func orderClause(orderBy string, desc bool) string {
	if orderBy == OrderByName {
		if desc {
			return "name DESC, uid DESC"
		}
		return "name ASC, uid ASC"
	}
	if desc {
		return "uid DESC"
	}
	return "uid ASC"
}

// normalized applies the list defaults and clamps the page size.
func (o ListOptions) normalized() (orderBy string, desc bool, limit, offset int) {
	orderBy = o.OrderBy
	if orderBy != OrderByName {
		orderBy = OrderByUID
	}
	limit = storageapi.NormalizeLimit(o.Limit)
	offset = o.Offset
	if offset < 0 {
		offset = 0
	}
	return orderBy, o.Desc, limit, offset
}

// uidsOf returns the uid of every row.
func uidsOf(rows []loadedCert) []string {
	out := make([]string, len(rows))
	for index, row := range rows {
		out[index] = row.cert.UID
	}
	return out
}

// certEqual compares the stored metadata of two records. Timestamps, version,
// files and material are compared separately.
func certEqual(left, right Cert) bool {
	return left.UID == right.UID &&
		left.Name == right.Name &&
		left.Filename == right.Filename &&
		left.SSLCertificatePath == right.SSLCertificatePath &&
		left.SSLCertificateKeyPath == right.SSLCertificateKeyPath &&
		left.Fingerprint == right.Fingerprint &&
		slices.Equal(left.Domains, right.Domains) &&
		left.AutoCert == right.AutoCert &&
		left.ChallengeMethod == right.ChallengeMethod &&
		left.Profile == right.Profile &&
		left.KeyType == right.KeyType &&
		left.IssueNodeID == right.IssueNodeID &&
		slices.Equal(left.SyncNodeIDs, right.SyncNodeIDs) &&
		left.Status == right.Status &&
		left.LastError == right.LastError &&
		timePointerEqual(left.LastAttemptAt, right.LastAttemptAt) &&
		payloadEqual(left.Payload, right.Payload)
}

// filesEqual compares two complete file sets.
func filesEqual(left, right []CertFile) bool {
	if len(left) != len(right) {
		return false
	}
	index := func(files []CertFile) map[string]CertFile {
		out := make(map[string]CertFile, len(files))
		for _, file := range files {
			out[file.Kind+"|"+file.Path] = file
		}
		return out
	}
	leftFiles := index(left)
	rightFiles := index(right)
	for key, leftFile := range leftFiles {
		rightFile, ok := rightFiles[key]
		if !ok {
			return false
		}
		if leftFile.SHA256 != rightFile.SHA256 || leftFile.Size != rightFile.Size {
			return false
		}
		// A nil candidate timestamp means "unspecified", so an import without a
		// timestamp does not look different on every run.
		if leftFile.UpdatedAt != nil && rightFile.UpdatedAt != nil &&
			!leftFile.UpdatedAt.Equal(*rightFile.UpdatedAt) {
			return false
		}
	}
	return true
}

// payloadEqual compares two payload objects by their canonical JSON form.
func payloadEqual(left, right Payload) bool {
	leftJSON, err := json.Marshal(payloadOrEmpty(left))
	if err != nil {
		return false
	}
	rightJSON, err := json.Marshal(payloadOrEmpty(right))
	if err != nil {
		return false
	}
	return bytes.Equal(leftJSON, rightJSON)
}

// timePointerEqual compares two optional timestamps.
func timePointerEqual(left, right *time.Time) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return left.Equal(*right)
}

// payloadOrEmpty replaces a nil payload with an empty object.
func payloadOrEmpty(payload Payload) Payload {
	if payload == nil {
		return Payload{}
	}
	return payload
}

// nonNilStrings replaces a nil string slice with an empty one.
func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// nonNilUint64s replaces a nil number slice with an empty one.
func nonNilUint64s(values []uint64) []uint64 {
	if values == nil {
		return []uint64{}
	}
	return values
}

// validatePayload rejects payload keys that would store plaintext material.
func validatePayload(payload Payload) error {
	for key := range payload {
		if isMaterialKey(key) {
			return fmt.Errorf("%w: field %q", ErrMaterialInPayload, key)
		}
	}
	return nil
}

// isMaterialKey reports whether a payload key names certificate material.
func isMaterialKey(key string) bool {
	normalized := strings.ToLower(strings.ReplaceAll(key, "-", "_"))
	switch normalized {
	case "private_key", "certificate", "issuer_certificate", "issuercertificate", "csr", "resource", "sealed_material":
		return true
	default:
		return false
	}
}

// isUniqueViolation reports a SQLite unique constraint failure.
func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(strings.ToUpper(err.Error()), "UNIQUE CONSTRAINT FAILED")
}

// NewUID returns a random RFC 4122 version 4 UUID in lower-case hyphenated form.
func NewUID() (string, error) {
	var buffer [16]byte
	if _, err := rand.Read(buffer[:]); err != nil {
		return "", fmt.Errorf("certshard: generate uid: %w", err)
	}
	buffer[6] = (buffer[6] & 0x0f) | 0x40
	buffer[8] = (buffer[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x",
		buffer[0:4], buffer[4:6], buffer[6:8], buffer[8:10], buffer[10:16]), nil
}

// NormalizeUID validates a uid and returns its lower-case form. The accepted
// form is a hyphenated RFC 4122 UUID with version 4 or 5 and the RFC 4122
// variant, so an external identity never carries a node-local integer. NewUID
// produces version 4; a migration tool may supply a deterministic version 5
// identifier so repeating an import addresses the same record.
func NormalizeUID(uid string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(uid))
	if !isUID(normalized) {
		return "", fmt.Errorf("%w: %q", ErrInvalidUID, uid)
	}
	return normalized, nil
}

// isUID reports whether value is a hyphenated lowercase RFC 4122 UUID with
// version 4 or 5 and the RFC 4122 variant.
func isUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for index := 0; index < len(value); index++ {
		char := value[index]
		switch index {
		case 8, 13, 18, 23:
			if char != '-' {
				return false
			}
		case 14:
			// The version nibble must be 4 (random) or 5 (name based, SHA-1).
			if char != '4' && char != '5' {
				return false
			}
		case 19:
			// The variant nibble must encode the RFC 4122 variant (10xx).
			if char != '8' && char != '9' && char != 'a' && char != 'b' {
				return false
			}
		default:
			if !isHexDigit(char) {
				return false
			}
		}
	}
	return true
}

// isHexDigit reports whether char is a lower-case hexadecimal digit.
func isHexDigit(char byte) bool {
	return (char >= '0' && char <= '9') || (char >= 'a' && char <= 'f')
}
