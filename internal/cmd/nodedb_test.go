package cmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/urfave/cli/v3"
)

// runNodeDBCLI runs one node-db invocation on a fresh command tree and returns
// the combined output. A fresh tree per call keeps the test independent of the
// command state cached by urfave/cli.
func runNodeDBCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var output bytes.Buffer
	root := &cli.Command{
		Name:      "nginx-ui",
		Writer:    &output,
		ErrWriter: &output,
		Commands:  []*cli.Command{newNodeDBCommand()},
	}
	full := append([]string{"nginx-ui"}, args...)
	err := root.Run(context.Background(), full)
	return output.String(), err
}

// decodeNodeDBJSON parses one JSON document and fails the test when the output
// is not a JSON object.
func decodeNodeDBJSON(t *testing.T, output string) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(output), &payload); err != nil {
		t.Fatalf("output is not a JSON object: %v\n%s", err, output)
	}
	return payload
}

// nodeDBTestFlagNames collects the primary names and aliases of the flags.
func nodeDBTestFlagNames(flags []cli.Flag) map[string]struct{} {
	names := make(map[string]struct{}, len(flags))
	for _, flag := range flags {
		switch f := flag.(type) {
		case *cli.BoolFlag:
			names[f.Name] = struct{}{}
			for _, alias := range f.Aliases {
				names[alias] = struct{}{}
			}
		case *cli.StringFlag:
			names[f.Name] = struct{}{}
			for _, alias := range f.Aliases {
				names[alias] = struct{}{}
			}
		}
	}
	return names
}

// findNodeDBTestCommand returns one subcommand of the node-db group.
func findNodeDBTestCommand(t *testing.T, name string) *cli.Command {
	t.Helper()
	command := newNodeDBCommand().Command(name)
	if command == nil {
		t.Fatalf("node-db subcommand %q not found", name)
	}
	return command
}

func TestNodeDBCommandTree(t *testing.T) {
	command := newNodeDBCommand()
	if command.Name != "node-db" {
		t.Fatalf("command name = %q, want node-db", command.Name)
	}
	want := []string{"init", "migrate", "status", "backup", "restore", "verify"}
	if len(command.Commands) != len(want) {
		t.Fatalf("node-db has %d subcommands, want %d", len(command.Commands), len(want))
	}
	for _, name := range want {
		if command.Command(name) == nil {
			t.Fatalf("node-db subcommand %q is missing", name)
		}
	}

	for _, name := range []string{"init", "migrate", "status", "backup"} {
		flags := nodeDBTestFlagNames(findNodeDBTestCommand(t, name).Flags)
		for _, flag := range []string{"data-dir", "node-key", "node", "key-file", "json"} {
			if _, ok := flags[flag]; !ok {
				t.Fatalf("node-db %s is missing flag %q", name, flag)
			}
		}
	}
	backupFlags := nodeDBTestFlagNames(findNodeDBTestCommand(t, "backup").Flags)
	if _, ok := backupFlags["out"]; !ok {
		t.Fatalf("node-db backup is missing flag %q", "out")
	}
	restoreFlags := nodeDBTestFlagNames(findNodeDBTestCommand(t, "restore").Flags)
	for _, flag := range []string{"data-dir", "node-key", "node", "key-file", "backup", "allow-live-journal", "json"} {
		if _, ok := restoreFlags[flag]; !ok {
			t.Fatalf("node-db restore is missing flag %q", flag)
		}
	}
	verifyFlags := nodeDBTestFlagNames(findNodeDBTestCommand(t, "verify").Flags)
	for _, flag := range []string{"backup", "data-dir", "node-key", "node", "key-file", "json"} {
		if _, ok := verifyFlags[flag]; !ok {
			t.Fatalf("node-db verify is missing flag %q", flag)
		}
	}
}

