package main

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/legacy/archive"
)

// writeModuleLegacyArchive writes a node-db-export/v1 archive with one site and
// one certificate. The certificate files exist on disk so the import can record
// their fingerprints.
func writeModuleLegacyArchive(t *testing.T, withMaterial bool) *archive.Archive {
	t.Helper()
	root := t.TempDir()
	certFile := filepath.Join(root, "example.pem")
	keyFile := filepath.Join(root, "example.key")
	if err := os.WriteFile(certFile, []byte("PEM-CERT-CONTENT"), 0o600); err != nil {
		t.Fatalf("write certificate file: %v", err)
	}
	if err := os.WriteFile(keyFile, []byte("PRIVATE-KEY-CONTENT"), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	doc := &archive.Archive{
		Metadata: archive.Metadata{
			Format:    archive.Format,
			CreatedAt: now,
			Source:    archive.Source{AppVersion: "test", Database: "/tmp/controller.db", NodeKey: "0"},
			Options:   archive.Options{IncludeLocal: true, WithSecrets: withMaterial},
		},
		NamespaceUIDs: []archive.NamespaceMapping{},
		Sites: []archive.SiteRecord{{
			UID:       archive.DeriveUID(archive.UIDKindSite, 1),
			LegacyID:  1,
			Path:      "/etc/nginx/sites-available/example.conf",
			CreatedAt: now,
			UpdatedAt: now,
		}},
		Streams:         []archive.StreamRecord{},
		AccessLists:     []archive.AccessListRecord{},
		UpstreamConfigs: []archive.UpstreamConfigRecord{},
		Certificates: []archive.CertificateRecord{{
			UID:                   archive.DeriveUID(archive.UIDKindCertificate, 1),
			LegacyID:              1,
			Name:                  "example",
			Filename:              "example.conf",
			SSLCertificatePath:    certFile,
			SSLCertificateKeyPath: keyFile,
			Domains:               []string{"example.com"},
			CreatedAt:             now,
			UpdatedAt:             now,
		}},
	}
	if withMaterial {
		doc.Certificates[0].Material = &archive.Material{
			Domain:            "example.com",
			PrivateKey:        []byte("SECRET-PRIVATE-KEY"),
			Certificate:       []byte("PEM-CERT-CONTENT"),
			IssuerCertificate: []byte("PEM-ISSUER-CONTENT"),
			CSR:               []byte("PEM-CSR-CONTENT"),
		}
	}
	if err := doc.Seal(); err != nil {
		t.Fatalf("seal module archive: %v", err)
	}
	return doc
}

// writeModuleArchiveFile writes the archive to a temporary file.
func writeModuleArchiveFile(t *testing.T, doc *archive.Archive) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "archive.json")
	if err := archive.WriteFile(path, doc); err != nil {
		t.Fatalf("write module archive: %v", err)
	}
	return path
}

func TestModuleLegacyNginxImportAndVerify(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, "node-1", "")
	archivePath := writeModuleArchiveFile(t, writeModuleLegacyArchive(t, false))

	responses := runModule(t, moduleRequest(t, "nginx.import", map[string]any{"archive_path": archivePath}))
	if len(responses) != 1 {
		t.Fatalf("nginx.import returned %d responses, want 1", len(responses))
	}
	requireModuleOK(t, responses[0])
	shards, ok := responses[0]["shards"].(map[string]any)
	if !ok {
		t.Fatalf("import shards = %v", responses[0]["shards"])
	}
	nginx, ok := shards["nginx-management"].(map[string]any)
	if !ok {
		t.Fatalf("nginx shard = %v", shards)
	}
	if nginx["created"] != float64(1) {
		t.Fatalf("nginx import created = %v, want 1", nginx["created"])
	}
	if _, ok := shards["cert-store"]; ok {
		t.Fatalf("nginx.import ran the cert-store shard: %v", shards)
	}

	responses = runModule(t, moduleRequest(t, "nginx.verify", map[string]any{"archive_path": archivePath}))
	if len(responses) != 1 {
		t.Fatalf("nginx.verify returned %d responses, want 1", len(responses))
	}
	requireModuleOK(t, responses[0])
	if responses[0]["files_checked"] != float64(0) {
		t.Fatalf("nginx.verify checked certificate files: %v", responses[0]["files_checked"])
	}
	tables, ok := responses[0]["tables"].(map[string]any)
	if !ok {
		t.Fatalf("verify tables = %v", responses[0]["tables"])
	}
	if len(tables) != 4 {
		t.Fatalf("nginx.verify tables = %v, want the four nginx tables", tables)
	}
	if _, ok := tables[archive.TableCertificates]; ok {
		t.Fatal("nginx.verify reported the certificate table")
	}

	// A base64 archive parameter is accepted and a second import only skips.
	data, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	encoded := base64.StdEncoding.EncodeToString(data)
	responses = runModule(t, moduleRequest(t, "nginx.import", map[string]any{"archive": encoded}))
	requireModuleOK(t, responses[0])
	shards = responses[0]["shards"].(map[string]any)
	nginx = shards["nginx-management"].(map[string]any)
	if nginx["skipped"] != float64(1) || nginx["created"] != float64(0) {
		t.Fatalf("second nginx import = %v, want 1 skipped", nginx)
	}
}

