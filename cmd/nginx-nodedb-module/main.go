// Command nginx-nodedb-module owns the node database lifecycle capability: it
// creates, migrates, reports, backs up, verifies and restores the per-node
// database described in docs/guide/node-db-migration-plan.md. The legacy import
// and verification actions (nginx.import, nginx.verify, certs.import,
// certs.verify) consume a node-db-export/v1 archive; they live in
// actions_legacy.go.
//
// The binary follows the node module protocol used by the other node artifacts:
// JSON-lines requests on stdin and JSON-lines responses on stdout. It serves a
// single request and exits unless NGINX_UI_MODULE_WORKER=1, in which case it
// keeps serving until stdin closes. Every failure is reported as
// {"ok":false,"error":"..."} and never panics.
package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/nodedbshards"
)

// Environment variables that identify the node database and its optional
// sealer key.
const (
	envNodeDBRoot = "NGINX_UI_NODE_DB_ROOT"
	envNodeKey    = "NGINX_UI_NODE_KEY"
	envNodeDBKey  = "NGINX_UI_NODE_DB_KEY"
)

// request is one JSON-lines request from the module host.
type request struct {
	// Action is the capability action, for example "db.status".
	Action string `json:"action"`
	// Params carries action-specific parameters.
	Params map[string]any `json:"params"`
}

// migrationPayload is one applied migration in a response.
type migrationPayload struct {
	Module    string `json:"module"`
	Version   int64  `json:"version"`
	Name      string `json:"name"`
	Checksum  string `json:"checksum"`
	AppliedAt string `json:"applied_at"`
}

// migratePayload is the response of db.init and db.migrate.
type migratePayload struct {
	OK            bool               `json:"ok"`
	Path          string             `json:"path"`
	NodeKey       string             `json:"node_key"`
	FormatVersion string             `json:"format_version"`
	Created       bool               `json:"created"`
	Applied       []migrationPayload `json:"applied"`
	Modules       map[string]int64   `json:"modules"`
}

// statusPayload is the response of db.status.
type statusPayload struct {
	OK            bool               `json:"ok"`
	Path          string             `json:"path"`
	NodeKey       string             `json:"node_key"`
	FormatVersion string             `json:"format_version"`
	Size          int64              `json:"size"`
	Integrity     string             `json:"integrity"`
	Modules       map[string]int64   `json:"modules"`
	Migrations    []migrationPayload `json:"migrations"`
}

// backupPayload is the response of db.backup and db.verify.
type backupPayload struct {
	OK           bool                  `json:"ok"`
	Backup       string                `json:"backup"`
	ManifestPath string                `json:"manifest_path"`
	Manifest     nodedb.BackupManifest `json:"manifest"`
}

