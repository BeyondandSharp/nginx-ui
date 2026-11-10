package archive

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/nginxshard"
)

// Certificate file verification statuses.
const (
	// FileStatusMatch reports a stored fingerprint that matches the file.
	FileStatusMatch = "match"
	// FileStatusMismatch reports a stored fingerprint that no longer matches
	// the file.
	FileStatusMismatch = "mismatch"
	// FileStatusMissingExpected reports an archive-recorded file that the node
	// database does not track.
	FileStatusMissingExpected = "missing"
	// FileStatusExtra reports a node database file that the archive does not
	// record.
	FileStatusExtra = "extra"
	// FileStatusAbsent reports a recorded path that no longer exists; there is
	// nothing to fingerprint.
	FileStatusAbsent = "absent"
	// FileStatusUnreadable reports a recorded path that cannot be read.
	FileStatusUnreadable = "unreadable"
	// FileStatusUnrecorded reports a recorded path without a stored
	// fingerprint; the actual fingerprint is reported for information.
	FileStatusUnrecorded = "unrecorded"
)

// certListPageSize is the page size used to read the stored certificates.
const certListPageSize = 500

// TableVerify is the diff of one table between the archive and the node
// database.
type TableVerify struct {
	// OK reports whether the table has no diff.
	OK bool `json:"ok"`
	// Expected is the number of records in the archive.
	Expected int `json:"expected"`
	// Actual is the number of records in the node database.
	Actual int `json:"actual"`
	// ExpectedHash is the archive manifest aggregate hash.
	ExpectedHash string `json:"expected_hash"`
	// ActualHash is the aggregate hash recomputed from the node database.
	ActualHash string `json:"actual_hash"`
	// Missing lists the uids present in the archive but not in the database.
	Missing []string `json:"missing"`
	// Extra lists the uids present in the database but not in the archive.
	Extra []string `json:"extra"`
	// Mismatched lists the uids whose content hash differs.
	Mismatched []string `json:"mismatched"`
}

// FileVerify is the fingerprint check of one certificate file entry.
type FileVerify struct {
	// UID is the certificate uid.
	UID string `json:"uid"`
	// Kind is the certificate file kind.
	Kind string `json:"kind"`
	// Path is the recorded file path.
	Path string `json:"path"`
	// StoredSHA256 is the fingerprint recorded in the node database.
	StoredSHA256 string `json:"stored_sha256,omitempty"`
	// ActualSHA256 is the fingerprint of the file on the node filesystem.
	ActualSHA256 string `json:"actual_sha256,omitempty"`
	// StoredSize is the size recorded in the node database.
	StoredSize int64 `json:"stored_size,omitempty"`
	// ActualSize is the size of the file on the node filesystem.
	ActualSize int64 `json:"actual_size,omitempty"`
	// Status is one of the FileStatus values.
	Status string `json:"status"`
	// OK reports whether the entry matched.
	OK bool `json:"ok"`
	// Error explains an unreadable or missing entry.
	Error string `json:"error,omitempty"`
}

// VerifyReport is the result of comparing an archive with a node database.
type VerifyReport struct {
	// OK reports whether every scoped table and file entry matched.
	OK bool `json:"ok"`
	// NodeKey is the node key that was verified.
	NodeKey string `json:"node_key"`
	// Database is the node database file that was read.
	Database string `json:"database"`
	// Tables is the per-table diff.
	Tables map[string]TableVerify `json:"tables"`
	// Files is the certificate file fingerprint report.
	Files []FileVerify `json:"files"`
	// FilesChecked is the number of file entries examined.
	FilesChecked int `json:"files_checked"`
	// FilesFailed is the number of file entries that failed.
	FilesFailed int `json:"files_failed"`
	// Error summarizes the diff when OK is false.
	Error string `json:"error,omitempty"`
}

// VerifyOptions configures Verify.
type VerifyOptions struct {
	// DatabasePath is the node database file. Verify opens it read-only and
	// never creates or changes it.
	DatabasePath string
	// NodeKey is the node key that owns the database.
	NodeKey string
	// Scope selects the shards to verify. The zero value is ScopeAll.
	Scope Scope
}

