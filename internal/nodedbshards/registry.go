// Package nodedbshards is the single registration point for the node database
// shard migration sets.
//
// The node database layer (internal/nodedb) only knows how to apply migrations;
// every shard package owns its own tables and the ordered migrations that create
// them. This package keeps the list of shard packages in one place so the
// lifecycle CLI (internal/cmd/nodedb.go) and the node action binary
// (cmd/nginx-nodedb-module) always apply the same shards, and adding a shard is
// a one-line change in one file.
//
// The package imports only internal/nodedb and the shard packages. It must never
// import controller dependencies (model, GORM, Gin, settings), because the node
// action binary links it and has to stay CGO-free and small.
package nodedbshards

import (
	"sort"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/nginxshard"
)

// shard describes one node shard package registered with the bootstrap.
type shard struct {
	// name is the module namespace the shard owns.
	name string
	// migrations is the ordered schema of the shard.
	migrations []nodedb.Migration
	// register adds the shard migrations to an open database.
	register func(*nodedb.DB) error
}

// registeredShards is the single registration point for node shards. Add one
// entry (and its package import) per shard; every consumer of this package then
// applies it without further changes.
var registeredShards = []shard{
	{name: nginxshard.Module, migrations: nginxshard.Migrations, register: nginxshard.Register},
	{name: certshard.Module, migrations: certshard.Migrations, register: certshard.Register},
}

// Migrations returns every node shard migration set compiled into this binary.
// Each returned slice is owned by one shard package and is applied by
// nodedb.RegisterMigrations in the order returned here.
func Migrations() [][]nodedb.Migration {
	migrations := make([][]nodedb.Migration, 0, len(registeredShards))
	for _, registered := range registeredShards {
		migrations = append(migrations, registered.migrations)
	}
	return migrations
}

// Modules returns the module namespaces owned by the registered shards, sorted
// by name. Consumers use it to report a shard that is registered but has no
// ledger row yet as schema version zero.
func Modules() []string {
	modules := make([]string, 0, len(registeredShards))
	for _, registered := range registeredShards {
		modules = append(modules, registered.name)
	}
	sort.Strings(modules)
	return modules
}

// Register adds every registered shard migration to db. The caller owns db and
// is responsible for calling Migrate afterwards. Register does not touch the
// database file.
func Register(db *nodedb.DB) error {
	for _, registered := range registeredShards {
		if err := registered.register(db); err != nil {
			return err
		}
	}
	return nil
}
