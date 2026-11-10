package legacy

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/legacy/archive"
	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// fixture is a temporary controller database with one row of every migrated
// table and two certificate files on disk.
type fixture struct {
	db       *gorm.DB
	path     string
	certFile string
	keyFile  string
}

// fixtureIDs remembers the inserted controller ids.
type fixtureIDs struct {
	namespace uint64
	siteLocal uint64
	siteNode5 uint64
	stream    uint64
	listBase  uint64
	listRef   uint64
	upstream  uint64
	cert      uint64
}

// newFixture creates the controller SQLite database through GORM and inserts the
// fixture rows and certificate files.
func newFixture(t *testing.T) (*fixture, fixtureIDs) {
	t.Helper()
	root := t.TempDir()
	dbPath := filepath.Join(root, "database.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open fixture database: %v", err)
	}
	if err := db.AutoMigrate(
		&model.Namespace{},
		&model.Site{},
		&model.Stream{},
		&model.AccessList{},
		&model.UpstreamConfig{},
		&model.DnsCredential{},
		&model.AcmeUser{},
		&model.Cert{},
	); err != nil {
		t.Fatalf("migrate fixture database: %v", err)
	}

	namespace := model.Namespace{Name: "default"}
	if err := db.Create(&namespace).Error; err != nil {
		t.Fatalf("create namespace: %v", err)
	}
	listBase := model.AccessList{Name: "base", Slug: "base", Fallback: "deny"}
	if err := db.Create(&listBase).Error; err != nil {
		t.Fatalf("create base access list: %v", err)
	}
	listRef := model.AccessList{
		Name:     "referencing",
		Slug:     "referencing",
		Fallback: "allow",
		Rules: []model.AccessRule{
			{Type: "allow", Value: "10.0.0.0/8"},
			{Type: "ref", RefID: listBase.ID, Note: "include base"},
		},
	}
	if err := db.Create(&listRef).Error; err != nil {
		t.Fatalf("create referencing access list: %v", err)
	}
	siteLocal := model.Site{
		Path:        "/etc/nginx/sites-available/local.conf",
		NamespaceID: namespace.ID,
		Description: "local only",
	}
	if err := db.Create(&siteLocal).Error; err != nil {
		t.Fatalf("create local site: %v", err)
	}
	siteNode5 := model.Site{
		Path:          "/etc/nginx/sites-available/node5.conf",
		NamespaceID:   namespace.ID,
		Advanced:      true,
		RemoteEnabled: true,
		SyncNodeIDs:   []uint64{5, 7},
	}
	if err := db.Create(&siteNode5).Error; err != nil {
		t.Fatalf("create node site: %v", err)
	}
	stream := model.Stream{
		Path:          "/etc/nginx/streams-available/stream5.conf",
		NamespaceID:   namespace.ID,
		RemoteEnabled: true,
		SyncNodeIDs:   []uint64{5},
	}
	if err := db.Create(&stream).Error; err != nil {
		t.Fatalf("create stream: %v", err)
	}
	upstream := model.UpstreamConfig{Socket: "127.0.0.1:8080", Enabled: true}
	if err := db.Create(&upstream).Error; err != nil {
		t.Fatalf("create upstream config: %v", err)
	}
	certDir := filepath.Join(root, "certs")
	if err := os.MkdirAll(certDir, 0o700); err != nil {
		t.Fatalf("create certificate directory: %v", err)
	}
	certFile := filepath.Join(certDir, "example.pem")
	keyFile := filepath.Join(certDir, "example.key")
	if err := os.WriteFile(certFile, []byte("PEM-CERT-CONTENT"), 0o600); err != nil {
		t.Fatalf("write certificate file: %v", err)
	}
	if err := os.WriteFile(keyFile, []byte("PRIVATE-KEY-CONTENT"), 0o600); err != nil {
		t.Fatalf("write private key file: %v", err)
	}
	cert := model.Cert{
		Name:                  "example",
		Filename:              "example.conf",
		SSLCertificatePath:    certFile,
		SSLCertificateKeyPath: keyFile,
		Domains:               []string{"example.com"},
		KeyType:               "RSA",
		AutoCert:              1,
		Status:                "success",
		SyncNodeIds:           []uint64{5},
		Resource: &model.CertificateResource{
			Domain:            "example.com",
			PrivateKey:        []byte("SECRET-PRIVATE-KEY"),
			Certificate:       []byte("PEM-CERT-CONTENT"),
			IssuerCertificate: []byte("PEM-ISSUER-CONTENT"),
			CSR:               []byte("PEM-CSR-CONTENT"),
		},
	}
	if err := db.Create(&cert).Error; err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	ids := fixtureIDs{
		namespace: namespace.ID,
		siteLocal: siteLocal.ID,
		siteNode5: siteNode5.ID,
		stream:    stream.ID,
		listBase:  listBase.ID,
		listRef:   listRef.ID,
		upstream:  upstream.ID,
		cert:      cert.ID,
	}
	return &fixture{db: db, path: dbPath, certFile: certFile, keyFile: keyFile}, ids
}

