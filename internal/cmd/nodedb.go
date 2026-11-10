package cmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/nodedbshards"
	"github.com/urfave/cli/v3"
)

// NodeDBCommand is the "node-db" command group. It exposes the lifecycle of the
// per-node database described in docs/guide/node-db-migration-plan.md and
// docs/guide/node-db-operations.md: initialize, migrate, inspect, back up,
// verify and restore one node database without starting the server.
//
// Every subcommand is non-interactive, takes explicit paths and writes either
// human-readable text or JSON (--json), so it works the same inside a container
// and over ssh.
var NodeDBCommand = newNodeDBCommand()

// Flag names of the node-db command group. They are constants because
// scripts/node-db/node-db-smoke.sh and the operations documentation depend on
// the exact spelling.
const (
	nodeDBFlagDataDir          = "data-dir"
	nodeDBFlagNodeKey          = "node-key"
	nodeDBFlagNodeKeyAlias     = "node"
	nodeDBFlagKeyFile          = "key-file"
	nodeDBFlagOut              = "out"
	nodeDBFlagBackup           = "backup"
	nodeDBFlagAllowLiveJournal = "allow-live-journal"
	nodeDBFlagJSON             = "json"
)

// newNodeDBCommand builds the node-db command group. It returns a new tree on
// every call so tests can run independent command instances; the package-level
// NodeDBCommand is the single instance registered on the application.
func newNodeDBCommand() *cli.Command {
	return &cli.Command{
		Name:  "node-db",
		Usage: "Manage the per-node database: init, migrate, status, backup, restore, verify",
		Commands: []*cli.Command{
			{
				Name:   "init",
				Usage:  "Create the node database and apply every registered migration; fails when the database already exists",
				Action: nodeDBInitAction,
				Flags:  nodeDBOpenFlags(),
			},
			{
				Name:   "migrate",
				Usage:  "Create the node database when absent and apply every pending migration",
				Action: nodeDBMigrateAction,
				Flags:  nodeDBOpenFlags(),
			},
			{
				Name:   "status",
				Usage:  "Print the path, node key, format version, schema versions, integrity and size",
				Action: nodeDBStatusAction,
				Flags:  nodeDBOpenFlags(),
			},
			{
				Name:   "backup",
				Usage:  "Write a consistent snapshot of the node database and its manifest",
				Action: nodeDBBackupAction,
				Flags: append(nodeDBOpenFlags(),
					&cli.StringFlag{
						Name:     nodeDBFlagOut,
						Usage:    "backup destination `FILE`; the manifest is written next to it as FILE.manifest.json",
						Required: true,
					},
				),
			},
			{
				Name:   "restore",
				Usage:  "Replace the node database with a verified backup",
				Action: nodeDBRestoreAction,
				Flags: []cli.Flag{
					nodeDBDataDirFlag(),
					nodeDBNodeKeyFlag(),
					nodeDBKeyFileFlag(),
					&cli.StringFlag{
						Name:     nodeDBFlagBackup,
						Usage:    "backup `FILE` to restore",
						Required: true,
					},
					&cli.BoolFlag{
						Name:  nodeDBFlagAllowLiveJournal,
						Usage: "replace a destination that has a non-empty -wal or -journal sidecar; stop every writer first",
					},
					nodeDBJSONFlag(),
				},
			},
			{
				Name:   "verify",
				Usage:  "Verify a backup manifest, its SHA-256 and its integrity; also check the live database when --data-dir and --node-key are given",
				Action: nodeDBVerifyAction,
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:     nodeDBFlagBackup,
						Usage:    "backup `FILE` to verify",
						Required: true,
					},
					&cli.StringFlag{
						Name:  nodeDBFlagDataDir,
						Usage: "optional data directory `PATH`; together with --node-key it also integrity-checks the live database",
					},
					nodeDBNodeKeyFlagOptional(),
					nodeDBKeyFileFlag(),
					nodeDBJSONFlag(),
				},
			},
		},
	}
}

// nodeDBDataDirFlag returns the required data directory flag. The data directory
// is the parent of node-db/<node-key>/node.db.
func nodeDBDataDirFlag() cli.Flag {
	return &cli.StringFlag{
		Name:      nodeDBFlagDataDir,
		Usage:     "data directory `PATH` that contains node-db/<node-key>/node.db",
		Required:  true,
		TakesFile: true,
	}
}