// Verify re-reads the target node database, recomputes the per-table counts and
// aggregate hashes and compares them with the archive manifest. It reports per
// table the missing, extra and mismatched uids and, for the cert-store shard,
// the fingerprint of every recorded certificate file. Verify returns an error
// only when the archive is invalid or the database cannot be read; a content
// diff is reported in VerifyReport and leaves the error nil.
func Verify(ctx context.Context, ar *Archive, opts VerifyOptions) (VerifyReport, error) {
	report := VerifyReport{
		OK:      true,
		NodeKey: opts.NodeKey,
		Tables:  map[string]TableVerify{},
		Files:   []FileVerify{},
	}
	if ar == nil {
		return failVerify(report, fmt.Errorf("%w: archive is nil", ErrInvalidArchive))
	}
	if err := opts.Scope.validate(); err != nil {
		return failVerify(report, err)
	}
	if strings.TrimSpace(opts.DatabasePath) == "" {
		return failVerify(report, errors.New("legacy archive: database path is required"))
	}
	if strings.TrimSpace(opts.NodeKey) == "" {
		return failVerify(report, errors.New("legacy archive: node key is required"))
	}
	if err := ar.Validate(); err != nil {
		return failVerify(report, err)
	}
	db, err := nodedb.Open(ctx, nodedb.Config{
		Path:     opts.DatabasePath,
		NodeKey:  opts.NodeKey,
		ReadOnly: true,
	})
	if err != nil {
		return failVerify(report, err)
	}
	defer db.Close()
	report.Database = db.Path()

	if opts.Scope.includesNginx() {
		stored, err := nginxshard.New(db).Verify(ctx)
		if err != nil {
			return failVerify(report, err)
		}
		for _, table := range []string{nginxshard.TableSites, nginxshard.TableStreams, nginxshard.TableAccessLists, nginxshard.TableUpstreamConfigs} {
			expected, err := ar.tableHashes(table)
			if err != nil {
				return failVerify(report, err)
			}
			report.Tables[table] = compareTable(table, expected, stored.Records[table], ar.Manifest.Tables[table].Hash)
		}
	}

	if opts.Scope.includesCerts() {
		if err := verifyCertificates(ctx, db, ar, &report); err != nil {
			return failVerify(report, err)
		}
	}

	report.OK = true
	for _, table := range report.Tables {
		if !table.OK {
			report.OK = false
			break
		}
	}
	if report.FilesFailed > 0 {
		report.OK = false
	}
	if !report.OK {
		report.Error = "legacy archive: verification found differences"
	}
	return report, nil
}

// verifyCertificates compares the certificate metadata and the file fingerprints
// of the cert-store shard.
func verifyCertificates(ctx context.Context, db *nodedb.DB, ar *Archive, report *VerifyReport) error {
	store, err := certshard.New(db)
	if err != nil {
		return err
	}
	actualHashes := map[string]string{}
	storedFiles := map[string][]certshard.CertFile{}
	offset := 0
	for {
		certs, err := store.List(ctx, certshard.ListOptions{Limit: certListPageSize, Offset: offset})
		if err != nil {
			return fmt.Errorf("legacy archive: read stored certificates: %w", err)
		}
		for _, cert := range certs {
			digest, err := CertMetadataHash(cert)
			if err != nil {
				return err
			}
			actualHashes[cert.UID] = digest
			storedFiles[cert.UID] = cert.Files
		}
		if len(certs) < certListPageSize {
			break
		}
		offset += len(certs)
	}
	expected, err := ar.tableHashes(TableCertificates)
	if err != nil {
		return err
	}
	report.Tables[TableCertificates] = compareTable(TableCertificates, expected, actualHashes, ar.Manifest.Tables[TableCertificates].Hash)
	for index := range ar.Certificates {
		record := ar.Certificates[index]
		stored, present := storedFiles[record.UID]
		if !present {
			continue
		}
		files := compareFiles(record, stored)
		report.Files = append(report.Files, files...)
	}
	report.FilesChecked = len(report.Files)
	for _, file := range report.Files {
		if !file.OK {
			report.FilesFailed++
		}
	}
	return nil
}