// restorePayload is the response of db.restore.
type restorePayload struct {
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

// main serves the module protocol until stdin closes or, in one-shot mode,
// until the first response has been written.
func main() {
	if err := run(os.Stdin, os.Stdout, os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run serves the JSON-lines protocol. Worker mode keeps reading requests until
// stdin closes; one-shot mode serves exactly one request and returns. The
// getenv function is injected so tests can control the environment.
func run(stdin io.Reader, stdout io.Writer, getenv func(string) string) error {
	scanner := bufio.NewScanner(stdin)
	scanner.Buffer(make([]byte, 64<<10), 32<<20)
	worker := getenv("NGINX_UI_MODULE_WORKER") == "1"
	encoder := json.NewEncoder(stdout)
	for scanner.Scan() {
		var req request
		var response any
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			response = failure("invalid request: " + err.Error())
		} else {
			response = handle(context.Background(), req, getenv)
		}
		if err := encoder.Encode(response); err != nil {
			return err
		}
		if !worker {
			return nil
		}
	}
	return scanner.Err()
}

// handle dispatches one request. A panic is converted into an error response so
// the module host always receives JSON.
func handle(ctx context.Context, req request, getenv func(string) string) (response any) {
	defer func() {
		if recovered := recover(); recovered != nil {
			response = failure(fmt.Sprintf("internal error: %v", recovered))
		}
	}()
	switch req.Action {
	case "db.status":
		return actionStatus(ctx, getenv)
	case "db.init":
		return actionInit(ctx, getenv)
	case "db.migrate":
		return actionMigrate(ctx, getenv)
	case "db.backup":
		return actionBackup(ctx, req.Params, getenv)
	case "db.verify":
		return actionVerify(ctx, req.Params)
	case "db.restore":
		return actionRestore(ctx, req.Params, getenv)
	case "nginx.import":
		return actionNginxImport(ctx, req.Params, getenv)
	case "nginx.verify":
		return actionNginxVerify(ctx, req.Params, getenv)
	case "certs.import":
		return actionCertsImport(ctx, req.Params, getenv)
	case "certs.verify":
		return actionCertsVerify(ctx, req.Params, getenv)
	default:
		return failure("unsupported action " + req.Action)
	}
}

// actionStatus reports the current state of an existing node database. It opens
// the database read-only and never creates or changes it.
func actionStatus(ctx context.Context, getenv func(string) string) any {
	db, _, err := openNodeDB(ctx, getenv, true)
	if err != nil {
		return failure(err.Error())
	}
	defer db.Close()
	info, err := os.Stat(db.Path())
	if err != nil {
		return failure(err.Error())
	}
	applied, err := db.AppliedMigrations(ctx)
	if err != nil {
		return failure(err.Error())
	}
	modules, err := nodeDBModules(ctx, db)
	if err != nil {
		return failure(err.Error())
	}
	integrity := "ok"
	if err := db.IntegrityCheck(ctx); err != nil {
		return map[string]any{
			"ok":             false,
			"error":          err.Error(),
			"path":           db.Path(),
			"node_key":       db.NodeKey(),
			"format_version": nodedb.FormatVersion,
			"size":           info.Size(),
			"integrity":      err.Error(),
			"modules":        modules,
		}
	}
	return statusPayload{
		OK:            true,
		Path:          db.Path(),
		NodeKey:       db.NodeKey(),
		FormatVersion: nodedb.FormatVersion,
		Size:          info.Size(),
		Integrity:     integrity,
		Modules:       modules,
		Migrations:    migrationsFrom(applied),
	}
}

// actionInit creates a new node database and applies every registered shard
// migration. It refuses to adopt an existing database.
func actionInit(ctx context.Context, getenv func(string) string) any {
	_, nodeKey, path, sealer, err := nodeDBEnv(getenv)
	if err != nil {
		return failure(err.Error())
	}
	if _, statErr := os.Stat(path); statErr == nil {
		return failure("node database already exists: " + path)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return failure(statErr.Error())
	}
	db, err := nodedb.Open(ctx, nodedb.Config{Path: path, NodeKey: nodeKey, Sealer: sealer})
	if err != nil {
		return failure(err.Error())
	}
	defer db.Close()
	if err := nodedbshards.Register(db); err != nil {
		return failure(err.Error())
	}
	report, err := db.Migrate(ctx)
	if err != nil {
		return failure(err.Error())
	}
	return migrateResponse(ctx, db, true, report)
}

// actionMigrate creates the node database when it is absent and applies every
// pending registered shard migration. It is idempotent.
func actionMigrate(ctx context.Context, getenv func(string) string) any {
	_, nodeKey, path, sealer, err := nodeDBEnv(getenv)
	if err != nil {
		return failure(err.Error())
	}
	created := false
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		created = true
	} else if statErr != nil {
		return failure(statErr.Error())
	}
	db, err := nodedb.Open(ctx, nodedb.Config{Path: path, NodeKey: nodeKey, Sealer: sealer})
	if err != nil {
		return failure(err.Error())
	}
	defer db.Close()
	if err := nodedbshards.Register(db); err != nil {
		return failure(err.Error())
	}
	report, err := db.Migrate(ctx)
	if err != nil {
		return failure(err.Error())
	}
	return migrateResponse(ctx, db, created, report)
}

// actionBackup writes a snapshot of an existing node database. The destination
// is params.out; the manifest is written next to it.
func actionBackup(ctx context.Context, params map[string]any, getenv func(string) string) any {
	out := strings.TrimSpace(stringParam(params, "out"))
	if out == "" {
		return failure("params.out is required")
	}
	_, _, path, _, err := nodeDBEnv(getenv)
	if err != nil {
		return failure(err.Error())
	}
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		return failure("node database does not exist: " + path + "; run db.init first")
	} else if statErr != nil {
		return failure(statErr.Error())
	}
	db, _, err := openNodeDB(ctx, getenv, false)
	if err != nil {
		return failure(err.Error())
	}
	defer db.Close()
	manifest, err := db.Backup(ctx, out)
	if err != nil {
		return failure(err.Error())
	}
	absolute, err := filepath.Abs(out)
	if err != nil {
		absolute = out
	}
	return backupPayload{
		OK:           true,
		Backup:       absolute,
		ManifestPath: nodedb.ManifestPath(absolute),
		Manifest:     manifest,
	}
}

