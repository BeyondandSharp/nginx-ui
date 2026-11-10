package nginxshard

import "github.com/0xJacky/Nginx-UI/internal/nodedb"

// Module is the migration namespace and provider module name of the
// nginx-management node shard.
const Module = "nginx-management"

// Migrations is the ordered schema of the node shard. Versions increase
// monotonically within Module and the node bootstrap applies them with
// nodedb.Migrate. The statements are additive: they create the shard tables
// and their indexes and never change another module's schema.
var Migrations = []nodedb.Migration{
	{
		Module:  Module,
		Version: 1,
		Name:    "create_sites",
		SQL: []string{
			`CREATE TABLE IF NOT EXISTS sites (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	uid TEXT NOT NULL,
	path TEXT NOT NULL,
	namespace_uid TEXT NOT NULL DEFAULT '',
	advanced INTEGER NOT NULL DEFAULT 0,
	remote_enabled INTEGER NOT NULL DEFAULT 0,
	managed_by TEXT NOT NULL DEFAULT '',
	sync_node_ids TEXT NOT NULL DEFAULT '[]',
	payload TEXT NOT NULL DEFAULT '{}',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	version INTEGER NOT NULL DEFAULT 1
)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_sites_uid ON sites (uid)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_sites_path ON sites (path)`,
			`CREATE INDEX IF NOT EXISTS idx_sites_namespace_uid ON sites (namespace_uid)`,
		},
	},
	{
		Module:  Module,
		Version: 2,
		Name:    "create_streams",
		SQL: []string{
			`CREATE TABLE IF NOT EXISTS streams (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	uid TEXT NOT NULL,
	path TEXT NOT NULL,
	namespace_uid TEXT NOT NULL DEFAULT '',
	advanced INTEGER NOT NULL DEFAULT 0,
	remote_enabled INTEGER NOT NULL DEFAULT 0,
	sync_node_ids TEXT NOT NULL DEFAULT '[]',
	payload TEXT NOT NULL DEFAULT '{}',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	version INTEGER NOT NULL DEFAULT 1
)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_streams_uid ON streams (uid)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_streams_path ON streams (path)`,
			`CREATE INDEX IF NOT EXISTS idx_streams_namespace_uid ON streams (namespace_uid)`,
		},
	},
	{
		Module:  Module,
		Version: 3,
		Name:    "create_access_lists",
		SQL: []string{
			`CREATE TABLE IF NOT EXISTS access_lists (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	uid TEXT NOT NULL,
	name TEXT NOT NULL,
	slug TEXT NOT NULL,
	fallback TEXT NOT NULL DEFAULT 'deny',
	payload TEXT NOT NULL DEFAULT '{}',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	version INTEGER NOT NULL DEFAULT 1
)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_access_lists_uid ON access_lists (uid)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_access_lists_slug ON access_lists (slug)`,
			`CREATE INDEX IF NOT EXISTS idx_access_lists_name ON access_lists (name)`,
		},
	},
	{
		Module:  Module,
		Version: 4,
		Name:    "create_upstream_configs",
		SQL: []string{
			`CREATE TABLE IF NOT EXISTS upstream_configs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	uid TEXT NOT NULL,
	socket TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 0,
	payload TEXT NOT NULL DEFAULT '{}',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	version INTEGER NOT NULL DEFAULT 1
)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_upstream_configs_uid ON upstream_configs (uid)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_upstream_configs_socket ON upstream_configs (socket)`,
			`CREATE INDEX IF NOT EXISTS idx_upstream_configs_enabled ON upstream_configs (enabled)`,
		},
	},
}

// Register registers the shard migrations on db. The caller still needs to run
// DB.Migrate, which is what a node bootstrap does after registering its shards.
func Register(db *nodedb.DB) error {
	return nodedb.RegisterMigrations(db, Migrations...)
}
