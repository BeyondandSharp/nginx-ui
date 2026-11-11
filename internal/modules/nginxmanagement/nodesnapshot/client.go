// Package nodesnapshot reads the node-owned nginx-management records through
// the nginx-management-node module. A controller reader uses it instead of
// querying the controller site tables: the node database is the owner of the
// records, so a missing module or an unseeded node is a hard error and there is
// deliberately no controller-table fallback.
package nodesnapshot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodeseed"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
)

const (
	// ModuleName is the node module that owns the record set.
	ModuleName = nodeseed.ModuleName
	// ActionSnapshot returns the node-owned records as stable JSON.
	ActionSnapshot = "site.snapshot"
)

// Runner executes one module action. nodemodule.Run is the production
// implementation; tests provide a fake.
type Runner = nodeseed.Runner

// EnsureModule installs or activates a module on the selected node.
// nodemodule.Ensure is the production implementation.
type EnsureModule func(ctx context.Context, node *model.Node, client *agentclient.Client, name string) error

// Snapshot is the decoded site.snapshot result: the node-owned records a
// controller reader needs, without file contents.
type Snapshot struct {
	OK              bool             `json:"ok"`
	Sites           []Site           `json:"sites"`
	Streams         []Stream         `json:"streams"`
	AccessLists     []AccessList     `json:"access_lists"`
	UpstreamConfigs []UpstreamConfig `json:"upstream_configs"`
}

// Site is one node site record.
type Site struct {
	ID            uint64   `json:"id"`
	Path          string   `json:"path"`
	Description   string   `json:"description"`
	Advanced      bool     `json:"advanced"`
	NamespaceID   uint64   `json:"namespace_id"`
	SyncNodeIDs   []uint64 `json:"sync_node_ids"`
	RemoteEnabled bool     `json:"remote_enabled"`
	ManagedBy     string   `json:"managed_by"`
}

// Stream is one node stream record.
type Stream struct {
	ID            uint64   `json:"id"`
	Path          string   `json:"path"`
	Advanced      bool     `json:"advanced"`
	NamespaceID   uint64   `json:"namespace_id"`
	SyncNodeIDs   []uint64 `json:"sync_node_ids"`
	RemoteEnabled bool     `json:"remote_enabled"`
}

// AccessList is one node access list record.
type AccessList struct {
	ID       uint64       `json:"id"`
	Name     string       `json:"name"`
	Slug     string       `json:"slug"`
	Fallback string       `json:"fallback"`
	Rules    []AccessRule `json:"rules"`
}

// AccessRule is one access list rule.
type AccessRule struct {
	Type  string `json:"type"`
	Value string `json:"value,omitempty"`
	RefID uint64 `json:"ref_id,omitempty"`
	Note  string `json:"note,omitempty"`
}

// UpstreamConfig is one managed upstream availability record. Name, advanced
// and namespace are optional because the node model does not carry them yet.
type UpstreamConfig struct {
	ID          uint64 `json:"id"`
	Socket      string `json:"socket"`
	Name        string `json:"name,omitempty"`
	Enabled     bool   `json:"enabled"`
	Advanced    bool   `json:"advanced,omitempty"`
	NamespaceID uint64 `json:"namespace_id,omitempty"`
}

// Dependencies are the seams of a Client. The zero value uses the production
// implementation.
type Dependencies struct {
	// Runner executes module actions. nodemodule.Run is the default.
	Runner Runner
	// EnsureModule activates the node module. nodemodule.Ensure is the default.
	EnsureModule EnsureModule
	// Seeder seeds the node database. A seeder over Runner is the default.
	Seeder *nodeseed.Ensurer
}

// Client reads snapshots from the local full core or from a runtime node.
type Client struct {
	run          Runner
	ensureModule EnsureModule
	seeder       *nodeseed.Ensurer
}

// New returns a client for the given dependencies.
func New(deps Dependencies) *Client {
	runner := deps.Runner
	if runner == nil {
		runner = nodeseed.RunnerFunc(nodemodule.Run)
	}
	ensureModule := deps.EnsureModule
	if ensureModule == nil {
		ensureModule = nodemodule.Ensure
	}
	seeder := deps.Seeder
	if seeder == nil {
		seeder = nodeseed.NewEnsurer(runner)
	}
	return &Client{run: runner, ensureModule: ensureModule, seeder: seeder}
}

// defaultClient is the process-wide client used by the package helpers. It is
// a variable so a test can replace the whole chain.
var defaultClient = New(Dependencies{})

// Default returns the process-wide client.
func Default() *Client {
	return defaultClient
}

// LocalNode returns the node and client of the local full core. The local node
// is the controller itself, so both are nil, matching the nodemodule dispatch
// convention.
func LocalNode() (*model.Node, *agentclient.Client) {
	return nil, nil
}

// Snapshot activates the node module, seeds the node database when needed, and
// reads the node snapshot. It never falls back to the controller database: an
// unavailable module or a failed seed is returned to the caller unchanged.
func (c *Client) Snapshot(ctx context.Context, node *model.Node, client *agentclient.Client) (Snapshot, error) {
	if c == nil {
		return Snapshot{}, errors.New("node snapshot client is nil")
	}
	if err := c.ensureModule(ctx, node, client, ModuleName); err != nil {
		return Snapshot{}, fmt.Errorf("activate %s module: %w", ModuleName, err)
	}
	nodeKey := nodeseed.LocalNodeKey
	if localTarget(node) {
		if err := c.seeder.EnsureLocalSeeded(ctx); err != nil {
			return Snapshot{}, fmt.Errorf("seed local node database: %w", err)
		}
	} else {
		nodeKey = nodeseed.NodeKey(node.ID)
		if err := c.seeder.EnsureNodeSeeded(ctx, node, client); err != nil {
			return Snapshot{}, fmt.Errorf("seed node %s database: %w", nodeKey, err)
		}
	}
	raw, err := c.run.Run(ctx, node, client, ModuleName, ActionSnapshot, map[string]any{"node_key": nodeKey})
	if err != nil {
		return Snapshot{}, fmt.Errorf("read node %s site snapshot: %w", nodeKey, err)
	}
	if actionErr := nodeseed.ModuleActionError(raw); actionErr != nil {
		return Snapshot{}, fmt.Errorf("read node %s site snapshot: %w", nodeKey, actionErr)
	}
	var snapshot Snapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return Snapshot{}, fmt.Errorf("decode node %s site snapshot: %w", nodeKey, err)
	}
	if !snapshot.OK {
		return Snapshot{}, fmt.Errorf("node %s site snapshot did not report ok", nodeKey)
	}
	return snapshot, nil
}

// localTarget reports whether the selected target is the local full core. A
// non-runtime node row is served by the local module host, matching
// nodemodule.IsRemote.
func localTarget(node *model.Node) bool {
	return node == nil || node.Kind != model.NodeKindRuntime
}
