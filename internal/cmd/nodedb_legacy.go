package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/legacy"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/legacy/archive"
	"github.com/0xJacky/Nginx-UI/internal/version"
	"github.com/urfave/cli/v3"
	"gorm.io/gorm"
)

// Flag names of the legacy migration commands. They are constants because
// scripts and the operations documentation depend on the exact spelling.
const (
	nodeDBLegacyFlagConfig      = "config"
	nodeDBLegacyFlagDatabase    = "database"
	nodeDBLegacyFlagWithSecrets = "with-secrets"
	nodeDBLegacyFlagIncludeLoc  = "include-local"
	nodeDBLegacyFlagIn          = "in"
)

// legacyNodeDBCommands returns the migration commands of the node-db group:
// export from the controller database, import into one node database and verify
// an import.
func legacyNodeDBCommands() []*cli.Command {
	return []*cli.Command{
		{
			Name:   "export",
			Usage:  "Export legacy controller rows into a node-db-export/v1 archive",
			Action: nodeDBLegacyExportAction,
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:      nodeDBFlagOut,
					Usage:     "archive FILE to write; it is created with mode 0600 and never overwritten",
					Required:  true,
					TakesFile: true,
				},
				&cli.StringFlag{
					Name:      nodeDBLegacyFlagConfig,
					Usage:     "controller configuration PATH (app.ini); required for --with-secrets",
					TakesFile: true,
				},
				&cli.StringFlag{
					Name:      nodeDBLegacyFlagDatabase,
					Usage:     "controller SQLite database PATH, opened read-only for a metadata-only export",
					TakesFile: true,
				},
				&cli.StringFlag{
					Name:    nodeDBFlagNodeKey,
					Aliases: []string{nodeDBFlagNodeKeyAlias},
					Usage:   "target node KEY; omitted exports the local full core (0), otherwise only records whose sync node ids contain KEY",
				},
				&cli.BoolFlag{
					Name:  nodeDBLegacyFlagWithSecrets,
					Usage: "include certificate material; requires --config so the controller resource can be decrypted",
				},
				&cli.BoolFlag{
					Name:  nodeDBLegacyFlagIncludeLoc,
					Usage: "include local-only records in a filtered export (access lists, upstream configs and records without sync node ids)",
				},
				nodeDBJSONFlag(),
			},
		},
		{
			Name:   "import",
			Usage:  "Import a node-db-export/v1 archive into one node database; re-running it is idempotent",
			Action: nodeDBLegacyImportAction,
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:      nodeDBLegacyFlagIn,
					Usage:     "archive FILE to import",
					Required:  true,
					TakesFile: true,
				},
				nodeDBDataDirFlag(),
				nodeDBNodeKeyFlag(),
				nodeDBKeyFileFlag(),
				nodeDBJSONFlag(),
			},
		},
		{
			Name:   "verify-import",
			Usage:  "Verify an imported archive against a node database; exits non-zero on any difference",
			Action: nodeDBLegacyVerifyAction,
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:      nodeDBLegacyFlagIn,
					Usage:     "archive FILE that was imported",
					Required:  true,
					TakesFile: true,
				},
				nodeDBDataDirFlag(),
				nodeDBNodeKeyFlag(),
				nodeDBJSONFlag(),
			},
		},
	}
}

// init registers the legacy migration commands on the existing node-db group.
// The registration is done here, from the legacy command file, so the lifecycle
// command file stays untouched; newNodeDBCommand still builds the lifecycle tree
// alone for the lifecycle tests.
func init() {
	NodeDBCommand.Commands = append(NodeDBCommand.Commands, legacyNodeDBCommands()...)
}

// nodeDBLegacyExportResult is the JSON payload of export.
type nodeDBLegacyExportResult struct {
	OK        bool             `json:"ok"`
	Archive   string           `json:"archive"`
	Format    string           `json:"format"`
	CreatedAt string           `json:"created_at"`
	Source    archive.Source   `json:"source"`
	Options   archive.Options  `json:"options"`
	Tables    map[string]int   `json:"tables"`
	Manifest  archive.Manifest `json:"manifest"`
	Size      int64            `json:"size"`
	SHA256    string           `json:"sha256"`
}

