package archive

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/nginxshard"
	"github.com/0xJacky/Nginx-UI/internal/nodedbshards"
)

// Scope selects the shard tables an import or a verification covers.
type Scope string

// Supported scopes. The zero value is ScopeAll.
const (
	// ScopeAll covers the nginx-management and cert-store shards.
	ScopeAll Scope = "all"
	// ScopeNginx covers sites, streams, access lists and upstream configs.
	ScopeNginx Scope = "nginx"
	// ScopeCerts covers certificate records and their file fingerprints.
	ScopeCerts Scope = "certs"
)

// validate rejects an unknown scope.
func (s Scope) validate() error {
	switch s {
	case "", ScopeAll, ScopeNginx, ScopeCerts:
		return nil
	default:
		return fmt.Errorf("legacy archive: unknown scope %q", s)
	}
}

// normalized returns ScopeAll for the zero value.
func (s Scope) normalized() Scope {
	if s == "" {
		return ScopeAll
	}
	return s
}

// includesNginx reports whether the scope covers the nginx-management shard.
func (s Scope) includesNginx() bool {
	switch s.normalized() {
	case ScopeAll, ScopeNginx:
		return true
	default:
		return false
	}
}

// includesCerts reports whether the scope covers the cert-store shard.
func (s Scope) includesCerts() bool {
	switch s.normalized() {
	case ScopeAll, ScopeCerts:
		return true
	default:
		return false
	}
}

// reasonNoSealer explains a metadata-only certificate import.
const reasonNoSealer = "no sealer key was configured; certificate material was not imported"

// reasonNoMaterialInArchive explains a material-included archive that carries no
// certificate material at all.
const reasonNoMaterialInArchive = "the archive was exported with secrets but no certificate carried material"

// TableImport is the archive size of one table.
type TableImport struct {
	// Records is the number of records the archive holds for the table.
	Records int `json:"records"`
	// Shard is the node shard that owns the table.
	Shard string `json:"shard"`
}

// ShardImport counts what one shard import created, updated and skipped, and
// how many errors it reported. A shard import is one transaction.
type ShardImport struct {
	// Created is the number of inserted records.
	Created int `json:"created"`
	// Updated is the number of rewritten records.
	Updated int `json:"updated"`
	// Skipped is the number of unchanged records.
	Skipped int `json:"skipped"`
	// Errors counts the records or the shard operation that failed.
	Errors int `json:"errors"`
	// Error is the failure message of the shard, when it failed.
	Error string `json:"error,omitempty"`
}

// MaterialReport describes what happened to the certificate material of an
// archive. It never contains material bytes.
type MaterialReport struct {
	// Included reports whether the archive was exported with material.
	Included bool `json:"included"`
	// Imported counts certificate records whose material was sealed and
	// written.
	Imported int `json:"imported"`
	// Skipped counts certificate records whose material was not imported.
	Skipped int `json:"skipped"`
	// Reason explains a skip.
	Reason string `json:"reason,omitempty"`
}

// ImportReport is the result of importing one archive into one node database.
type ImportReport struct {
	// OK reports whether every scoped shard import succeeded.
	OK bool `json:"ok"`
	// NodeKey is the target node key.
	NodeKey string `json:"node_key"`
	// Database is the node database file that was written.
	Database string `json:"database"`
	// Tables is the archive size per table.
	Tables map[string]TableImport `json:"tables"`
	// Shards is the per-shard outcome.
	Shards map[string]ShardImport `json:"shards"`
	// Material is the certificate material outcome.
	Material MaterialReport `json:"material"`
	// Errors is the number of failed shard operations.
	Errors int `json:"errors"`
	// Error summarizes the failure when OK is false.
	Error string `json:"error,omitempty"`
}

// ImportOptions configures Import.
type ImportOptions struct {
	// DatabasePath is the node database file. Import creates it and applies the
	// registered shard migrations when it does not exist yet.
	DatabasePath string
	// NodeKey is the node key that owns the database.
	NodeKey string
	// Sealer seals certificate material. When nil, material is skipped and
	// reported instead of failing the import.
	Sealer nodedb.Sealer
	// Scope selects the shards to import. The zero value is ScopeAll.
	Scope Scope
	// Now overrides the clock used by the node database. Nil uses time.Now.
	Now func() time.Time
}