// nodeDBNodeKeyFlag returns the required node key flag. --node is accepted as an
// alias because the operations documentation and older scripts use it.
func nodeDBNodeKeyFlag() cli.Flag {
	return &cli.StringFlag{
		Name:     nodeDBFlagNodeKey,
		Aliases:  []string{nodeDBFlagNodeKeyAlias},
		Usage:    "node `KEY` that owns the database; use the controller node id or 0 for the local full core",
		Required: true,
	}
}

// nodeDBNodeKeyFlagOptional returns the node key flag without Required, for
// verify where the live database check is opt-in.
func nodeDBNodeKeyFlagOptional() cli.Flag {
	return &cli.StringFlag{
		Name:    nodeDBFlagNodeKey,
		Aliases: []string{nodeDBFlagNodeKeyAlias},
		Usage:   "optional node `KEY`; together with --data-dir it also integrity-checks the live database",
	}
}

// nodeDBKeyFileFlag returns the optional sealer key file flag.
func nodeDBKeyFileFlag() cli.Flag {
	return &cli.StringFlag{
		Name:      nodeDBFlagKeyFile,
		Usage:     "sealer key `FILE` holding 32 raw bytes or a base64-encoded 32-byte key; must be mode 0600",
		TakesFile: true,
	}
}

// nodeDBJSONFlag returns the output format flag.
func nodeDBJSONFlag() cli.Flag {
	return &cli.BoolFlag{
		Name:  nodeDBFlagJSON,
		Usage: "print the result as JSON",
	}
}

// nodeDBOpenFlags returns the flags shared by the subcommands that open the
// database.
func nodeDBOpenFlags() []cli.Flag {
	return []cli.Flag{
		nodeDBDataDirFlag(),
		nodeDBNodeKeyFlag(),
		nodeDBKeyFileFlag(),
		nodeDBJSONFlag(),
	}
}

// nodeDBAppliedMigration is the CLI/JSON view of one applied migration.
type nodeDBAppliedMigration struct {
	Module    string `json:"module"`
	Version   int64  `json:"version"`
	Name      string `json:"name"`
	Checksum  string `json:"checksum"`
	AppliedAt string `json:"applied_at"`
}

// nodeDBStatus is the JSON payload of init, migrate and status. It is also the
// human-readable view of those commands.
type nodeDBStatus struct {
	OK            bool                     `json:"ok"`
	Path          string                   `json:"path"`
	NodeKey       string                   `json:"node_key"`
	FormatVersion string                   `json:"format_version"`
	Created       *bool                    `json:"created,omitempty"`
	Size          int64                    `json:"size"`
	Integrity     string                   `json:"integrity"`
	Modules       map[string]int64         `json:"modules"`
	Migrations    []nodeDBAppliedMigration `json:"migrations"`
	Applied       []nodeDBAppliedMigration `json:"applied"`
}

// nodeDBBackupResult is the JSON payload of backup.
type nodeDBBackupResult struct {
	OK           bool                  `json:"ok"`
	Path         string                `json:"path"`
	NodeKey      string                `json:"node_key"`
	Backup       string                `json:"backup"`
	ManifestPath string                `json:"manifest_path"`
	Manifest     nodedb.BackupManifest `json:"manifest"`
}

// nodeDBVerifyResult is the JSON payload of verify.
type nodeDBVerifyResult struct {
	OK            bool                  `json:"ok"`
	Backup        string                `json:"backup"`
	ManifestPath  string                `json:"manifest_path"`
	Manifest      nodedb.BackupManifest `json:"manifest"`
	LiveChecked   bool                  `json:"live_checked"`
	LivePath      string                `json:"live_path,omitempty"`
	LiveIntegrity string                `json:"live_integrity,omitempty"`
}

// nodeDBRestoreResult is the JSON payload of restore.
type nodeDBRestoreResult struct {
	OK            bool                  `json:"ok"`
	Backup        string                `json:"backup"`
	Path          string                `json:"path"`
	NodeKey       string                `json:"node_key"`
	FormatVersion string                `json:"format_version"`
	Size          int64                 `json:"size"`
	Integrity     string                `json:"integrity"`
	Modules       map[string]int64      `json:"modules"`
	Manifest      nodedb.BackupManifest `json:"manifest"`
}