// compareTable diffs two uid/hash maps and their aggregate hash.
func compareTable(table string, expected, actual map[string]string, expectedHash string) TableVerify {
	out := TableVerify{
		OK:           true,
		Expected:     len(expected),
		Actual:       len(actual),
		ExpectedHash: expectedHash,
		ActualHash:   AggregateHash(table, actual),
		Missing:      []string{},
		Extra:        []string{},
		Mismatched:   []string{},
	}
	for uid, digest := range expected {
		stored, ok := actual[uid]
		switch {
		case !ok:
			out.Missing = append(out.Missing, uid)
		case stored != digest:
			out.Mismatched = append(out.Mismatched, uid)
		}
	}
	for uid := range actual {
		if _, ok := expected[uid]; !ok {
			out.Extra = append(out.Extra, uid)
		}
	}
	sort.Strings(out.Missing)
	sort.Strings(out.Extra)
	sort.Strings(out.Mismatched)
	out.OK = len(out.Missing) == 0 && len(out.Extra) == 0 &&
		len(out.Mismatched) == 0 && out.ExpectedHash == out.ActualHash
	return out
}

// compareFiles checks the recorded file identities and fingerprints of one
// certificate.
func compareFiles(record CertificateRecord, stored []certshard.CertFile) []FileVerify {
	out := make([]FileVerify, 0, len(stored)+2)
	expected := record.CertFiles()
	storedIndex := make(map[string]certshard.CertFile, len(stored))
	for _, file := range stored {
		storedIndex[file.Kind+"|"+file.Path] = file
	}
	for _, file := range expected {
		key := file.Kind + "|" + file.Path
		if _, ok := storedIndex[key]; !ok {
			out = append(out, FileVerify{
				UID:    record.UID,
				Kind:   file.Kind,
				Path:   file.Path,
				Status: FileStatusMissingExpected,
				OK:     false,
				Error:  "the node database does not track the archive file",
			})
		}
	}
	expectedIndex := make(map[string]struct{}, len(expected))
	for _, file := range expected {
		expectedIndex[file.Kind+"|"+file.Path] = struct{}{}
	}
	for _, file := range stored {
		if _, ok := expectedIndex[file.Kind+"|"+file.Path]; !ok {
			out = append(out, FileVerify{
				UID:    record.UID,
				Kind:   file.Kind,
				Path:   file.Path,
				Status: FileStatusExtra,
				OK:     false,
				Error:  "the node database tracks a file the archive does not record",
			})
			continue
		}
		out = append(out, fingerprintStoredFile(record.UID, file))
	}
	return out
}

// fingerprintStoredFile compares the stored fingerprint of one certificate file
// with the file on the node filesystem.
func fingerprintStoredFile(uid string, file certshard.CertFile) FileVerify {
	out := FileVerify{
		UID:          uid,
		Kind:         file.Kind,
		Path:         file.Path,
		StoredSHA256: file.SHA256,
		StoredSize:   file.Size,
		OK:           true,
	}
	actual, size, err := FileSHA256(file.Path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		out.Status = FileStatusAbsent
		out.Error = "the recorded file does not exist on this node"
	case err != nil:
		out.Status = FileStatusUnreadable
		out.OK = false
		out.Error = err.Error()
	case file.SHA256 == "":
		out.Status = FileStatusUnrecorded
		out.ActualSHA256 = actual
		out.ActualSize = size
	case actual != file.SHA256:
		out.Status = FileStatusMismatch
		out.OK = false
		out.ActualSHA256 = actual
		out.ActualSize = size
		out.Error = "the file changed since the import"
	default:
		out.Status = FileStatusMatch
		out.ActualSHA256 = actual
		out.ActualSize = size
	}
	return out
}

// failVerify marks the report failed and returns it with err.
func failVerify(report VerifyReport, err error) (VerifyReport, error) {
	report.OK = false
	report.Error = err.Error()
	return report, err
}
