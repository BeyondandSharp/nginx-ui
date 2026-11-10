package archive

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// archiveFilePerm is the mode of an archive file. An archive that carries
// certificate material is a secret, and even a metadata-only archive names
// every host and certificate path on the node.
const archiveFilePerm = os.FileMode(0o600)

// archiveDirPerm is the mode of a parent directory created for an archive.
const archiveDirPerm = os.FileMode(0o700)

// Seal canonicalizes the timestamps, computes the per-record canonical SHA-256
// of every record and builds the manifest from the node-owned projections.
// Sealing is idempotent, so a caller may seal an archive it built or read back.
func (a *Archive) Seal() error {
	if a == nil {
		return fmt.Errorf("%w: archive is nil", ErrInvalidArchive)
	}
	a.Metadata.CreatedAt = canonicalTime(a.Metadata.CreatedAt)
	if a.Metadata.Options.WithSecrets {
		if a.Metadata.Options.SecretPolicy == "" {
			a.Metadata.Options.SecretPolicy = SecretPolicyMaterialIncluded
		}
		if a.Metadata.Options.SecretPolicy != SecretPolicyMaterialIncluded {
			return fmt.Errorf("%w: material requested but the secret policy is %q", ErrInvalidArchive, a.Metadata.Options.SecretPolicy)
		}
	} else {
		if a.Metadata.Options.SecretPolicy == "" {
			a.Metadata.Options.SecretPolicy = SecretPolicyMetadataOnly
		}
		if a.Metadata.Options.SecretPolicy != SecretPolicyMetadataOnly {
			return fmt.Errorf("%w: metadata-only export with secret policy %q", ErrInvalidArchive, a.Metadata.Options.SecretPolicy)
		}
		if a.hasMaterial() {
			return fmt.Errorf("%w: metadata-only export carries certificate material", ErrInvalidArchive)
		}
	}
	sort.Slice(a.NamespaceUIDs, func(i, j int) bool {
		return a.NamespaceUIDs[i].LegacyID < a.NamespaceUIDs[j].LegacyID
	})
	for index := range a.Sites {
		a.Sites[index].CreatedAt = canonicalTime(a.Sites[index].CreatedAt)
		a.Sites[index].UpdatedAt = canonicalTime(a.Sites[index].UpdatedAt)
		if err := a.Sites[index].seal(); err != nil {
			return err
		}
	}
	for index := range a.Streams {
		a.Streams[index].CreatedAt = canonicalTime(a.Streams[index].CreatedAt)
		a.Streams[index].UpdatedAt = canonicalTime(a.Streams[index].UpdatedAt)
		if err := a.Streams[index].seal(); err != nil {
			return err
		}
	}
	for index := range a.AccessLists {
		a.AccessLists[index].CreatedAt = canonicalTime(a.AccessLists[index].CreatedAt)
		a.AccessLists[index].UpdatedAt = canonicalTime(a.AccessLists[index].UpdatedAt)
		if err := a.AccessLists[index].seal(); err != nil {
			return err
		}
	}
	for index := range a.UpstreamConfigs {
		a.UpstreamConfigs[index].CreatedAt = canonicalTime(a.UpstreamConfigs[index].CreatedAt)
		a.UpstreamConfigs[index].UpdatedAt = canonicalTime(a.UpstreamConfigs[index].UpdatedAt)
		if err := a.UpstreamConfigs[index].seal(); err != nil {
			return err
		}
	}
	for index := range a.Certificates {
		cert := &a.Certificates[index]
		cert.CreatedAt = canonicalTime(cert.CreatedAt)
		cert.UpdatedAt = canonicalTime(cert.UpdatedAt)
		if cert.LastAttemptAt != nil {
			attempt := canonicalTime(*cert.LastAttemptAt)
			cert.LastAttemptAt = &attempt
		}
		if err := cert.seal(); err != nil {
			return err
		}
	}
	tables := make(map[string]TableManifest, len(TableOrder))
	for _, table := range TableOrder {
		hashes, err := a.tableHashes(table)
		if err != nil {
			return err
		}
		tables[table] = TableManifest{Count: len(hashes), Hash: AggregateHash(table, hashes)}
	}
	a.Manifest = Manifest{Tables: tables}
	return nil
}