// exportFixture exports the fixture database with the given options.
func exportFixture(t *testing.T, fix *fixture, opts ExportOptions) *archive.Archive {
	t.Helper()
	if opts.Database == "" {
		opts.Database = fix.path
	}
	if opts.Now.IsZero() {
		opts.Now = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	}
	opts.AppVersion = "test"
	doc, err := Export(context.Background(), fix.db, opts)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if err := doc.Validate(); err != nil {
		t.Fatalf("exported archive did not validate: %v", err)
	}
	return doc
}

// writeArchive writes the archive into a temporary file.
func writeArchive(t *testing.T, doc *archive.Archive) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "export.json")
	if err := archive.WriteFile(path, doc); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	return path
}

// importArchive imports an archive into a fresh node database under dataDir.
func importArchive(t *testing.T, dataDir, nodeKey string, doc *archive.Archive, sealer nodedb.Sealer) archive.ImportReport {
	t.Helper()
	report, err := archive.Import(context.Background(), doc, archive.ImportOptions{
		DatabasePath: nodedb.CorePath(dataDir, nodeKey),
		NodeKey:      nodeKey,
		Sealer:       sealer,
	})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if !report.OK {
		t.Fatalf("import reported a failure: %+v", report)
	}
	return report
}

// verifyArchive verifies an archive against a node database.
func verifyArchive(t *testing.T, dataDir, nodeKey string, doc *archive.Archive) archive.VerifyReport {
	t.Helper()
	report, err := archive.Verify(context.Background(), doc, archive.VerifyOptions{
		DatabasePath: nodedb.CorePath(dataDir, nodeKey),
		NodeKey:      nodeKey,
	})
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	return report
}

func TestExportDefaultLocalFullCore(t *testing.T) {
	fix, ids := newFixture(t)
	doc := exportFixture(t, fix, ExportOptions{})

	counts := doc.TableCounts()
	want := map[string]int{
		archive.TableSites:           2,
		archive.TableStreams:         1,
		archive.TableAccessLists:     2,
		archive.TableUpstreamConfigs: 1,
		archive.TableCertificates:    1,
	}
	for table, count := range want {
		if counts[table] != count {
			t.Fatalf("%s count = %d, want %d", table, counts[table], count)
		}
	}
	if doc.Metadata.Options.WithSecrets {
		t.Fatal("default export reports with_secrets")
	}
	if doc.Metadata.Options.SecretPolicy != archive.SecretPolicyMetadataOnly {
		t.Fatalf("secret policy = %q", doc.Metadata.Options.SecretPolicy)
	}
	if doc.Metadata.Source.NodeKey != "0" {
		t.Fatalf("node key = %q, want 0", doc.Metadata.Source.NodeKey)
	}
	if doc.Metadata.Source.AppVersion != "test" || doc.Metadata.Source.Database != fix.path {
		t.Fatalf("source metadata = %+v", doc.Metadata.Source)
	}
	if doc.Certificates[0].Material != nil {
		t.Fatal("metadata-only export carries certificate material")
	}
	for index := range doc.Sites {
		site := doc.Sites[index]
		if site.UID != archive.DeriveUID(archive.UIDKindSite, site.LegacyID) {
			t.Fatalf("site %d uid = %q, want the deterministic uid", site.LegacyID, site.UID)
		}
	}
	if len(doc.NamespaceUIDs) != 1 || doc.NamespaceUIDs[0].LegacyID != ids.namespace {
		t.Fatalf("namespace mapping = %+v, want one mapping for namespace %d", doc.NamespaceUIDs, ids.namespace)
	}
	if doc.NamespaceUIDs[0].NamespaceUID != archive.DeriveNamespaceUID(ids.namespace) {
		t.Fatalf("namespace uid = %q", doc.NamespaceUIDs[0].NamespaceUID)
	}
	// The access-list ref rule keeps the legacy id and maps it to a uid.
	refFound := false
	for _, list := range doc.AccessLists {
		for _, rule := range list.Rules {
			if rule.Type == "ref" {
				refFound = true
				if rule.RefLegacyID != ids.listBase {
					t.Fatalf("ref legacy id = %d, want %d", rule.RefLegacyID, ids.listBase)
				}
				if rule.RefUID != archive.DeriveUID(archive.UIDKindAccessList, ids.listBase) {
					t.Fatalf("ref uid = %q", rule.RefUID)
				}
			}
		}
	}
	if !refFound {
		t.Fatal("exported access lists lost the ref rule")
	}

	// The archive file is 0600 and never contains the private key material.
	path := writeArchive(t, doc)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat archive: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("archive mode = %04o, want 0600", mode)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	if bytes.Contains(data, []byte("SECRET-PRIVATE-KEY")) {
		t.Fatal("metadata-only archive contains private key material")
	}
}