func TestModuleLegacyCertsImportAndVerify(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, "node-1", "")
	archivePath := writeModuleArchiveFile(t, writeModuleLegacyArchive(t, false))

	responses := runModule(t, moduleRequest(t, "certs.import", map[string]any{"archive_path": archivePath}))
	requireModuleOK(t, responses[0])
	shards := responses[0]["shards"].(map[string]any)
	certsShard, ok := shards["cert-store"].(map[string]any)
	if !ok {
		t.Fatalf("cert shard = %v", shards)
	}
	if certsShard["created"] != float64(1) {
		t.Fatalf("cert import created = %v, want 1", certsShard["created"])
	}
	if _, ok := shards["nginx-management"]; ok {
		t.Fatal("certs.import ran the nginx shard")
	}
	material, ok := responses[0]["material"].(map[string]any)
	if !ok {
		t.Fatalf("material report = %v", responses[0]["material"])
	}
	if material["included"] != false {
		t.Fatalf("material report = %v, want metadata-only", material)
	}

	responses = runModule(t, moduleRequest(t, "certs.verify", map[string]any{"archive_path": archivePath}))
	requireModuleOK(t, responses[0])
	if responses[0]["files_checked"] != float64(2) || responses[0]["files_failed"] != float64(0) {
		t.Fatalf("certs.verify files = %v / %v", responses[0]["files_checked"], responses[0]["files_failed"])
	}
	tables := responses[0]["tables"].(map[string]any)
	if len(tables) != 1 {
		t.Fatalf("certs.verify tables = %v, want only certificates", tables)
	}
	if _, ok := tables[archive.TableCertificates]; !ok {
		t.Fatal("certs.verify did not report the certificate table")
	}
}

func TestModuleLegacyMaterialWithoutSealer(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, "node-1", "")
	archivePath := writeModuleArchiveFile(t, writeModuleLegacyArchive(t, true))

	responses := runModule(t, moduleRequest(t, "certs.import", map[string]any{"archive_path": archivePath}))
	requireModuleOK(t, responses[0])
	material := responses[0]["material"].(map[string]any)
	if material["included"] != true || material["skipped"] != float64(1) || material["imported"] != float64(0) {
		t.Fatalf("material report = %v, want the material skipped", material)
	}
	reason, _ := material["reason"].(string)
	if !strings.Contains(reason, "sealer") {
		t.Fatalf("material reason = %q, want it to mention the sealer", reason)
	}

	// A configured sealer imports the material on the next idempotent run.
	key := base64.StdEncoding.EncodeToString(bytes32())
	setModuleEnv(t, root, "node-1", key)
	responses = runModule(t, moduleRequest(t, "certs.import", map[string]any{"archive_path": archivePath}))
	requireModuleOK(t, responses[0])
	material = responses[0]["material"].(map[string]any)
	if material["imported"] != float64(1) || material["skipped"] != float64(0) {
		t.Fatalf("sealed material report = %v, want 1 imported", material)
	}
}

func TestModuleLegacyArchiveParamErrors(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, "node-1", "")

	responses := runModule(t, moduleRequest(t, "nginx.import", nil))
	requireModuleError(t, responses[0], "archive_path")
	responses = runModule(t, moduleRequest(t, "certs.verify", map[string]any{"archive": "%%%%"}))
	requireModuleError(t, responses[0], "base64")

	// A valid archive needs the node environment.
	archivePath := writeModuleArchiveFile(t, writeModuleLegacyArchive(t, false))
	t.Setenv(envNodeDBRoot, "")
	responses = runModule(t, moduleRequest(t, "nginx.import", map[string]any{"archive_path": archivePath}))
	requireModuleError(t, responses[0], envNodeDBRoot)
}

func TestModuleLegacyVerifyDetectsModifiedRow(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, "node-1", "")
	archivePath := writeModuleArchiveFile(t, writeModuleLegacyArchive(t, false))
	requireModuleOK(t, runModule(t, moduleRequest(t, "nginx.import", map[string]any{"archive_path": archivePath}))[0])

	db, err := nodedb.Open(context.Background(), nodedb.Config{Path: filepath.Join(root, "node-1", "node.db"), NodeKey: "node-1"})
	if err != nil {
		t.Fatalf("open node database: %v", err)
	}
	siteUID := archive.DeriveUID(archive.UIDKindSite, 1)
	if _, err := db.SQL().Exec("UPDATE sites SET path = ? WHERE uid = ?", "/etc/nginx/sites-available/renamed.conf", siteUID); err != nil {
		_ = db.Close()
		t.Fatalf("modify site row: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close node database: %v", err)
	}

	responses := runModule(t, moduleRequest(t, "nginx.verify", map[string]any{"archive_path": archivePath}))
	if len(responses) != 1 {
		t.Fatalf("nginx.verify returned %d responses, want 1", len(responses))
	}
	if responses[0]["ok"] != false {
		t.Fatalf("nginx.verify accepted a modified row: %v", responses[0])
	}
	tables := responses[0]["tables"].(map[string]any)
	sites := tables[archive.TableSites].(map[string]any)
	mismatched, ok := sites["mismatched"].([]any)
	if !ok || len(mismatched) != 1 || mismatched[0] != siteUID {
		t.Fatalf("sites diff = %v, want the modified uid", sites["mismatched"])
	}
}

// bytes32 returns a deterministic 32-byte sealer key.
func bytes32() []byte {
	key := make([]byte, 32)
	for index := range key {
		key[index] = byte(index + 1)
	}
	return key
}