func TestNodeDBInitMigrateStatus(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	dbPath := filepath.Join(dataDir, "node-db", "0", "node.db")

	output, err := runNodeDBCLI(t, "node-db", "init", "--data-dir", dataDir, "--node-key", "0", "--json")
	if err != nil {
		t.Fatalf("init failed: %v\n%s", err, output)
	}
	payload := decodeNodeDBJSON(t, output)
	if payload["ok"] != true {
		t.Fatalf("init ok = %v, want true", payload["ok"])
	}
	if payload["created"] != true {
		t.Fatalf("init created = %v, want true", payload["created"])
	}
	if payload["path"] != dbPath {
		t.Fatalf("init path = %v, want %v", payload["path"], dbPath)
	}
	if payload["node_key"] != "0" {
		t.Fatalf("init node_key = %v, want 0", payload["node_key"])
	}
	if payload["format_version"] != nodedb.FormatVersion {
		t.Fatalf("init format_version = %v, want %v", payload["format_version"], nodedb.FormatVersion)
	}
	if payload["integrity"] != "ok" {
		t.Fatalf("init integrity = %v, want ok", payload["integrity"])
	}
	if size, ok := payload["size"].(float64); !ok || size <= 0 {
		t.Fatalf("init size = %v, want a positive number", payload["size"])
	}
	modules, ok := payload["modules"].(map[string]any)
	if !ok {
		t.Fatalf("init modules = %v, want an object", payload["modules"])
	}
	for _, module := range []string{"nginx-management", "cert-store"} {
		version, ok := modules[module].(float64)
		if !ok || version < 1 {
			t.Fatalf("init module %q = %v, want a positive schema version", module, modules[module])
		}
	}
	if migrations, ok := payload["migrations"].([]any); !ok || len(migrations) == 0 {
		t.Fatalf("init migrations = %v, want the applied shard migrations", payload["migrations"])
	}

	info, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat database: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("database mode = %04o, want 0600", mode)
	}

	// init must never adopt an existing database.
	_, err = runNodeDBCLI(t, "node-db", "init", "--data-dir", dataDir, "--node-key", "0", "--json")
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second init error = %v, want an already-exists error", err)
	}

	// migrate is idempotent and reports no newly applied migration on rerun.
	for attempt := 0; attempt < 2; attempt++ {
		output, err = runNodeDBCLI(t, "node-db", "migrate", "--data-dir", dataDir, "--node-key", "0", "--json")
		if err != nil {
			t.Fatalf("migrate attempt %d failed: %v\n%s", attempt, err, output)
		}
		payload = decodeNodeDBJSON(t, output)
		if payload["ok"] != true {
			t.Fatalf("migrate ok = %v, want true", payload["ok"])
		}
		if payload["created"] != false {
			t.Fatalf("migrate created = %v, want false", payload["created"])
		}
		applied, ok := payload["applied"].([]any)
		if !ok || len(applied) != 0 {
			t.Fatalf("migrate applied = %v, want an empty array", payload["applied"])
		}
	}

	output, err = runNodeDBCLI(t, "node-db", "status", "--data-dir", dataDir, "--node-key", "0", "--json")
	if err != nil {
		t.Fatalf("status failed: %v", err)
	}
	payload = decodeNodeDBJSON(t, output)
	if payload["ok"] != true || payload["integrity"] != "ok" {
		t.Fatalf("status = %v, want ok with integrity", payload)
	}
	if payload["path"] != dbPath {
		t.Fatalf("status path = %v, want %v", payload["path"], dbPath)
	}
	if payload["node_key"] != "0" {
		t.Fatalf("status node_key = %v, want 0", payload["node_key"])
	}
	if _, ok := payload["migrations"].([]any); !ok {
		t.Fatalf("status migrations = %v, want an array", payload["migrations"])
	}

	// --node is accepted as an alias of --node-key.
	if _, err := runNodeDBCLI(t, "node-db", "status", "--data-dir", dataDir, "--node", "0", "--json"); err != nil {
		t.Fatalf("status with --node alias failed: %v", err)
	}

	// Human-readable output is the default.
	output, err = runNodeDBCLI(t, "node-db", "status", "--data-dir", dataDir, "--node-key", "0")
	if err != nil {
		t.Fatalf("human status failed: %v", err)
	}
	for _, want := range []string{"node database status", "integrity: ok", "format version: " + nodedb.FormatVersion} {
		if !strings.Contains(output, want) {
			t.Fatalf("human status output is missing %q:\n%s", want, output)
		}
	}
}