// nodeDBInitAction creates a new node database. It fails when the database file
// already exists so the command cannot silently adopt or overwrite a database.
func nodeDBInitAction(ctx context.Context, command *cli.Command) error {
	_, nodeKey, path, err := nodeDBTarget(command)
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(path); statErr == nil {
		return fmt.Errorf("node-db: database already exists: %s", path)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("node-db: inspect database: %w", statErr)
	}
	db, err := nodeDBOpenNew(ctx, command, nodeKey, path)
	if err != nil {
		return err
	}
	defer db.Close()
	report, err := db.Migrate(ctx)
	if err != nil {
		return err
	}
	status, err := nodeDBCollectStatus(ctx, db)
	if err != nil {
		return err
	}
	created := true
	status.Created = &created
	status.Applied = nodeDBAppliedMigrations(report.Applied)
	return nodeDBFinishStatus(command, "node database initialized", status)
}

// nodeDBMigrateAction creates the node database when it is absent and applies
// every pending registered migration. It is idempotent.
func nodeDBMigrateAction(ctx context.Context, command *cli.Command) error {
	_, nodeKey, path, err := nodeDBTarget(command)
	if err != nil {
		return err
	}
	created := false
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		created = true
	} else if statErr != nil {
		return fmt.Errorf("node-db: inspect database: %w", statErr)
	}
	db, err := nodeDBOpenNew(ctx, command, nodeKey, path)
	if err != nil {
		return err
	}
	defer db.Close()
	report, err := db.Migrate(ctx)
	if err != nil {
		return err
	}
	status, err := nodeDBCollectStatus(ctx, db)
	if err != nil {
		return err
	}
	status.Created = &created
	status.Applied = nodeDBAppliedMigrations(report.Applied)
	heading := "node database migrated"
	if created {
		heading = "node database created and migrated"
	}
	return nodeDBFinishStatus(command, heading, status)
}

// nodeDBStatusAction prints the current state of an existing node database. It
// opens the database read-only and never creates or changes it.
func nodeDBStatusAction(ctx context.Context, command *cli.Command) error {
	db, err := nodeDBOpen(ctx, command, true)
	if err != nil {
		return err
	}
	defer db.Close()
	status, err := nodeDBCollectStatus(ctx, db)
	if err != nil {
		return err
	}
	return nodeDBFinishStatus(command, "node database status", status)
}

// nodeDBBackupAction writes a snapshot of an existing node database together
// with its manifest.
func nodeDBBackupAction(ctx context.Context, command *cli.Command) error {
	db, err := nodeDBOpen(ctx, command, false)
	if err != nil {
		return err
	}
	defer db.Close()
	out := strings.TrimSpace(command.String(nodeDBFlagOut))
	if out == "" {
		return errors.New("node-db: --out is required")
	}
	absolute, err := filepath.Abs(out)
	if err != nil {
		return fmt.Errorf("node-db: resolve --out: %w", err)
	}
	manifest, err := db.Backup(ctx, absolute)
	if err != nil {
		return err
	}
	result := nodeDBBackupResult{
		OK:           true,
		Path:         db.Path(),
		NodeKey:      db.NodeKey(),
		Backup:       absolute,
		ManifestPath: nodedb.ManifestPath(absolute),
		Manifest:     manifest,
	}
	if command.Bool(nodeDBFlagJSON) {
		return nodeDBWriteJSON(command, result)
	}
	writer := nodeDBWriter(command)
	fmt.Fprintln(writer, "node database backup created")
	fmt.Fprintf(writer, "database: %s\n", result.Path)
	fmt.Fprintf(writer, "node key: %s\n", result.NodeKey)
	fmt.Fprintf(writer, "backup: %s\n", result.Backup)
	fmt.Fprintf(writer, "manifest: %s\n", result.ManifestPath)
	fmt.Fprintf(writer, "size: %d bytes\n", manifest.Size)
	fmt.Fprintf(writer, "sha256: %s\n", manifest.SHA256)
	fmt.Fprintf(writer, "created at: %s\n", manifest.CreatedAt)
	nodeDBPrintModules(writer, manifest.Modules, "modules")
	return nil
}