// actionVerify verifies a backup. The source is params.backup.
func actionVerify(ctx context.Context, params map[string]any) any {
	backup := strings.TrimSpace(stringParam(params, "backup"))
	if backup == "" {
		return failure("params.backup is required")
	}
	absolute, err := filepath.Abs(backup)
	if err != nil {
		return failure(err.Error())
	}
	manifest, err := nodedb.VerifyBackup(ctx, absolute)
	if err != nil {
		return failure(err.Error())
	}
	return backupPayload{
		OK:           true,
		Backup:       absolute,
		ManifestPath: nodedb.ManifestPath(absolute),
		Manifest:     manifest,
	}
}

// actionRestore replaces the node database with a verified backup. The source is
// params.backup; params.allow_live_journal follows nodedb.RestoreOptions.
func actionRestore(ctx context.Context, params map[string]any, getenv func(string) string) any {
	backup := strings.TrimSpace(stringParam(params, "backup"))
	if backup == "" {
		return failure("params.backup is required")
	}
	_, nodeKey, path, sealer, err := nodeDBEnv(getenv)
	if err != nil {
		return failure(err.Error())
	}
	absolute, err := filepath.Abs(backup)
	if err != nil {
		return failure(err.Error())
	}
	manifest, err := nodedb.VerifyBackup(ctx, absolute)
	if err != nil {
		return failure(err.Error())
	}
	if manifest.NodeKey != nodeKey {
		return failure(fmt.Sprintf("backup belongs to node %q, not %q", manifest.NodeKey, nodeKey))
	}
	options := nodedb.RestoreOptions{AllowLiveJournal: boolParam(params, "allow_live_journal")}
	if err := nodedb.RestoreWithOptions(absolute, path, options); err != nil {
		return failure(err.Error())
	}
	db, err := nodedb.Open(ctx, nodedb.Config{Path: path, NodeKey: nodeKey, Sealer: sealer, ReadOnly: true})
	if err != nil {
		return failure("restore completed but the restored database cannot be opened: " + err.Error())
	}
	defer db.Close()
	info, err := os.Stat(path)
	if err != nil {
		return failure(err.Error())
	}
	modules, err := nodeDBModules(ctx, db)
	if err != nil {
		return failure(err.Error())
	}
	if err := db.IntegrityCheck(ctx); err != nil {
		return failure("restore completed but the restored database failed its integrity check: " + err.Error())
	}
	return restorePayload{
		OK:            true,
		Backup:        absolute,
		Path:          path,
		NodeKey:       nodeKey,
		FormatVersion: nodedb.FormatVersion,
		Size:          info.Size(),
		Integrity:     "ok",
		Modules:       modules,
		Manifest:      manifest,
	}
}