func TestExportFilteredByNode(t *testing.T) {
	fix, _ := newFixture(t)

	filtered := exportFixture(t, fix, ExportOptions{NodeKey: "5"})
	if got := filtered.TableCounts(); got[archive.TableSites] != 1 ||
		got[archive.TableStreams] != 1 || got[archive.TableAccessLists] != 0 ||
		got[archive.TableUpstreamConfigs] != 0 || got[archive.TableCertificates] != 1 {
		t.Fatalf("node 5 export counts = %+v", got)
	}
	if filtered.Sites[0].Path != "/etc/nginx/sites-available/node5.conf" {
		t.Fatalf("node 5 site = %q", filtered.Sites[0].Path)
	}

	withLocal := exportFixture(t, fix, ExportOptions{NodeKey: "5", IncludeLocal: true})
	if got := withLocal.TableCounts(); got[archive.TableSites] != 2 ||
		got[archive.TableAccessLists] != 2 || got[archive.TableUpstreamConfigs] != 1 {
		t.Fatalf("node 5 with local counts = %+v", got)
	}

	unrelated := exportFixture(t, fix, ExportOptions{NodeKey: "9"})
	if got := unrelated.TableCounts(); got[archive.TableSites] != 0 ||
		got[archive.TableStreams] != 0 || got[archive.TableCertificates] != 0 {
		t.Fatalf("node 9 export counts = %+v", got)
	}
}

func TestExportUidsAreStableAcrossExports(t *testing.T) {
	fix, _ := newFixture(t)
	first := exportFixture(t, fix, ExportOptions{Now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})
	second := exportFixture(t, fix, ExportOptions{Now: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)})
	if len(first.Sites) != len(second.Sites) || len(first.Certificates) != len(second.Certificates) {
		t.Fatal("two exports of the same database have different record counts")
	}
	for index := range first.Sites {
		if first.Sites[index].UID != second.Sites[index].UID {
			t.Fatalf("site %d uid changed between exports", index)
		}
		if first.Sites[index].SHA256 != second.Sites[index].SHA256 {
			t.Fatalf("site %d content hash changed between exports", index)
		}
	}
	for index := range first.Certificates {
		if first.Certificates[index].UID != second.Certificates[index].UID {
			t.Fatalf("certificate %d uid changed between exports", index)
		}
	}
	for table, entry := range first.Manifest.Tables {
		if second.Manifest.Tables[table] != entry {
			t.Fatalf("manifest %s changed between exports", table)
		}
	}
}