// nodeDBLegacyExportAction exports the legacy controller rows into an archive.
func nodeDBLegacyExportAction(ctx context.Context, command *cli.Command) error {
	out := strings.TrimSpace(command.String(nodeDBFlagOut))
	if out == "" {
		return errors.New("node-db export: --out is required")
	}
	configPath := strings.TrimSpace(command.String(nodeDBLegacyFlagConfig))
	databasePath := strings.TrimSpace(command.String(nodeDBLegacyFlagDatabase))
	if (configPath == "") == (databasePath == "") {
		return errors.New("node-db export: provide exactly one of --config or --database")
	}
	withSecrets := command.Bool(nodeDBLegacyFlagWithSecrets)
	if withSecrets && configPath == "" {
		return errors.New("node-db export: --with-secrets requires --config so the certificate resource can be decrypted")
	}
	var (
		db               *gorm.DB
		resolvedDatabase string
		err              error
	)
	if configPath != "" {
		db, resolvedDatabase, err = legacy.OpenConfigDatabase(configPath)
	} else {
		db, err = legacy.OpenDatabase(databasePath)
		if err == nil {
			resolvedDatabase, _ = filepath.Abs(databasePath)
		}
	}
	if err != nil {
		return err
	}
	defer legacy.Close(db)

	doc, err := legacy.Export(ctx, db, legacy.ExportOptions{
		NodeKey:      strings.TrimSpace(command.String(nodeDBFlagNodeKey)),
		IncludeLocal: command.Bool(nodeDBLegacyFlagIncludeLoc),
		WithSecrets:  withSecrets,
		AppVersion:   version.Version,
		Database:     resolvedDatabase,
	})
	if err != nil {
		return err
	}
	if err := archive.WriteFile(out, doc); err != nil {
		return err
	}
	absoluteOut, err := filepath.Abs(out)
	if err != nil {
		return fmt.Errorf("node-db export: resolve --out: %w", err)
	}
	digest, size, err := archive.FileSHA256(absoluteOut)
	if err != nil {
		return fmt.Errorf("node-db export: fingerprint archive: %w", err)
	}
	result := nodeDBLegacyExportResult{
		OK:        true,
		Archive:   absoluteOut,
		Format:    doc.Metadata.Format,
		CreatedAt: doc.Metadata.CreatedAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
		Source:    doc.Metadata.Source,
		Options:   doc.Metadata.Options,
		Tables:    doc.TableCounts(),
		Manifest:  doc.Manifest,
		Size:      size,
		SHA256:    digest,
	}
	if command.Bool(nodeDBFlagJSON) {
		return nodeDBWriteJSON(command, result)
	}
	writer := nodeDBWriter(command)
	fmt.Fprintln(writer, "legacy controller export written")
	fmt.Fprintf(writer, "archive: %s\n", result.Archive)
	fmt.Fprintf(writer, "format: %s\n", result.Format)
	fmt.Fprintf(writer, "created at: %s\n", result.CreatedAt)
	fmt.Fprintf(writer, "source database: %s\n", result.Source.Database)
	fmt.Fprintf(writer, "source version: %s\n", result.Source.AppVersion)
	fmt.Fprintf(writer, "target node key: %s\n", result.Source.NodeKey)
	fmt.Fprintf(writer, "with secrets: %s\n", nodeDBYesNo(result.Options.WithSecrets))
	fmt.Fprintf(writer, "size: %d bytes\n", result.Size)
	fmt.Fprintf(writer, "sha256: %s\n", result.SHA256)
	nodeDBLegacyPrintTableCounts(writer, command.Bool(nodeDBLegacyFlagWithSecrets), result.Tables)
	nodeDBLegacyPrintManifest(writer, result.Manifest)
	return nil
}