// Import converts the archive records into node shard records and imports them
// into the node database. The nginx-management tables are imported in one
// transaction and the cert-store tables in another. Import is idempotent by uid:
// unchanged records are skipped, so importing the same archive twice reports
// only skipped records. Certificate material is sealed with the configured
// Sealer; without one the certificate metadata is imported and the material is
// reported as skipped.
//
// The nginx shard preserves the archive created_at/updated_at on insert. The
// cert-store shard assigns node-local timestamps on insert and keeps its own
// clock, so a certificate's controller timestamps are recorded in the archive
// for traceability but are not forced into the node database.
//
// Import returns an error only when the archive is invalid or the target
// database cannot be opened or migrated. A failed shard import is reported in
// ImportReport.Shards and in ImportReport.Errors.
func Import(ctx context.Context, ar *Archive, opts ImportOptions) (ImportReport, error) {
	report := ImportReport{
		OK:       true,
		NodeKey:  opts.NodeKey,
		Tables:   map[string]TableImport{},
		Shards:   map[string]ShardImport{},
		Material: MaterialReport{},
	}
	if ar == nil {
		return failImport(report, fmt.Errorf("%w: archive is nil", ErrInvalidArchive))
	}
	if err := opts.Scope.validate(); err != nil {
		return failImport(report, err)
	}
	if strings.TrimSpace(opts.DatabasePath) == "" {
		return failImport(report, errors.New("legacy archive: database path is required"))
	}
	if strings.TrimSpace(opts.NodeKey) == "" {
		return failImport(report, errors.New("legacy archive: node key is required"))
	}
	if err := ar.Validate(); err != nil {
		return failImport(report, err)
	}
	for _, table := range TableOrder {
		shard := nginxshard.Module
		if table == TableCertificates {
			shard = certshard.Module
		}
		report.Tables[table] = TableImport{Records: ar.TableCounts()[table], Shard: shard}
	}
	db, err := nodedb.Open(ctx, nodedb.Config{
		Path:    opts.DatabasePath,
		NodeKey: opts.NodeKey,
		Sealer:  opts.Sealer,
		Now:     opts.Now,
	})
	if err != nil {
		return failImport(report, err)
	}
	defer db.Close()
	report.Database = db.Path()
	if err := nodedbshards.Register(db); err != nil {
		return failImport(report, err)
	}
	if _, err := db.Migrate(ctx); err != nil {
		return failImport(report, err)
	}

	if opts.Scope.includesNginx() {
		shard := ShardImport{}
		records := nginxshard.ImportRecords{
			Sites:           make([]nginxshard.Site, len(ar.Sites)),
			Streams:         make([]nginxshard.Stream, len(ar.Streams)),
			AccessLists:     make([]nginxshard.AccessList, len(ar.AccessLists)),
			UpstreamConfigs: make([]nginxshard.UpstreamConfig, len(ar.UpstreamConfigs)),
		}
		for index := range ar.Sites {
			records.Sites[index] = ar.Sites[index].NginxSite()
		}
		for index := range ar.Streams {
			records.Streams[index] = ar.Streams[index].NginxStream()
		}
		for index := range ar.AccessLists {
			records.AccessLists[index] = ar.AccessLists[index].NginxAccessList()
		}
		for index := range ar.UpstreamConfigs {
			records.UpstreamConfigs[index] = ar.UpstreamConfigs[index].NginxUpstreamConfig()
		}
		if totalRecords(records) > 0 {
			outcome, importErr := nginxshard.New(db).Import(ctx, records)
			shard.Created = outcome.Created
			shard.Updated = outcome.Updated
			shard.Skipped = outcome.Skipped
			if importErr != nil {
				shard.Errors = 1
				shard.Error = importErr.Error()
				report.Errors++
			}
		}
		report.Shards[nginxshard.Module] = shard
	}

	if opts.Scope.includesCerts() {
		report.Material.Included = ar.Metadata.Options.WithSecrets
		switch {
		case !report.Material.Included:
			report.Material.Reason = "the archive was exported metadata-only"
		case !ar.hasMaterial():
			report.Material.Reason = reasonNoMaterialInArchive
		}
		report.Shards[certshard.Module] = importCertificates(ctx, db, ar, opts.Sealer, &report)
	}
	report.OK = report.Errors == 0
	if !report.OK {
		report.Error = importErrorSummary(report)
	}
	return report, nil
}

// importCertificates imports the cert-store tables in one transaction and
// updates the material report.
func importCertificates(ctx context.Context, db *nodedb.DB, ar *Archive, sealer nodedb.Sealer, report *ImportReport) ShardImport {
	shard := ShardImport{}
	if len(ar.Certificates) == 0 {
		return shard
	}
	records := make([]certshard.ImportCert, len(ar.Certificates))
	materialCount := 0
	for index := range ar.Certificates {
		record := ar.Certificates[index]
		var material *certshard.Material
		if record.Material != nil {
			if sealer != nil {
				material = record.CertshardMaterial()
				materialCount++
			} else {
				report.Material.Skipped++
				report.Material.Reason = reasonNoSealer
			}
		}
		records[index] = certshard.ImportCert{
			Cert:     record.CertshardCert(FillFileFingerprints(record.CertFiles())),
			Material: material,
		}
	}
	store, err := certshard.New(db)
	if err != nil {
		shard.Errors = 1
		shard.Error = err.Error()
		report.Errors++
		report.Material.Skipped += materialCount
		if materialCount > 0 {
			report.Material.Reason = "the cert-store import failed; material was not imported"
		}
		return shard
	}
	outcome, importErr := store.Import(ctx, records)
	shard.Created = outcome.Created
	shard.Updated = outcome.Updated
	shard.Skipped = outcome.Skipped
	if importErr != nil {
		shard.Errors = 1
		shard.Error = importErr.Error()
		report.Errors++
		report.Material.Skipped += materialCount
		if materialCount > 0 {
			report.Material.Reason = "the cert-store import failed; material was not imported"
		}
		return shard
	}
	report.Material.Imported = materialCount
	return shard
}

// totalRecords returns the number of nginx shard records.
func totalRecords(records nginxshard.ImportRecords) int {
	return len(records.Sites) + len(records.Streams) + len(records.AccessLists) + len(records.UpstreamConfigs)
}

// failImport marks the report failed and returns it with err.
func failImport(report ImportReport, err error) (ImportReport, error) {
	report.OK = false
	report.Errors++
	report.Error = err.Error()
	return report, err
}

// importErrorSummary renders a compact failure summary.
func importErrorSummary(report ImportReport) string {
	parts := make([]string, 0, 2)
	for _, module := range []string{nginxshard.Module, certshard.Module} {
		if shard, ok := report.Shards[module]; ok && shard.Error != "" {
			parts = append(parts, module+": "+shard.Error)
		}
	}
	if len(parts) == 0 {
		return "legacy archive: import failed"
	}
	return strings.Join(parts, "; ")
}