// nodeDBVerifyAction verifies a backup. When --data-dir and --node-key are given
// it also opens the live database read-only and runs a full integrity check.
func nodeDBVerifyAction(ctx context.Context, command *cli.Command) error {
	backup := strings.TrimSpace(command.String(nodeDBFlagBackup))
	if backup == "" {
		return errors.New("node-db: --backup is required")
	}
	if _, err := nodeDBSealer(command); err != nil {
		return err
	}
	absolute, err := filepath.Abs(backup)
	if err != nil {
		return fmt.Errorf("node-db: resolve --backup: %w", err)
	}
	manifest, err := nodedb.VerifyBackup(ctx, absolute)
	if err != nil {
		return err
	}
	result := nodeDBVerifyResult{
		OK:           true,
		Backup:       absolute,
		ManifestPath: nodedb.ManifestPath(absolute),
		Manifest:     manifest,
	}
	dataDir := strings.TrimSpace(command.String(nodeDBFlagDataDir))
	nodeKey := strings.TrimSpace(command.String(nodeDBFlagNodeKey))
	if (dataDir == "") != (nodeKey == "") {
		return errors.New("node-db: --data-dir and --node-key must be provided together to check the live database")
	}
	var liveErr error
	if dataDir != "" {
		if manifest.NodeKey != nodeKey {
			return fmt.Errorf("node-db: backup belongs to node %q, not %q", manifest.NodeKey, nodeKey)
		}
		db, openErr := nodeDBOpen(ctx, command, true)
		if openErr != nil {
			return openErr
		}
		defer db.Close()
		result.LiveChecked = true
		result.LivePath = db.Path()
		result.LiveIntegrity = "ok"
		if integrityErr := db.IntegrityCheck(ctx); integrityErr != nil {
			result.LiveIntegrity = integrityErr.Error()
			liveErr = integrityErr
		}
	}
	if command.Bool(nodeDBFlagJSON) {
		if err := nodeDBWriteJSON(command, result); err != nil {
			return err
		}
	} else {
		writer := nodeDBWriter(command)
		fmt.Fprintln(writer, "node database backup verified")
		fmt.Fprintf(writer, "backup: %s\n", result.Backup)
		fmt.Fprintf(writer, "manifest: %s\n", result.ManifestPath)
		fmt.Fprintf(writer, "node key: %s\n", manifest.NodeKey)
		fmt.Fprintf(writer, "created at: %s\n", manifest.CreatedAt)
		fmt.Fprintf(writer, "size: %d bytes\n", manifest.Size)
		fmt.Fprintf(writer, "sha256: %s\n", manifest.SHA256)
		nodeDBPrintModules(writer, manifest.Modules, "modules")
		if result.LiveChecked {
			fmt.Fprintf(writer, "live database: %s\n", result.LivePath)
			fmt.Fprintf(writer, "live integrity: %s\n", result.LiveIntegrity)
		}
	}
	return liveErr
}

// nodeDBRestoreAction replaces the node database with a verified backup and then
// opens the restored database read-only to check its integrity.
func nodeDBRestoreAction(ctx context.Context, command *cli.Command) error {
	_, nodeKey, path, err := nodeDBTarget(command)
	if err != nil {
		return err
	}
	backup := strings.TrimSpace(command.String(nodeDBFlagBackup))
	if backup == "" {
		return errors.New("node-db: --backup is required")
	}
	if _, err := nodeDBSealer(command); err != nil {
		return err
	}
	absolute, err := filepath.Abs(backup)
	if err != nil {
		return fmt.Errorf("node-db: resolve --backup: %w", err)
	}
	manifest, err := nodedb.VerifyBackup(ctx, absolute)
	if err != nil {
		return err
	}
	if manifest.NodeKey != nodeKey {
		return fmt.Errorf("node-db: backup belongs to node %q, not %q; restore it with the matching --node-key", manifest.NodeKey, nodeKey)
	}
	options := nodedb.RestoreOptions{AllowLiveJournal: command.Bool(nodeDBFlagAllowLiveJournal)}
	if err := nodedb.RestoreWithOptions(absolute, path, options); err != nil {
		return err
	}
	db, err := nodedb.Open(ctx, nodedb.Config{Path: path, NodeKey: nodeKey, ReadOnly: true})
	if err != nil {
		return fmt.Errorf("node-db: restore completed but the restored database cannot be opened: %w", err)
	}
	defer db.Close()
	status, err := nodeDBCollectStatus(ctx, db)
	if err != nil {
		return err
	}
	result := nodeDBRestoreResult{
		OK:            status.OK,
		Backup:        absolute,
		Path:          status.Path,
		NodeKey:       status.NodeKey,
		FormatVersion: status.FormatVersion,
		Size:          status.Size,
		Integrity:     status.Integrity,
		Modules:       status.Modules,
		Manifest:      manifest,
	}
	if command.Bool(nodeDBFlagJSON) {
		if err := nodeDBWriteJSON(command, result); err != nil {
			return err
		}
	} else {
		writer := nodeDBWriter(command)
		fmt.Fprintln(writer, "node database restored")
		fmt.Fprintf(writer, "backup: %s\n", result.Backup)
		fmt.Fprintf(writer, "database: %s\n", result.Path)
		fmt.Fprintf(writer, "node key: %s\n", result.NodeKey)
		fmt.Fprintf(writer, "format version: %s\n", result.FormatVersion)
		fmt.Fprintf(writer, "size: %d bytes\n", result.Size)
		fmt.Fprintf(writer, "integrity: %s\n", result.Integrity)
		nodeDBPrintModules(writer, result.Modules, "modules")
	}
	if !status.OK {
		return errors.New(status.Integrity)
	}
	return nil
}