// nodeDBLegacyImportAction imports an archive into one node database.
func nodeDBLegacyImportAction(ctx context.Context, command *cli.Command) error {
	in := strings.TrimSpace(command.String(nodeDBLegacyFlagIn))
	if in == "" {
		return errors.New("node-db import: --in is required")
	}
	_, nodeKey, path, err := nodeDBTarget(command)
	if err != nil {
		return err
	}
	sealer, err := nodeDBSealer(command)
	if err != nil {
		return err
	}
	doc, err := archive.ReadFile(in)
	if err != nil {
		return err
	}
	report, importErr := archive.Import(ctx, doc, archive.ImportOptions{
		DatabasePath: path,
		NodeKey:      nodeKey,
		Sealer:       sealer,
	})
	if writeErr := nodeDBLegacyWriteReport(command, report); writeErr != nil {
		return writeErr
	}
	if importErr != nil {
		return importErr
	}
	if !report.OK {
		return fmt.Errorf("node-db import: %s", report.Error)
	}
	return nil
}

// nodeDBLegacyVerifyAction verifies an imported archive against a node database.
func nodeDBLegacyVerifyAction(ctx context.Context, command *cli.Command) error {
	in := strings.TrimSpace(command.String(nodeDBLegacyFlagIn))
	if in == "" {
		return errors.New("node-db verify-import: --in is required")
	}
	_, nodeKey, path, err := nodeDBTarget(command)
	if err != nil {
		return err
	}
	doc, err := archive.ReadFile(in)
	if err != nil {
		return err
	}
	report, verifyErr := archive.Verify(ctx, doc, archive.VerifyOptions{
		DatabasePath: path,
		NodeKey:      nodeKey,
	})
	if writeErr := nodeDBLegacyWriteReport(command, report); writeErr != nil {
		return writeErr
	}
	if verifyErr != nil {
		return verifyErr
	}
	if !report.OK {
		return fmt.Errorf("node-db verify-import: %s", report.Error)
	}
	return nil
}

// nodeDBLegacyWriteReport writes an import or verify report in the requested
// format. It never renders certificate material.
func nodeDBLegacyWriteReport(command *cli.Command, report any) error {
	if command.Bool(nodeDBFlagJSON) {
		return nodeDBWriteJSON(command, report)
	}
	writer := nodeDBWriter(command)
	switch typed := report.(type) {
	case archive.ImportReport:
		nodeDBLegacyPrintImport(writer, typed)
	case archive.VerifyReport:
		nodeDBLegacyPrintVerify(writer, typed)
	default:
		return fmt.Errorf("node-db: unsupported report type %T", report)
	}
	return nil
}

// nodeDBLegacyPrintImport writes a human-readable import report.
func nodeDBLegacyPrintImport(writer io.Writer, report archive.ImportReport) {
	fmt.Fprintln(writer, "legacy archive import")
	fmt.Fprintf(writer, "node key: %s\n", report.NodeKey)
	if report.Database != "" {
		fmt.Fprintf(writer, "database: %s\n", report.Database)
	}
	fmt.Fprintln(writer, "records:")
	nodeDBLegacyPrintTableRecords(writer, report.Tables)
	fmt.Fprintln(writer, "shards:")
	for _, module := range []string{"nginx-management", "cert-store"} {
		shard, ok := report.Shards[module]
		if !ok {
			continue
		}
		fmt.Fprintf(writer, "  %s: created=%d updated=%d skipped=%d errors=%d\n",
			module, shard.Created, shard.Updated, shard.Skipped, shard.Errors)
		if shard.Error != "" {
			fmt.Fprintf(writer, "    error: %s\n", shard.Error)
		}
	}
	nodeDBLegacyPrintMaterial(writer, report.Material)
	if report.OK {
		fmt.Fprintln(writer, "result: ok")
	} else {
		fmt.Fprintf(writer, "result: failed (%d errors)\n", report.Errors)
		if report.Error != "" {
			fmt.Fprintf(writer, "error: %s\n", report.Error)
		}
	}
}

