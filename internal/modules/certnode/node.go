package certnode

import (
	"context"
	"fmt"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

// Node is one open certificate node database together with the certificate
// store over it. It is safe for concurrent use because the store and the node
// database are.
type Node struct {
	db      *nodedb.DB
	store   *certshard.Store
	root    string
	nodeKey string
}

// Open opens or initializes the certificate database of one node, registers the
// cert-store shard migrations and applies them. The database path is
// <cfg.Root>/<node_key>/node.db. Opening an existing database that belongs to a
// different node key fails with nodedb.ErrNodeKeyMismatch before anything is
// changed.
func Open(ctx context.Context, cfg Config) (*Node, error) {
	root := strings.TrimSpace(cfg.Root)
	if root == "" {
		return nil, fmt.Errorf("%s is required", EnvNodeDBRoot)
	}
	nodeKey, err := NormalizeNodeKey(cfg.NodeKey)
	if err != nil {
		return nil, err
	}
	path := nodedb.AgentPath(root, nodeKey)
	db, err := nodedb.Open(ctx, nodedb.Config{
		Path:    path,
		NodeKey: nodeKey,
		Sealer:  cfg.Sealer,
		Now:     cfg.Now,
	})
	if err != nil {
		return nil, err
	}
	if err := certshard.Register(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := db.Migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	store, err := certshard.New(db)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Node{db: db, store: store, root: root, nodeKey: nodeKey}, nil
}

// Close closes the node database. It is safe to call more than once.
func (n *Node) Close() error {
	if n == nil || n.db == nil {
		return nil
	}
	return n.db.Close()
}

// DB returns the underlying node database.
func (n *Node) DB() *nodedb.DB {
	return n.db
}

// Store returns the certificate shard store.
func (n *Node) Store() *certshard.Store {
	return n.store
}

// Path returns the absolute database file path.
func (n *Node) Path() string {
	return n.db.Path()
}

// NodeKey returns the normalized node key.
func (n *Node) NodeKey() string {
	return n.nodeKey
}

// Root returns the module data root the database was opened from.
func (n *Node) Root() string {
	return n.root
}
