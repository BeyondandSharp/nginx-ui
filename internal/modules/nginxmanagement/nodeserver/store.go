package nodeserver

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
	cModel "github.com/uozi-tech/cosy/model"
	gormsqlite "gorm.io/driver/sqlite"
	"gorm.io/gorm"
	_ "modernc.org/sqlite"
)

// ModuleName is the module name of the node-side nginx-management module.
const ModuleName = "nginx-management-node"

// SchemaVersion is the node database schema version this bootstrap creates. It
// is recorded in the module meta table and reported by db.status.
const SchemaVersion = "nginx-management-node.v1"

// DatabaseFileName is the database file name below one node key directory.
//
// It is deliberately not "node.db": the node-db tooling and the planned shard
// schema in internal/nodedb own that file name with a different schema and
// their own metadata table. Keeping the relocated handler schema in its own
// file lets a node run both without collisions until the shard cutover.
const DatabaseFileName = "nginx-management.db"

// RootEnv points at the directory that holds one subdirectory per node key.
// The agent module host exports it as the module data root.
const RootEnv = "NGINX_UI_NODE_DB_ROOT"

// ModuleDataRootEnv is the fallback root when RootEnv is absent: the module
// host always exports the per-module data directory.
const ModuleDataRootEnv = "NGINX_UI_MODULE_DATA_DIR"

// BusyTimeoutMS bounds how long SQLite waits for a contended lock.
const BusyTimeoutMS = 10_000

// Database and directory permissions. A node database carries node-local
// records and must be readable only by the node process and its operator.
const (
	databaseDirPerm  = os.FileMode(0o700)
	databaseFilePerm = os.FileMode(0o600)
)

// Module meta table keys.
const (
	nodeMetaTableName   = "nginx_management_node_meta"
	metaKeyNodeKey      = "node_key"
	metaKeyModule       = "module"
	metaKeySchema       = "schema_version"
	metaKeyLastOpenedAt = "last_opened_at"
)

// Errors returned by the node database bootstrap.
var (
	// ErrNodeKeyMismatch reports a database that was created for another node
	// key. The bootstrap never changes such a file.
	ErrNodeKeyMismatch = errors.New("node database belongs to another node key")
	// ErrUnownedDatabase reports a database that already holds nginx-management
	// rows but no node meta record. Adopting it could serve another node's
	// data, so the bootstrap refuses.
	ErrUnownedDatabase = errors.New("node database has records but no node meta")
	// ErrRootMissing reports a missing node database root in the environment.
	ErrRootMissing = errors.New("NGINX_UI_NODE_DB_ROOT is not set")
)

// nodeMeta is the module-owned meta record. It records which node key owns the
// file and which schema version this module created.
type nodeMeta struct {
	Key       string    `gorm:"column:key;primaryKey" json:"key"`
	Value     string    `gorm:"column:value;not null" json:"value"`
	UpdatedAt time.Time `gorm:"column:updated_at;autoUpdateTime" json:"updated_at"`
}

// TableName keeps the meta table in the module namespace.
func (nodeMeta) TableName() string {
	return nodeMetaTableName
}

// Config configures the node database bootstrap.
type Config struct {
	// Root holds one subdirectory per node key. When empty, the bootstrap reads
	// RootEnv and then ModuleDataRootEnv from the environment.
	Root string
	// NodeKey is the decimal node key. An empty value means DefaultNodeKey.
	NodeKey string
	// Getenv overrides the process environment, for tests and for the module
	// host that injects a per-module environment.
	Getenv func(string) string
}

// Store is one open node database. It is safe for concurrent use.
type Store struct {
	db      *gorm.DB
	path    string
	nodeKey string
	// getenv is the environment the module host exported. The file actions
	// resolve the node nginx tree from it, the same way the HTTP bootstrap
	// maps the agent environment onto settings.NginxSettings.
	getenv func(string) string

	closeOnce sync.Once
	closeErr  error
}

// DatabasePath returns <root>/<nodeKey>/nginx-management.db with both parts
// normalized. It
// is the single place the location rule lives.
func DatabasePath(root, nodeKey string) (string, error) {
	normalized, err := NormalizeNodeKey(nodeKey)
	if err != nil {
		return "", err
	}
	trimmed := strings.TrimSpace(root)
	if trimmed == "" {
		return "", ErrRootMissing
	}
	absolute, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("resolve node database root: %w", err)
	}
	return filepath.Join(absolute, normalized, DatabaseFileName), nil
}