func TestNodeDBStatusRefusesMissingDatabase(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "empty")
	output, err := runNodeDBCLI(t, "node-db", "status", "--data-dir", dataDir, "--node-key", "0", "--json")
	if err == nil {
		t.Fatalf("status on a missing database succeeded: %s", output)
	}
	if _, statErr := os.Stat(filepath.Join(dataDir, "node-db", "0", "node.db")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("status created the database: %v", statErr)
	}
}

func TestNodeDBBackupVerifyRestore(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if _, err := runNodeDBCLI(t, "node-db", "init", "--data-dir", dataDir, "--node-key", "0", "--json"); err != nil {
		t.Fatalf("init failed: %v", err)
	}

	backupPath := filepath.Join(root, "backups", "node.db.20260101T000000Z.backup")
	output, err := runNodeDBCLI(t, "node-db", "backup", "--data-dir", dataDir, "--node-key", "0", "--out", backupPath, "--json")
	if err != nil {
		t.Fatalf("backup failed: %v\n%s", err, output)
	}
	payload := decodeNodeDBJSON(t, output)
	if payload["ok"] != true {
		t.Fatalf("backup ok = %v, want true", payload["ok"])
	}
	if payload["backup"] != backupPath {
		t.Fatalf("backup path = %v, want %v", payload["backup"], backupPath)
	}
	if payload["manifest_path"] != backupPath+".manifest.json" {
		t.Fatalf("manifest_path = %v, want %v", payload["manifest_path"], backupPath+".manifest.json")
	}
	manifest, ok := payload["manifest"].(map[string]any)
	if !ok {
		t.Fatalf("backup manifest = %v, want an object", payload["manifest"])
	}
	if digest, ok := manifest["sha256"].(string); !ok || len(digest) != 64 {
		t.Fatalf("backup manifest sha256 = %v, want 64 hex characters", manifest["sha256"])
	}
	for _, path := range []string{backupPath, backupPath + ".manifest.json"} {
		info, statErr := os.Stat(path)
		if statErr != nil {
			t.Fatalf("stat %s: %v", path, statErr)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Fatalf("%s mode = %04o, want 0600", path, mode)
		}
	}

	// verify alone checks only the backup.
	output, err = runNodeDBCLI(t, "node-db", "verify", "--backup", backupPath, "--json")
	if err != nil {
		t.Fatalf("verify failed: %v\n%s", err, output)
	}
	payload = decodeNodeDBJSON(t, output)
	if payload["ok"] != true || payload["live_checked"] != false {
		t.Fatalf("verify payload = %v, want ok without a live check", payload)
	}

	// verify with --data-dir and --node-key also checks the live database.
	output, err = runNodeDBCLI(t, "node-db", "verify", "--backup", backupPath, "--data-dir", dataDir, "--node-key", "0", "--json")
	if err != nil {
		t.Fatalf("verify with live database failed: %v\n%s", err, output)
	}
	payload = decodeNodeDBJSON(t, output)
	if payload["live_checked"] != true || payload["live_integrity"] != "ok" {
		t.Fatalf("verify live payload = %v, want a successful live check", payload)
	}

	// Restore into a fresh data root and check the restored file.
	restoreDir := filepath.Join(root, "restore")
	restorePath := filepath.Join(restoreDir, "node-db", "0", "node.db")
	output, err = runNodeDBCLI(t, "node-db", "restore", "--data-dir", restoreDir, "--node-key", "0", "--backup", backupPath, "--json")
	if err != nil {
		t.Fatalf("restore failed: %v\n%s", err, output)
	}
	payload = decodeNodeDBJSON(t, output)
	if payload["ok"] != true || payload["integrity"] != "ok" {
		t.Fatalf("restore payload = %v, want ok", payload)
	}
	if payload["path"] != restorePath {
		t.Fatalf("restore path = %v, want %v", payload["path"], restorePath)
	}
	info, err := os.Stat(restorePath)
	if err != nil {
		t.Fatalf("stat restored database: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("restored database mode = %04o, want 0600", mode)
	}
	db, err := nodedb.Open(context.Background(), nodedb.Config{Path: restorePath, NodeKey: "0", ReadOnly: true})
	if err != nil {
		t.Fatalf("open restored database: %v", err)
	}
	defer db.Close()
	if err := db.IntegrityCheck(context.Background()); err != nil {
		t.Fatalf("restored database integrity: %v", err)
	}
	if key := db.NodeKey(); key != "0" {
		t.Fatalf("restored node key = %q, want 0", key)
	}

	// Restoring another node's backup under this key must be refused.
	_, err = runNodeDBCLI(t, "node-db", "restore", "--data-dir", filepath.Join(root, "other"), "--node-key", "1", "--backup", backupPath, "--json")
	if err == nil || !strings.Contains(err.Error(), "belongs to node") {
		t.Fatalf("restore with a mismatched node key error = %v", err)
	}

	// A modified backup must fail verification as corrupt.
	file, err := os.OpenFile(backupPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open backup for tampering: %v", err)
	}
	if _, err := file.Write([]byte("tampered")); err != nil {
		t.Fatalf("tamper backup: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close tampered backup: %v", err)
	}
	_, err = runNodeDBCLI(t, "node-db", "verify", "--backup", backupPath, "--json")
	if !errors.Is(err, nodedb.ErrBackupCorrupt) {
		t.Fatalf("verify of a tampered backup error = %v, want ErrBackupCorrupt", err)
	}
}

func TestNodeDBKeyFile(t *testing.T) {
	root := t.TempDir()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	rawKeyFile := filepath.Join(root, "raw.key")
	if err := os.WriteFile(rawKeyFile, key, 0o600); err != nil {
		t.Fatalf("write raw key file: %v", err)
	}
	if _, err := runNodeDBCLI(t, "node-db", "init", "--data-dir", filepath.Join(root, "raw"), "--node-key", "0", "--key-file", rawKeyFile, "--json"); err != nil {
		t.Fatalf("init with a raw key file failed: %v", err)
	}

	base64KeyFile := filepath.Join(root, "base64.key")
	encoded := base64.StdEncoding.EncodeToString(key) + "\n"
	if err := os.WriteFile(base64KeyFile, []byte(encoded), 0o600); err != nil {
		t.Fatalf("write base64 key file: %v", err)
	}
	if _, err := runNodeDBCLI(t, "node-db", "init", "--data-dir", filepath.Join(root, "base64"), "--node-key", "0", "--key-file", base64KeyFile, "--json"); err != nil {
		t.Fatalf("init with a base64 key file failed: %v", err)
	}

	insecureKeyFile := filepath.Join(root, "insecure.key")
	if err := os.WriteFile(insecureKeyFile, key, 0o600); err != nil {
		t.Fatalf("write insecure key file: %v", err)
	}
	if err := os.Chmod(insecureKeyFile, 0o644); err != nil {
		t.Fatalf("chmod insecure key file: %v", err)
	}
	_, err := runNodeDBCLI(t, "node-db", "init", "--data-dir", filepath.Join(root, "insecure"), "--node-key", "0", "--key-file", insecureKeyFile, "--json")
	if err == nil || !strings.Contains(err.Error(), "owner-only") {
		t.Fatalf("init with a world-readable key file error = %v, want owner-only", err)
	}

	shortKeyFile := filepath.Join(root, "short.key")
	if err := os.WriteFile(shortKeyFile, []byte("too-short"), 0o600); err != nil {
		t.Fatalf("write short key file: %v", err)
	}
	_, err = runNodeDBCLI(t, "node-db", "init", "--data-dir", filepath.Join(root, "short"), "--node-key", "0", "--key-file", shortKeyFile, "--json")
	if err == nil || !strings.Contains(err.Error(), "32") {
		t.Fatalf("init with a short key file error = %v, want a 32-byte error", err)
	}
}

func TestNodeDBRequiredFlags(t *testing.T) {
	output, err := runNodeDBCLI(t, "node-db", "init", "--data-dir", t.TempDir(), "--json")
	if err == nil {
		t.Fatalf("init without --node-key succeeded: %s", output)
	}
	if !strings.Contains(err.Error(), "node-key") {
		t.Fatalf("init without --node-key error = %v, want a node-key error", err)
	}
	output, err = runNodeDBCLI(t, "node-db", "backup", "--data-dir", t.TempDir(), "--node-key", "0", "--json")
	if err == nil {
		t.Fatalf("backup without --out succeeded: %s", output)
	}
	if !strings.Contains(err.Error(), "out") {
		t.Fatalf("backup without --out error = %v, want an out error", err)
	}
}
