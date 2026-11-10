package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/legacy/archive"
	"github.com/urfave/cli/v3"
)

// runLegacyNodeDBCLI runs one invocation on a fresh node-db tree that includes
// the legacy migration commands and returns the combined output.
func runLegacyNodeDBCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	group := newNodeDBCommand()
	group.Commands = append(group.Commands, legacyNodeDBCommands()...)
	var output bytes.Buffer
	root := &cli.Command{
		Name:      "nginx-ui",
		Writer:    &output,
		ErrWriter: &output,
		Commands:  []*cli.Command{group},
	}
	full := append([]string{"nginx-ui"}, args...)
	err := root.Run(context.Background(), full)
	return output.String(), err
}

// writeLegacyTestArchive writes a metadata-only archive with one site and one
// certificate whose files exist on disk.
func writeLegacyTestArchive(t *testing.T) string {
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
			Options:   archive.Options{IncludeLocal: true},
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
	if err := doc.Seal(); err != nil {
		t.Fatalf("seal test archive: %v", err)
	}
	path := filepath.Join(root, "archive.json")
	if err := archive.WriteFile(path, doc); err != nil {
		t.Fatalf("write test archive: %v", err)
	}
	return path
}

func TestLegacyNodeDBCommandsAreRegistered(t *testing.T) {
	lifecycle := newNodeDBCommand()
	if len(lifecycle.Commands) != 6 {
		t.Fatalf("newNodeDBCommand has %d commands, want the 6 lifecycle commands", len(lifecycle.Commands))
	}
	for _, name := range []string{"export", "import", "verify-import"} {
		if NodeDBCommand.Command(name) == nil {
			t.Fatalf("node-db has no %q command", name)
		}
	}
	export := NodeDBCommand.Command("export")
	flags := nodeDBTestFlagNames(export.Flags)
	for _, name := range []string{"out", "config", "database", "node-key", "node", "with-secrets", "include-local", "json"} {
		if _, ok := flags[name]; !ok {
			t.Fatalf("node-db export is missing flag %q", name)
		}
	}
	importCommand := NodeDBCommand.Command("import")
	importFlags := nodeDBTestFlagNames(importCommand.Flags)
	for _, name := range []string{"in", "data-dir", "node-key", "node", "key-file", "json"} {
		if _, ok := importFlags[name]; !ok {
			t.Fatalf("node-db import is missing flag %q", name)
		}
	}
	verify := NodeDBCommand.Command("verify-import")
	verifyFlags := nodeDBTestFlagNames(verify.Flags)
	for _, name := range []string{"in", "data-dir", "node-key", "node", "json"} {
		if _, ok := verifyFlags[name]; !ok {
			t.Fatalf("node-db verify-import is missing flag %q", name)
		}
	}
}

func TestLegacyExportRequiresExactlyOneSource(t *testing.T) {
	out := filepath.Join(t.TempDir(), "export.json")
	output, err := runLegacyNodeDBCLI(t, "node-db", "export", "--out", out, "--json")
	if err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Fatalf("export without a source error = %v, output %s", err, output)
	}
	_, err = runLegacyNodeDBCLI(t, "node-db", "export", "--out", out, "--config", "/tmp/app.ini", "--database", "/tmp/database.db", "--json")
	if err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Fatalf("export with two sources error = %v", err)
	}
	_, err = runLegacyNodeDBCLI(t, "node-db", "export", "--out", out, "--database", "/tmp/database.db", "--with-secrets", "--json")
	if err == nil || !strings.Contains(err.Error(), "with-secrets") {
		t.Fatalf("export with database and secrets error = %v", err)
	}
	_, err = runLegacyNodeDBCLI(t, "node-db", "export", "--out", out, "--config", filepath.Join(t.TempDir(), "missing.ini"), "--json")
	if err == nil || !strings.Contains(err.Error(), "inspect configuration") {
		t.Fatalf("export with a missing configuration error = %v", err)
	}
}

func TestLegacyImportAndVerifyImport(t *testing.T) {
	archivePath := writeLegacyTestArchive(t)
	dataDir := filepath.Join(t.TempDir(), "data")

	output, err := runLegacyNodeDBCLI(t, "node-db", "import", "--in", archivePath, "--data-dir", dataDir, "--node-key", "0", "--json")
	if err != nil {
		t.Fatalf("import failed: %v, output %s", err, output)
	}
	payload := decodeNodeDBJSON(t, output)
	if payload["ok"] != true {
		t.Fatalf("import ok = %v, output %s", payload["ok"], output)
	}
	shards := payload["shards"].(map[string]any)
	nginx := shards["nginx-management"].(map[string]any)
	if nginx["created"] != float64(1) || nginx["skipped"] != float64(0) {
		t.Fatalf("nginx import = %v, want 1 created", nginx)
	}
	certShard := shards["cert-store"].(map[string]any)
	if certShard["created"] != float64(1) {
		t.Fatalf("cert import = %v, want 1 created", certShard)
	}

	// A second import only skips records.
	output, err = runLegacyNodeDBCLI(t, "node-db", "import", "--in", archivePath, "--data-dir", dataDir, "--node", "0", "--json")
	if err != nil {
		t.Fatalf("second import failed: %v, output %s", err, output)
	}
	payload = decodeNodeDBJSON(t, output)
	shards = payload["shards"].(map[string]any)
	if got := shards["nginx-management"].(map[string]any); got["skipped"] != float64(1) || got["created"] != float64(0) {
		t.Fatalf("second nginx import = %v, want 1 skipped", got)
	}

	output, err = runLegacyNodeDBCLI(t, "node-db", "verify-import", "--in", archivePath, "--data-dir", dataDir, "--node-key", "0", "--json")
	if err != nil {
		t.Fatalf("verify-import failed: %v, output %s", err, output)
	}
	payload = decodeNodeDBJSON(t, output)
	if payload["ok"] != true {
		t.Fatalf("verify-import ok = %v, output %s", payload["ok"], output)
	}
	if payload["files_checked"] != float64(2) || payload["files_failed"] != float64(0) {
		t.Fatalf("verify-import files = %v, output %s", payload["files_checked"], output)
	}

	// A modified row makes verify-import exit non-zero.
	siteUID := archive.DeriveUID(archive.UIDKindSite, 1)
	db, err := nodedb.Open(context.Background(), nodedb.Config{Path: nodedb.CorePath(dataDir, "0"), NodeKey: "0"})
	if err != nil {
		t.Fatalf("open node database: %v", err)
	}
	if _, err := db.SQL().Exec("UPDATE sites SET advanced = 1 WHERE uid = ?", siteUID); err != nil {
		_ = db.Close()
		t.Fatalf("modify site row: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close node database: %v", err)
	}
	output, err = runLegacyNodeDBCLI(t, "node-db", "verify-import", "--in", archivePath, "--data-dir", dataDir, "--node-key", "0")
	if err == nil || !strings.Contains(err.Error(), "differ") {
		t.Fatalf("verify-import after modification error = %v, output %s", err, output)
	}
	if !strings.Contains(output, "mismatched") {
		t.Fatalf("verify-import output does not report the mismatch: %s", output)
	}
}