func TestImportIsIdempotentAndVerifyPasses(t *testing.T) {
	fix, ids := newFixture(t)
	doc := exportFixture(t, fix, ExportOptions{})
	dataDir := filepath.Join(t.TempDir(), "data")

	first := importArchive(t, dataDir, "0", doc, nil)
	nginx := first.Shards["nginx-management"]
	if nginx.Created != 6 || nginx.Updated != 0 || nginx.Skipped != 0 || nginx.Errors != 0 {
		t.Fatalf("first nginx import = %+v, want 6 created", nginx)
	}
	certsShard := first.Shards["cert-store"]
	if certsShard.Created != 1 || certsShard.Errors != 0 {
		t.Fatalf("first cert import = %+v, want 1 created", certsShard)
	}
	if first.Material.Included || first.Material.Skipped != 0 {
		t.Fatalf("metadata-only import material = %+v", first.Material)
	}

	second := importArchive(t, dataDir, "0", doc, nil)
	if got := second.Shards["nginx-management"]; got.Created != 0 || got.Updated != 0 || got.Skipped != 6 {
		t.Fatalf("second nginx import = %+v, want 6 skipped", got)
	}
	if got := second.Shards["cert-store"]; got.Created != 0 || got.Updated != 0 || got.Skipped != 1 {
		t.Fatalf("second cert import = %+v, want 1 skipped", got)
	}

	report := verifyArchive(t, dataDir, "0", doc)
	if !report.OK {
		t.Fatalf("verification failed: %+v", report)
	}
	for _, table := range archive.TableOrder {
		diff, ok := report.Tables[table]
		if !ok {
			t.Fatalf("verification did not report table %q", table)
		}
		if diff.Expected != diff.Actual || diff.ExpectedHash != diff.ActualHash {
			t.Fatalf("table %q diff = %+v", table, diff)
		}
	}
	if report.FilesChecked != 2 || report.FilesFailed != 0 {
		t.Fatalf("certificate files = checked %d failed %d, want 2 and 0", report.FilesChecked, report.FilesFailed)
	}
	for _, file := range report.Files {
		if file.Status != archive.FileStatusMatch || !file.OK {
			t.Fatalf("certificate file %s = %+v, want match", file.Path, file)
		}
	}

	// The imported certificate metadata keeps the deterministic uid and the
	// controller issue node id.
	db, err := nodedb.Open(context.Background(), nodedb.Config{
		Path:     nodedb.CorePath(dataDir, "0"),
		NodeKey:  "0",
		ReadOnly: true,
	})
	if err != nil {
		t.Fatalf("open node database: %v", err)
	}
	defer db.Close()
	store, err := certshard.New(db)
	if err != nil {
		t.Fatalf("certificate store: %v", err)
	}
	cert, err := store.Get(context.Background(), archive.DeriveUID(archive.UIDKindCertificate, ids.cert))
	if err != nil {
		t.Fatalf("read imported certificate: %v", err)
	}
	if cert.Name != "example" || cert.Filename != "example.conf" {
		t.Fatalf("imported certificate = %+v", cert)
	}
}