// nodeDBTarget resolves and validates the data directory and node key of the
// command and derives the node database path.
func nodeDBTarget(command *cli.Command) (dataDir, nodeKey, path string, err error) {
	dataDir = strings.TrimSpace(command.String(nodeDBFlagDataDir))
	if dataDir == "" {
		return "", "", "", errors.New("node-db: --data-dir is required")
	}
	nodeKey = strings.TrimSpace(command.String(nodeDBFlagNodeKey))
	if nodeKey == "" {
		return "", "", "", errors.New("node-db: --node-key is required")
	}
	absolute, err := filepath.Abs(dataDir)
	if err != nil {
		return "", "", "", fmt.Errorf("node-db: resolve --data-dir: %w", err)
	}
	return absolute, nodeKey, nodedb.CorePath(absolute, nodeKey), nil
}

// nodeDBOpen opens the node database described by the command flags. readOnly
// opens the database without creating or changing it; the write path registers
// every shard migration so the caller can apply them.
func nodeDBOpen(ctx context.Context, command *cli.Command, readOnly bool) (*nodedb.DB, error) {
	_, nodeKey, path, err := nodeDBTarget(command)
	if err != nil {
		return nil, err
	}
	sealer, err := nodeDBSealer(command)
	if err != nil {
		return nil, err
	}
	db, err := nodedb.Open(ctx, nodedb.Config{
		Path:     path,
		NodeKey:  nodeKey,
		Sealer:   sealer,
		ReadOnly: readOnly,
	})
	if err != nil {
		return nil, err
	}
	if !readOnly {
		if err := nodedbshards.Register(db); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return db, nil
}

// nodeDBOpenNew opens a node database for a caller that already resolved the
// path. It is the write path of init and migrate; the database file may be
// created by Open.
func nodeDBOpenNew(ctx context.Context, command *cli.Command, nodeKey, path string) (*nodedb.DB, error) {
	sealer, err := nodeDBSealer(command)
	if err != nil {
		return nil, err
	}
	db, err := nodedb.Open(ctx, nodedb.Config{Path: path, NodeKey: nodeKey, Sealer: sealer})
	if err != nil {
		return nil, err
	}
	if err := nodedbshards.Register(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// nodeDBSealer builds the optional sealer from --key-file.
func nodeDBSealer(command *cli.Command) (nodedb.Sealer, error) {
	path := strings.TrimSpace(command.String(nodeDBFlagKeyFile))
	if path == "" {
		return nil, nil
	}
	key, err := nodeDBReadKeyFile(path)
	if err != nil {
		return nil, err
	}
	return nodedb.NewAESSealer(key)
}

// nodeDBReadKeyFile reads a key file that must be owner-only. It accepts 32 raw
// bytes or a base64-encoded 32-byte key.
func nodeDBReadKeyFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("node-db: inspect key file: %w", err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("node-db: key file %s is a directory", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("node-db: key file %s must be owner-only (chmod 600); found mode %04o", path, info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("node-db: read key file: %w", err)
	}
	return nodeDBDecodeKey(data, "key file "+path)
}

// nodeDBDecodeKey decodes a 32-byte AES key from raw bytes or standard/base64url
// text.
func nodeDBDecodeKey(raw []byte, source string) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 32 {
		return trimmed, nil
	}
	text := string(trimmed)
	for _, encoding := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if decoded, err := encoding.DecodeString(text); err == nil && len(decoded) == 32 {
			return decoded, nil
		}
	}
	return nil, fmt.Errorf("node-db: %s must hold 32 raw bytes or a base64-encoded 32-byte key", source)
}

// nodeDBCollectStatus reads the state of an open node database, including a full
// integrity check. OK is false when the integrity check fails; callers print the
// status and then return an error.
func nodeDBCollectStatus(ctx context.Context, db *nodedb.DB) (nodeDBStatus, error) {
	status := nodeDBStatus{
		OK:            true,
		Path:          db.Path(),
		NodeKey:       db.NodeKey(),
		FormatVersion: nodedb.FormatVersion,
		Integrity:     "ok",
		Modules:       map[string]int64{},
		Migrations:    []nodeDBAppliedMigration{},
		Applied:       []nodeDBAppliedMigration{},
	}
	info, err := os.Stat(db.Path())
	if err != nil {
		return status, fmt.Errorf("node-db: inspect database file: %w", err)
	}
	status.Size = info.Size()
	applied, err := db.AppliedMigrations(ctx)
	if err != nil {
		return status, err
	}
	status.Migrations = nodeDBAppliedMigrations(applied)
	for _, migration := range applied {
		if migration.Version > status.Modules[migration.Module] {
			status.Modules[migration.Module] = migration.Version
		}
	}
	for _, module := range nodedbshards.Modules() {
		if _, ok := status.Modules[module]; !ok {
			status.Modules[module] = 0
		}
	}
	if err := db.IntegrityCheck(ctx); err != nil {
		status.Integrity = err.Error()
		status.OK = false
	}
	return status, nil
}

// nodeDBAppliedMigrations converts ledger rows to the output shape.
func nodeDBAppliedMigrations(applied []nodedb.AppliedMigration) []nodeDBAppliedMigration {
	converted := make([]nodeDBAppliedMigration, 0, len(applied))
	for _, migration := range applied {
		converted = append(converted, nodeDBAppliedMigration{
			Module:    migration.Module,
			Version:   migration.Version,
			Name:      migration.Name,
			Checksum:  migration.Checksum,
			AppliedAt: migration.AppliedAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
		})
	}
	return converted
}

// nodeDBFinishStatus writes the status in the requested format and returns an
// error when the integrity check failed.
func nodeDBFinishStatus(command *cli.Command, heading string, status nodeDBStatus) error {
	if command.Bool(nodeDBFlagJSON) {
		if err := nodeDBWriteJSON(command, status); err != nil {
			return err
		}
	} else {
		writer := nodeDBWriter(command)
		fmt.Fprintln(writer, heading)
		fmt.Fprintf(writer, "path: %s\n", status.Path)
		fmt.Fprintf(writer, "node key: %s\n", status.NodeKey)
		fmt.Fprintf(writer, "format version: %s\n", status.FormatVersion)
		if status.Created != nil {
			fmt.Fprintf(writer, "created: %s\n", nodeDBYesNo(*status.Created))
		}
		fmt.Fprintf(writer, "size: %d bytes\n", status.Size)
		fmt.Fprintf(writer, "integrity: %s\n", status.Integrity)
		nodeDBPrintModules(writer, status.Modules, "modules")
		if len(status.Applied) > 0 {
			fmt.Fprintln(writer, "applied migrations:")
			for _, migration := range status.Applied {
				fmt.Fprintf(writer, "  %s v%d %s\n", migration.Module, migration.Version, migration.Name)
			}
		}
		fmt.Fprintln(writer, "migrations:")
		if len(status.Migrations) == 0 {
			fmt.Fprintln(writer, "  (none)")
		}
		for _, migration := range status.Migrations {
			fmt.Fprintf(writer, "  %s v%d %s applied_at=%s\n", migration.Module, migration.Version, migration.Name, migration.AppliedAt)
		}
	}
	if !status.OK {
		return errors.New(status.Integrity)
	}
	return nil
}

// nodeDBPrintModules writes a module -> version map with sorted keys.
func nodeDBPrintModules(writer io.Writer, modules map[string]int64, label string) {
	fmt.Fprintf(writer, "%s:\n", label)
	if len(modules) == 0 {
		fmt.Fprintln(writer, "  (none)")
		return
	}
	names := make([]string, 0, len(modules))
	for module := range modules {
		names = append(names, module)
	}
	sort.Strings(names)
	for _, module := range names {
		fmt.Fprintf(writer, "  %s: %d\n", module, modules[module])
	}
}

// nodeDBWriter returns the writer of the command, falling back to stdout when the
// command was not built by the CLI.
func nodeDBWriter(command *cli.Command) io.Writer {
	if command != nil && command.Writer != nil {
		return command.Writer
	}
	return os.Stdout
}

// nodeDBWriteJSON writes value as indented JSON to the command writer.
func nodeDBWriteJSON(command *cli.Command, value any) error {
	encoder := json.NewEncoder(nodeDBWriter(command))
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return fmt.Errorf("node-db: encode result: %w", err)
	}
	return nil
}

// nodeDBYesNo renders a boolean for human-readable output.
func nodeDBYesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}