// Validate checks the archive format, its secret policy, the deterministic
// identity of every record, the per-record content hashes and the manifest. It
// is safe to call on an archive that was read back from disk.
func (a *Archive) Validate() error {
	if a == nil {
		return fmt.Errorf("%w: archive is nil", ErrInvalidArchive)
	}
	if a.Metadata.Format != Format {
		return fmt.Errorf("%w: format %q, want %q", ErrInvalidArchive, a.Metadata.Format, Format)
	}
	if a.Metadata.CreatedAt.IsZero() {
		return fmt.Errorf("%w: created_at is required", ErrInvalidArchive)
	}
	if strings.TrimSpace(a.Metadata.Source.Database) == "" {
		return fmt.Errorf("%w: source database is required", ErrInvalidArchive)
	}
	if strings.TrimSpace(a.Metadata.Source.NodeKey) == "" {
		return fmt.Errorf("%w: source node key is required", ErrInvalidArchive)
	}
	switch a.Metadata.Options.SecretPolicy {
	case SecretPolicyMetadataOnly:
		if a.Metadata.Options.WithSecrets {
			return fmt.Errorf("%w: with_secrets contradicts the metadata-only secret policy", ErrInvalidArchive)
		}
		if a.hasMaterial() {
			return fmt.Errorf("%w: metadata-only archive carries certificate material", ErrInvalidArchive)
		}
	case SecretPolicyMaterialIncluded:
		if !a.Metadata.Options.WithSecrets {
			return fmt.Errorf("%w: material secret policy without with_secrets", ErrInvalidArchive)
		}
	default:
		return fmt.Errorf("%w: unknown secret policy %q", ErrInvalidArchive, a.Metadata.Options.SecretPolicy)
	}
	namespaces := make(map[string]struct{}, len(a.NamespaceUIDs))
	seenNamespaceIDs := make(map[uint64]struct{}, len(a.NamespaceUIDs))
	for _, mapping := range a.NamespaceUIDs {
		if mapping.NamespaceUID != DeriveNamespaceUID(mapping.LegacyID) {
			return fmt.Errorf("%w: namespace %d has a non-deterministic uid", ErrInvalidArchive, mapping.LegacyID)
		}
		if _, duplicate := seenNamespaceIDs[mapping.LegacyID]; duplicate {
			return fmt.Errorf("%w: duplicate namespace mapping %d", ErrInvalidArchive, mapping.LegacyID)
		}
		seenNamespaceIDs[mapping.LegacyID] = struct{}{}
		namespaces[mapping.NamespaceUID] = struct{}{}
	}
	for _, record := range a.Sites {
		if err := validateIdentity(UIDKindSite, record.LegacyID, record.UID, record.SHA256, record.contentHash); err != nil {
			return err
		}
		if record.NamespaceUID != "" {
			if _, ok := namespaces[record.NamespaceUID]; !ok {
				return fmt.Errorf("%w: site %d references unknown namespace uid %q", ErrInvalidArchive, record.LegacyID, record.NamespaceUID)
			}
		}
	}
	for _, record := range a.Streams {
		if err := validateIdentity(UIDKindStream, record.LegacyID, record.UID, record.SHA256, record.contentHash); err != nil {
			return err
		}
		if record.NamespaceUID != "" {
			if _, ok := namespaces[record.NamespaceUID]; !ok {
				return fmt.Errorf("%w: stream %d references unknown namespace uid %q", ErrInvalidArchive, record.LegacyID, record.NamespaceUID)
			}
		}
	}
	for _, record := range a.AccessLists {
		if err := validateIdentity(UIDKindAccessList, record.LegacyID, record.UID, record.SHA256, record.contentHash); err != nil {
			return err
		}
		for index, rule := range record.Rules {
			switch strings.TrimSpace(rule.Type) {
			case "ref":
				if rule.RefLegacyID == 0 || rule.RefUID == "" {
					return fmt.Errorf("%w: access list %d ref rule %d has no reference", ErrInvalidArchive, record.LegacyID, index)
				}
				if rule.RefUID != DeriveUID(UIDKindAccessList, rule.RefLegacyID) {
					return fmt.Errorf("%w: access list %d ref rule %d has a non-deterministic uid", ErrInvalidArchive, record.LegacyID, index)
				}
			case "allow", "deny":
				if rule.RefUID != "" || rule.RefLegacyID != 0 {
					return fmt.Errorf("%w: access list %d rule %d carries a reference on a %q rule", ErrInvalidArchive, record.LegacyID, index, rule.Type)
				}
			default:
				return fmt.Errorf("%w: access list %d rule %d has unknown type %q", ErrInvalidArchive, record.LegacyID, index, rule.Type)
			}
		}
	}
	for _, record := range a.UpstreamConfigs {
		if err := validateIdentity(UIDKindUpstreamConfig, record.LegacyID, record.UID, record.SHA256, record.contentHash); err != nil {
			return err
		}
	}
	for index := range a.Certificates {
		record := a.Certificates[index]
		if err := validateIdentity(UIDKindCertificate, record.LegacyID, record.UID, record.SHA256, record.contentHash); err != nil {
			return err
		}
		if record.Material != nil && record.Material.Empty() {
			return fmt.Errorf("%w: certificate %d carries empty material", ErrInvalidArchive, record.LegacyID)
		}
	}
	if a.Manifest.Tables == nil {
		return fmt.Errorf("%w: manifest tables are missing", ErrInvalidArchive)
	}
	for _, table := range TableOrder {
		entry, ok := a.Manifest.Tables[table]
		if !ok {
			return fmt.Errorf("%w: manifest has no entry for table %s", ErrInvalidArchive, table)
		}
		hashes, err := a.tableHashes(table)
		if err != nil {
			return err
		}
		if entry.Count != len(hashes) {
			return fmt.Errorf("%w: manifest %s count %d, want %d", ErrInvalidArchive, table, entry.Count, len(hashes))
		}
		if entry.Hash != AggregateHash(table, hashes) {
			return fmt.Errorf("%w: manifest %s hash mismatch", ErrInvalidArchive, table)
		}
	}
	for table := range a.Manifest.Tables {
		if !isArchiveTable(table) {
			return fmt.Errorf("%w: manifest has an unknown table %s", ErrInvalidArchive, table)
		}
	}
	return nil
}