func TestImportMaterialRequiresSealer(t *testing.T) {
	fix, _ := newFixture(t)
	doc := exportFixture(t, fix, ExportOptions{WithSecrets: true})
	if doc.Certificates[0].Material == nil {
		t.Fatal("with-secrets export carries no material")
	}
	if doc.Metadata.Options.SecretPolicy != archive.SecretPolicyMaterialIncluded {
		t.Fatalf("secret policy = %q", doc.Metadata.Options.SecretPolicy)
	}
	path := writeArchive(t, doc)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat archive: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("secret archive mode = %04o, want 0600", mode)
	}

	// Without a sealer the metadata is imported and the material is reported.
	dataDir := filepath.Join(t.TempDir(), "data")
	report := importArchive(t, dataDir, "0", doc, nil)
	if !report.Material.Included || report.Material.Skipped != 1 || report.Material.Imported != 0 {
		t.Fatalf("material report = %+v", report.Material)
	}
	if !strings.Contains(report.Material.Reason, "sealer") {
		t.Fatalf("material reason = %q, want it to mention the sealer", report.Material.Reason)
	}
	if !verifyArchive(t, dataDir, "0", doc).OK {
		t.Fatal("metadata-only import of a secret archive did not verify")
	}

	// With a sealer the material is sealed at rest and can be read back.
	key := bytes.Repeat([]byte{7}, 32)
	sealer, err := nodedb.NewAESSealer(key)
	if err != nil {
		t.Fatalf("build sealer: %v", err)
	}
	sealedDir := filepath.Join(t.TempDir(), "sealed")
	sealedReport := importArchive(t, sealedDir, "0", doc, sealer)
	if sealedReport.Material.Imported != 1 || sealedReport.Material.Skipped != 0 {
		t.Fatalf("sealed material report = %+v", sealedReport.Material)
	}
	dbPath := nodedb.CorePath(sealedDir, "0")
	for _, candidate := range []string{dbPath, dbPath + "-wal"} {
		data, readErr := os.ReadFile(candidate)
		if readErr != nil {
			continue
		}
		if bytes.Contains(data, []byte("SECRET-PRIVATE-KEY")) {
			t.Fatalf("%s contains plaintext certificate material", candidate)
		}
	}
	db, err := nodedb.Open(context.Background(), nodedb.Config{Path: dbPath, NodeKey: "0", Sealer: sealer, ReadOnly: true})
	if err != nil {
		t.Fatalf("open sealed node database: %v", err)
	}
	defer db.Close()
	store, err := certshard.New(db)
	if err != nil {
		t.Fatalf("certificate store: %v", err)
	}
	material, err := store.GetMaterial(context.Background(), archive.DeriveUID(archive.UIDKindCertificate, doc.Certificates[0].LegacyID))
	if err != nil {
		t.Fatalf("read sealed material: %v", err)
	}
	if string(material.PrivateKey) != "SECRET-PRIVATE-KEY" {
		t.Fatalf("private key round trip = %q", string(material.PrivateKey))
	}
}

func TestVerifyDetectsModifiedRow(t *testing.T) {
	fix, _ := newFixture(t)
	doc := exportFixture(t, fix, ExportOptions{})
	dataDir := filepath.Join(t.TempDir(), "data")
	importArchive(t, dataDir, "0", doc, nil)

	siteUID := archive.DeriveUID(archive.UIDKindSite, doc.Sites[0].LegacyID)
	db, err := nodedb.Open(context.Background(), nodedb.Config{
		Path:    nodedb.CorePath(dataDir, "0"),
		NodeKey: "0",
	})
	if err != nil {
		t.Fatalf("open node database: %v", err)
	}
	if _, err := db.SQL().Exec("UPDATE sites SET advanced = 1 - advanced WHERE uid = ?", siteUID); err != nil {
		_ = db.Close()
		t.Fatalf("modify site row: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close node database: %v", err)
	}

	report := verifyArchive(t, dataDir, "0", doc)
	if report.OK {
		t.Fatal("verification accepted a modified row")
	}
	diff := report.Tables[archive.TableSites]
	if diff.OK || len(diff.Mismatched) != 1 || diff.Mismatched[0] != siteUID {
		t.Fatalf("site diff = %+v, want the modified uid", diff)
	}
	if diff.ExpectedHash == diff.ActualHash {
		t.Fatal("site aggregate hash did not change")
	}
}

func TestVerifyDetectsChangedCertificateFile(t *testing.T) {
	fix, _ := newFixture(t)
	doc := exportFixture(t, fix, ExportOptions{})
	dataDir := filepath.Join(t.TempDir(), "data")
	importArchive(t, dataDir, "0", doc, nil)

	// The certificate metadata still matches; only the private key file changed.
	if err := os.WriteFile(fix.keyFile, []byte("ROTATED-PRIVATE-KEY"), 0o600); err != nil {
		t.Fatalf("rotate private key file: %v", err)
	}
	report := verifyArchive(t, dataDir, "0", doc)
	if report.OK {
		t.Fatal("verification accepted a changed certificate file")
	}
	if diff := report.Tables[archive.TableCertificates]; !diff.OK {
		t.Fatalf("certificate metadata diff = %+v, want the metadata to match", diff)
	}
	if report.FilesFailed != 1 {
		t.Fatalf("file failures = %d, want 1", report.FilesFailed)
	}
	for _, file := range report.Files {
		if file.Path != fix.keyFile {
			continue
		}
		if file.Status != archive.FileStatusMismatch || file.OK {
			t.Fatalf("private key file check = %+v, want a mismatch", file)
		}
		if file.ActualSHA256 == "" || file.ActualSHA256 == file.StoredSHA256 {
			t.Fatalf("private key fingerprint = %+v", file)
		}
		return
	}
	t.Fatalf("verification did not check the private key file")
}