// nodeDBLegacyPrintVerify writes a human-readable verification report.
func nodeDBLegacyPrintVerify(writer io.Writer, report archive.VerifyReport) {
	fmt.Fprintln(writer, "legacy archive verification")
	fmt.Fprintf(writer, "node key: %s\n", report.NodeKey)
	if report.Database != "" {
		fmt.Fprintf(writer, "database: %s\n", report.Database)
	}
	fmt.Fprintln(writer, "tables:")
	for _, table := range archive.TableOrder {
		diff, ok := report.Tables[table]
		if !ok {
			continue
		}
		fmt.Fprintf(writer, "  %s: %s expected=%d actual=%d\n", table, nodeDBLegacyDiff(diff.OK), diff.Expected, diff.Actual)
		fmt.Fprintf(writer, "    expected hash: %s\n", diff.ExpectedHash)
		fmt.Fprintf(writer, "    actual hash:   %s\n", diff.ActualHash)
		nodeDBLegacyPrintUIDList(writer, "missing", diff.Missing)
		nodeDBLegacyPrintUIDList(writer, "extra", diff.Extra)
		nodeDBLegacyPrintUIDList(writer, "mismatched", diff.Mismatched)
	}
	fmt.Fprintf(writer, "certificate files: checked=%d failed=%d\n", report.FilesChecked, report.FilesFailed)
	for _, file := range report.Files {
		status := file.Status
		if file.OK {
			status += " (ok)"
		}
		fmt.Fprintf(writer, "  %s %s %s: %s\n", file.UID, file.Kind, file.Path, status)
		if file.Error != "" {
			fmt.Fprintf(writer, "    %s\n", file.Error)
		}
	}
	if report.OK {
		fmt.Fprintln(writer, "result: ok")
	} else {
		fmt.Fprintln(writer, "result: differences found")
		if report.Error != "" {
			fmt.Fprintf(writer, "error: %s\n", report.Error)
		}
	}
}

// nodeDBLegacyDiff renders the table diff state as a short word.
func nodeDBLegacyDiff(ok bool) string {
	if ok {
		return "match"
	}
	return "diff"
}

// nodeDBLegacyPrintUIDList writes a non-empty uid list.
func nodeDBLegacyPrintUIDList(writer io.Writer, label string, uids []string) {
	if len(uids) == 0 {
		return
	}
	fmt.Fprintf(writer, "    %s: %s\n", label, strings.Join(uids, ", "))
}

// nodeDBLegacyPrintTableCounts writes the archive record count per table.
func nodeDBLegacyPrintTableCounts(writer io.Writer, withSecrets bool, counts map[string]int) {
	fmt.Fprintln(writer, "records:")
	for _, table := range archive.TableOrder {
		fmt.Fprintf(writer, "  %s: %d\n", table, counts[table])
	}
	if withSecrets {
		fmt.Fprintln(writer, "certificate material: included")
	} else {
		fmt.Fprintln(writer, "certificate material: metadata-only")
	}
}

// nodeDBLegacyPrintTableRecords writes the archive record count per table.
func nodeDBLegacyPrintTableRecords(writer io.Writer, tables map[string]archive.TableImport) {
	for _, table := range archive.TableOrder {
		if entry, ok := tables[table]; ok {
			fmt.Fprintf(writer, "  %s: %d\n", table, entry.Records)
		}
	}
}

// nodeDBLegacyPrintManifest writes the manifest counts and hashes.
func nodeDBLegacyPrintManifest(writer io.Writer, manifest archive.Manifest) {
	fmt.Fprintln(writer, "manifest:")
	for _, table := range archive.TableOrder {
		entry, ok := manifest.Tables[table]
		if !ok {
			continue
		}
		fmt.Fprintf(writer, "  %s: count=%d hash=%s\n", table, entry.Count, entry.Hash)
	}
}

// nodeDBLegacyPrintMaterial writes the material outcome without material bytes.
func nodeDBLegacyPrintMaterial(writer io.Writer, material archive.MaterialReport) {
	fmt.Fprintf(writer, "certificate material: included=%s imported=%d skipped=%d\n",
		nodeDBYesNo(material.Included), material.Imported, material.Skipped)
	if material.Reason != "" {
		fmt.Fprintf(writer, "  reason: %s\n", material.Reason)
	}
}