// validateIdentity checks the deterministic uid and the canonical content hash
// of one record.
func validateIdentity(kind string, legacyID uint64, uid, digest string, contentHash func() (string, error)) error {
	want := DeriveUID(kind, legacyID)
	if uid != want {
		return fmt.Errorf("%w: %s %d has uid %q, want %q", ErrInvalidArchive, kind, legacyID, uid, want)
	}
	computed, err := contentHash()
	if err != nil {
		return err
	}
	if digest != computed {
		return fmt.Errorf("%w: %s %d content hash mismatch", ErrInvalidArchive, kind, legacyID)
	}
	return nil
}

// isArchiveTable reports whether name is one of the archive tables.
func isArchiveTable(name string) bool {
	for _, table := range TableOrder {
		if table == name {
			return true
		}
	}
	return false
}

// Encode returns the compact canonical JSON encoding of an archive. The
// encoding is compact so a per-record raw JSON value does not change when the
// archive is decoded and re-encoded; hashing the decoded archive therefore
// gives the same result.
func Encode(a *Archive) ([]byte, error) {
	encoded, err := json.Marshal(a)
	if err != nil {
		return nil, fmt.Errorf("legacy archive: encode archive: %w", err)
	}
	return encoded, nil
}

// Decode parses an archive document. It does not verify the content; call
// Validate afterwards.
func Decode(data []byte) (*Archive, error) {
	archive := &Archive{}
	if err := json.Unmarshal(data, archive); err != nil {
		return nil, fmt.Errorf("legacy archive: decode archive: %w", err)
	}
	return archive, nil
}

// ReadFile reads an archive from path. It does not verify the content; call
// Validate afterwards.
func ReadFile(path string) (*Archive, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("legacy archive: read %s: %w", path, err)
	}
	return Decode(data)
}

// WriteFile writes an archive as compact JSON to path with mode 0600. It refuses
// to overwrite an existing file so an archive that carries certificate material
// cannot be replaced silently. The parent directory is created with mode 0700
// when needed.
func WriteFile(path string, a *Archive) error {
	encoded, err := Encode(a)
	if err != nil {
		return err
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("legacy archive: resolve %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(absolute), archiveDirPerm); err != nil {
		return fmt.Errorf("legacy archive: create archive directory: %w", err)
	}
	file, err := os.OpenFile(absolute, os.O_WRONLY|os.O_CREATE|os.O_EXCL, archiveFilePerm)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("legacy archive: %s already exists", absolute)
		}
		return fmt.Errorf("legacy archive: create %s: %w", absolute, err)
	}
	cleanup := func() {
		_ = file.Close()
		_ = os.Remove(absolute)
	}
	if _, err := file.Write(encoded); err != nil {
		cleanup()
		return fmt.Errorf("legacy archive: write %s: %w", absolute, err)
	}
	if err := file.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("legacy archive: sync %s: %w", absolute, err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(absolute)
		return fmt.Errorf("legacy archive: close %s: %w", absolute, err)
	}
	if err := os.Chmod(absolute, archiveFilePerm); err != nil {
		return fmt.Errorf("legacy archive: set archive permissions: %w", err)
	}
	return nil
}