func TestImportFiltersByScope(t *testing.T) {
	fix, _ := newFixture(t)
	doc := exportFixture(t, fix, ExportOptions{})
	dataDir := filepath.Join(t.TempDir(), "data")
	report, err := archive.Import(context.Background(), doc, archive.ImportOptions{
		DatabasePath: nodedb.CorePath(dataDir, "0"),
		NodeKey:      "0",
		Scope:        archive.ScopeCerts,
	})
	if err != nil {
		t.Fatalf("scoped import: %v", err)
	}
	if !report.OK {
		t.Fatalf("scoped import failed: %+v", report)
	}
	if _, ok := report.Shards["nginx-management"]; ok {
		t.Fatal("certificate-only import ran the nginx shard")
	}
	if got := report.Shards["cert-store"]; got.Created != 1 {
		t.Fatalf("certificate import = %+v, want 1 created", got)
	}
	verifyReport, err := archive.Verify(context.Background(), doc, archive.VerifyOptions{
		DatabasePath: nodedb.CorePath(dataDir, "0"),
		NodeKey:      "0",
		Scope:        archive.ScopeCerts,
	})
	if err != nil {
		t.Fatalf("scoped verify: %v", err)
	}
	if !verifyReport.OK {
		t.Fatalf("scoped verify failed: %+v", verifyReport)
	}
	if len(verifyReport.Tables) != 1 || verifyReport.Tables[archive.TableCertificates].Actual != 1 {
		t.Fatalf("scoped verify tables = %+v", verifyReport.Tables)
	}
}

func TestOpenDatabaseIsReadOnly(t *testing.T) {
	fix, _ := newFixture(t)
	db, err := OpenDatabase(fix.path)
	if err != nil {
		t.Fatalf("open fixture database read-only: %v", err)
	}
	defer Close(db)
	if err := db.Exec("DELETE FROM sites").Error; err == nil {
		t.Fatal("the read-only controller handle accepted a write")
	}
	doc, err := Export(context.Background(), db, ExportOptions{Database: fix.path, AppVersion: "test"})
	if err != nil {
		t.Fatalf("export through the read-only handle: %v", err)
	}
	if err := doc.Validate(); err != nil {
		t.Fatalf("archive from the read-only handle did not validate: %v", err)
	}
	if doc.TableCounts()[archive.TableSites] != 2 {
		t.Fatalf("site count = %d, want 2", doc.TableCounts()[archive.TableSites])
	}
	if _, err := OpenDatabase(filepath.Join(t.TempDir(), "missing.db")); err == nil {
		t.Fatal("OpenDatabase accepted a missing file")
	}
}

func TestImportMaterialReportWhenArchiveHasNoMaterial(t *testing.T) {
	fix, _ := newFixture(t)
	doc := exportFixture(t, fix, ExportOptions{WithSecrets: true})
	// Turn the archive into a material-included archive whose certificate
	// payloads carry no material, as an operator may produce from a controller
	// whose certificate resources are empty.
	for index := range doc.Certificates {
		doc.Certificates[index].Material = nil
	}
	if err := doc.Seal(); err != nil {
		t.Fatalf("reseal archive without material: %v", err)
	}
	if doc.Metadata.Options.SecretPolicy != archive.SecretPolicyMaterialIncluded {
		t.Fatalf("secret policy = %q, want material-included", doc.Metadata.Options.SecretPolicy)
	}

	report := importArchive(t, filepath.Join(t.TempDir(), "data"), "0", doc, nil)
	if !report.Material.Included {
		t.Fatalf("material report = %+v, want Included", report.Material)
	}
	if report.Material.Imported != 0 || report.Material.Skipped != 0 {
		t.Fatalf("material counts = %+v, want zero", report.Material)
	}
	if !strings.Contains(report.Material.Reason, "no certificate carried material") {
		t.Fatalf("material reason = %q, want the no-material explanation", report.Material.Reason)
	}
}