// Open creates or opens the node database described by cfg. The parent
// directory is created with mode 0700, the file with mode 0600, and the
// connection uses WAL, a ten second busy timeout and foreign keys off to match
// the controller schema. Open applies the module schema and records the node
// key in the module meta table.
func Open(cfg Config) (*Store, error) {
	getenv := cfg.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	nodeKey, err := NormalizeNodeKey(cfg.NodeKey)
	if err != nil {
		return nil, err
	}
	root := strings.TrimSpace(cfg.Root)
	if root == "" {
		root = strings.TrimSpace(getenv(RootEnv))
	}
	if root == "" {
		root = strings.TrimSpace(getenv(ModuleDataRootEnv))
	}
	path, err := DatabasePath(root, nodeKey)
	if err != nil {
		return nil, err
	}
	if err := ensureDatabaseFile(path); err != nil {
		return nil, err
	}

	// The cosy GORM logger writes to the process standard output by default,
	// which is the module protocol pipe. A warning line there would corrupt
	// the JSON-lines stream, so the store points it at stderr before opening.
	logger.DefaultGormLogger.Writer = log.New(os.Stderr, "", log.LstdFlags)

	// cosy.InitDB binds the process-wide handle cosy.UseDB hands to handlers
	// that take the DB from the request context. The module model collection
	// must be empty while it runs so its internal AutoMigrate is a no-op; the
	// node schema is applied explicitly below.
	cModel.ClearCollection()
	db := cosy.InitDB(gormsqlite.New(gormsqlite.Config{
		DriverName: "sqlite",
		DSN:        buildDSN(path),
	}))
	if db == nil {
		return nil, errors.New("node database init failed")
	}
	// The node schema is applied by this module, not by the registered
	// relationship graph. Ignoring relationships keeps controller-only tables
	// such as dns_credentials and acme_users out of the node database.
	db.Config.IgnoreRelationshipsWhenMigrating = true

	store := &Store{db: db, path: path, nodeKey: nodeKey, getenv: getenv}
	if err := store.prepare(); err != nil {
		_ = store.Close()
		return nil, err
	}
	return store, nil
}

// DB returns the GORM handle. Callers must not close it directly.
func (s *Store) DB() *gorm.DB {
	return s.db
}

// Path returns the absolute database file path.
func (s *Store) Path() string {
	return s.path
}

// NodeKey returns the canonical node key the database belongs to.
func (s *Store) NodeKey() string {
	return s.nodeKey
}

// Close closes the underlying connection pool. It is safe to call twice.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		sqlDB, err := s.db.DB()
		if err != nil {
			s.closeErr = err
			return
		}
		s.closeErr = sqlDB.Close()
	})
	return s.closeErr
}

// prepare applies the module schema, checks the recorded node key and stamps
// the meta table. The schema is additive; this function never drops a column.
func (s *Store) prepare() error {
	if err := s.db.AutoMigrate(nodeModels()...); err != nil {
		return fmt.Errorf("node database migration failed: %w", err)
	}
	stored, found, err := readMeta(s.db, metaKeyNodeKey)
	if err != nil {
		return err
	}
	if found {
		if stored != s.nodeKey {
			return fmt.Errorf("%w: stored %q, requested %q", ErrNodeKeyMismatch, stored, s.nodeKey)
		}
	} else {
		records, err := countRecords(s.db)
		if err != nil {
			return err
		}
		if records > 0 {
			return fmt.Errorf("%w: %s has %d nginx-management rows", ErrUnownedDatabase, s.path, records)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for key, value := range map[string]string{
		metaKeyNodeKey:      s.nodeKey,
		metaKeyModule:       ModuleName,
		metaKeySchema:       SchemaVersion,
		metaKeyLastOpenedAt: now,
	} {
		if err := writeMeta(s.db, key, value); err != nil {
			return err
		}
	}
	return nil
}

// nodeModels is the schema this module owns in the node database. The
// namespace and certificate rows are read-only snapshots owned by the
// controller; the module stores them so the relocated handlers can resolve
// namespaces and certificate metadata locally, and never issues or imports
// certificates.
//
// model.Config and model.ConfigBackup are handler-support tables: the
// configuration editor and the site/stream/snippet save paths read and write
// the deployment record and the edit history, and both are node-local in the
// ownership contract. The module never migrates controller-only tables such as
// users, nodes, llm_sessions or acme_users.
func nodeModels() []any {
	return []any{
		&nodeMeta{},
		&model.Namespace{},
		&model.Site{},
		&model.Stream{},
		&model.AccessList{},
		&model.UpstreamConfig{},
		&model.SiteConfig{},
		&model.SiteHealthAlertState{},
		&model.Cert{},
		&model.Config{},
		&model.ConfigBackup{},
	}
}

// recordModels is the set of record tables counted by status and cleared by
// reset, in the order the responses list them.
func recordModels() []struct {
	Name  string
	Model any
} {
	return []struct {
		Name  string
		Model any
	}{
		{"namespaces", &model.Namespace{}},
		{"sites", &model.Site{}},
		{"streams", &model.Stream{}},
		{"access_lists", &model.AccessList{}},
		{"upstream_configs", &model.UpstreamConfig{}},
		{"site_configs", &model.SiteConfig{}},
		{"site_health_alert_states", &model.SiteHealthAlertState{}},
		{"certificates", &model.Cert{}},
		{"configs", &model.Config{}},
		{"config_backups", &model.ConfigBackup{}},
	}
}