// nodeDBEnv resolves the database location and the optional sealer from the
// module environment. The database path is <root>/<node-key>/node.db.
func nodeDBEnv(getenv func(string) string) (root, nodeKey, path string, sealer nodedb.Sealer, err error) {
	root = strings.TrimSpace(getenv(envNodeDBRoot))
	if root == "" {
		return "", "", "", nil, fmt.Errorf("%s is required", envNodeDBRoot)
	}
	nodeKey = strings.TrimSpace(getenv(envNodeKey))
	if nodeKey == "" {
		return "", "", "", nil, fmt.Errorf("%s is required", envNodeKey)
	}
	if raw := strings.TrimSpace(getenv(envNodeDBKey)); raw != "" {
		key, decodeErr := decodeKey(raw, envNodeDBKey)
		if decodeErr != nil {
			return "", "", "", nil, decodeErr
		}
		sealer, err = nodedb.NewAESSealer(key)
		if err != nil {
			return "", "", "", nil, err
		}
	}
	return root, nodeKey, nodedb.AgentPath(root, nodeKey), sealer, nil
}

// decodeKey accepts a 32-byte raw AES key or its standard or URL-safe base64
// encoding.
func decodeKey(value, source string) ([]byte, error) {
	if len(value) == 32 {
		return []byte(value), nil
	}
	for _, encoding := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if decoded, err := encoding.DecodeString(value); err == nil && len(decoded) == 32 {
			return decoded, nil
		}
	}
	return nil, fmt.Errorf("%s must be 32 raw bytes or a base64-encoded 32-byte key", source)
}

// openNodeDB opens the database described by the environment. readOnly never
// creates or mutates the file; the write path registers every shard migration.
func openNodeDB(ctx context.Context, getenv func(string) string, readOnly bool) (*nodedb.DB, string, error) {
	_, nodeKey, path, sealer, err := nodeDBEnv(getenv)
	if err != nil {
		return nil, "", err
	}
	db, err := nodedb.Open(ctx, nodedb.Config{
		Path:     path,
		NodeKey:  nodeKey,
		Sealer:   sealer,
		ReadOnly: readOnly,
	})
	if err != nil {
		return nil, path, err
	}
	if !readOnly {
		if err := nodedbshards.Register(db); err != nil {
			_ = db.Close()
			return nil, path, err
		}
	}
	return db, path, nil
}

// migrateResponse builds the db.init and db.migrate payload.
func migrateResponse(ctx context.Context, db *nodedb.DB, created bool, report nodedb.MigrationReport) any {
	modules, err := nodeDBModules(ctx, db)
	if err != nil {
		return failure(err.Error())
	}
	return migratePayload{
		OK:            true,
		Path:          db.Path(),
		NodeKey:       db.NodeKey(),
		FormatVersion: nodedb.FormatVersion,
		Created:       created,
		Applied:       migrationsFrom(report.Applied),
		Modules:       modules,
	}
}

// nodeDBModules returns the highest applied version per module plus zero for
// every registered shard that has no ledger row yet.
func nodeDBModules(ctx context.Context, db *nodedb.DB) (map[string]int64, error) {
	applied, err := db.AppliedMigrations(ctx)
	if err != nil {
		return nil, err
	}
	modules := make(map[string]int64, len(applied)+len(nodedbshards.Modules()))
	for _, item := range applied {
		if item.Version > modules[item.Module] {
			modules[item.Module] = item.Version
		}
	}
	for _, module := range nodedbshards.Modules() {
		if _, ok := modules[module]; !ok {
			modules[module] = 0
		}
	}
	return modules, nil
}

// migrationsFrom converts ledger rows to the response shape.
func migrationsFrom(applied []nodedb.AppliedMigration) []migrationPayload {
	converted := make([]migrationPayload, 0, len(applied))
	for _, item := range applied {
		converted = append(converted, migrationPayload{
			Module:    item.Module,
			Version:   item.Version,
			Name:      item.Name,
			Checksum:  item.Checksum,
			AppliedAt: item.AppliedAt.UTC().Format(time.RFC3339),
		})
	}
	return converted
}

// stringParam reads a string parameter.
func stringParam(params map[string]any, key string) string {
	value, _ := params[key].(string)
	return value
}

// boolParam reads a boolean parameter.
func boolParam(params map[string]any, key string) bool {
	value, _ := params[key].(bool)
	return value
}

// failure builds the error envelope of the protocol.
func failure(message string) map[string]any {
	return map[string]any{"ok": false, "error": message}
}
