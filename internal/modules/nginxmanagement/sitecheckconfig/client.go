// Package sitecheckconfig reads and writes the site-check site configs
// through the nginx-management-node module. The node database owns the
// records, so a missing module or an unseeded local node is a hard error;
// there is deliberately no controller-table fallback.
//
// The client always targets the local full core (node key 0). The site checker
// runs on the controller, which for its own sites is the local node, so no
// remote node dispatch is involved.
package sitecheckconfig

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
	// ModuleName is the module that owns the node-side site configs.
	ModuleName = nodeseed.ModuleName
	// ActionList returns every site config.
	ActionList = "sitecheck.configs_list"
	// ActionUpsert creates or updates one site config by id or site key.
	ActionUpsert = "sitecheck.config_upsert"
	// ActionUpdateFields updates only the named sitelist columns.
	ActionUpdateFields = "sitecheck.config_update_fields"
	// ActionDeleteIndexes unscoped-deletes the configs of the given indexes.
	ActionDeleteIndexes = "sitecheck.configs_delete_indexes"
	// ActionDeleteAll unscoped-deletes every site config.
	ActionDeleteAll = "sitecheck.configs_delete_all"
	// ActionByIndex returns the configs of one site index.
	ActionByIndex = "sitecheck.configs_by_index"
	// ActionResolveIndex returns the site row id of a resolved path.
	ActionResolveIndex = "sites.resolve_index"
)

// Runner executes one module action. nodemodule.Run is the production
// implementation; tests provide a fake.
type Runner = nodeseed.Runner

// EnsureModule installs or activates a module on the selected node.
// nodemodule.Ensure is the production implementation.
type EnsureModule func(ctx context.Context, node *model.Node, client *agentclient.Client, name string) error

// Dependencies are the seams of a Client. The zero value uses the production
// implementation.
type Dependencies struct {
	// Runner executes module actions. nodemodule.Run is the default.
	Runner Runner
	// EnsureModule activates the node module. nodemodule.Ensure is the default.
	EnsureModule EnsureModule
	// Seeder seeds the local node database. A seeder over Runner is the
	// default.
	Seeder *nodeseed.Ensurer
}

// Client reads and writes site configs of the local full core through the node
// module.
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

// listResult is the wire shape of the list responses.
type listResult struct {
	OK      bool                `json:"ok"`
	Configs []*model.SiteConfig `json:"configs"`
}

// configResult is the wire shape of the single-config responses.
type configResult struct {
	OK     bool              `json:"ok"`
	Config *model.SiteConfig `json:"config"`
}

// deleteResult is the wire shape of the delete responses.
type deleteResult struct {
	OK      bool  `json:"ok"`
	Deleted int64 `json:"deleted"`
}

// List returns every site config.
func (c *Client) List(ctx context.Context) ([]*model.SiteConfig, error) {
	var result listResult
	if err := c.call(ctx, ActionList, map[string]any{}, &result); err != nil {
		return nil, err
	}
	if !result.OK {
		return nil, fmt.Errorf("node reported %s without ok", ActionList)
	}
	return result.Configs, nil
}

// Save stores a full site config. The node database matches an existing record
// by id and then by site key, so the returned config carries the row identity
// the node owns.
func (c *Client) Save(ctx context.Context, config *model.SiteConfig) (*model.SiteConfig, error) {
	if config == nil {
		return nil, errors.New("site config is required")
	}
	var result configResult
	if err := c.call(ctx, ActionUpsert, map[string]any{"config": config}, &result); err != nil {
		return nil, err
	}
	if !result.OK || result.Config == nil {
		return nil, fmt.Errorf("node reported %s without a config", ActionUpsert)
	}
	return result.Config, nil
}

// UpdateFields updates only the given columns of one site config and returns
// the stored record.
func (c *Client) UpdateFields(ctx context.Context, id uint64, fields map[string]any) (*model.SiteConfig, error) {
	var result configResult
	params := map[string]any{"id": id, "fields": fields}
	if err := c.call(ctx, ActionUpdateFields, params, &result); err != nil {
		return nil, err
	}
	if !result.OK || result.Config == nil {
		return nil, fmt.Errorf("node reported %s without a config", ActionUpdateFields)
	}
	return result.Config, nil
}

// DeleteByIndexes unscoped-deletes the configs of the given site indexes and
// returns the number of removed rows.
func (c *Client) DeleteByIndexes(ctx context.Context, indexes []uint64) (int64, error) {
	var result deleteResult
	params := map[string]any{"indexes": indexes}
	if err := c.call(ctx, ActionDeleteIndexes, params, &result); err != nil {
		return 0, err
	}
	if !result.OK {
		return 0, fmt.Errorf("node reported %s without ok", ActionDeleteIndexes)
	}
	return result.Deleted, nil
}

// DeleteAll unscoped-deletes every site config and returns the number of
// removed rows.
func (c *Client) DeleteAll(ctx context.Context) (int64, error) {
	var result deleteResult
	if err := c.call(ctx, ActionDeleteAll, map[string]any{}, &result); err != nil {
		return 0, err
	}
	if !result.OK {
		return 0, fmt.Errorf("node reported %s without ok", ActionDeleteAll)
	}
	return result.Deleted, nil
}

// ByIndex returns the configs of one site index.
func (c *Client) ByIndex(ctx context.Context, siteIndex uint64) ([]*model.SiteConfig, error) {
	var result listResult
	if err := c.call(ctx, ActionByIndex, map[string]any{"site_index": siteIndex}, &result); err != nil {
		return nil, err
	}
	if !result.OK {
		return nil, fmt.Errorf("node reported %s without ok", ActionByIndex)
	}
	return result.Configs, nil
}

// ResolveSiteIndex returns the node site row id of a site name whose file path
// the controller resolved with internal/site. The node action finds the row by
// path and creates it through sites.upsert when it is missing.
func (c *Client) ResolveSiteIndex(ctx context.Context, siteName, path string) (uint64, error) {
	var result struct {
		OK   bool   `json:"ok"`
		ID   uint64 `json:"id"`
		Path string `json:"path"`
	}
	params := map[string]any{"site_name": siteName, "path": path}
	if err := c.call(ctx, ActionResolveIndex, params, &result); err != nil {
		return 0, err
	}
	if !result.OK {
		return 0, fmt.Errorf("node reported %s without ok", ActionResolveIndex)
	}
	return result.ID, nil
}

// call activates the module, seeds the local node database when needed, runs
// one site-config action and decodes its result. Every failure is returned to
// the caller unchanged in meaning; the client never reads the controller
// database as a fallback.
func (c *Client) call(ctx context.Context, action string, params map[string]any, out any) error {
	if c == nil {
		return errors.New("site-check config client is nil")
	}
	if params == nil {
		params = map[string]any{}
	}
	if err := c.ensureModule(ctx, nil, nil, ModuleName); err != nil {
		return fmt.Errorf("activate %s module: %w", ModuleName, err)
	}
	if err := c.seeder.EnsureLocalSeeded(ctx); err != nil {
		return fmt.Errorf("seed local node database: %w", err)
	}
	params["node_key"] = nodeseed.LocalNodeKey
	raw, err := c.run.Run(ctx, nil, nil, ModuleName, action, params)
	if err != nil {
		return fmt.Errorf("run %s on node %s: %w", action, nodeseed.LocalNodeKey, err)
	}
	if actionErr := nodeseed.ModuleActionError(raw); actionErr != nil {
		return fmt.Errorf("run %s on node %s: %w", action, nodeseed.LocalNodeKey, actionErr)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode %s result: %w", action, err)
	}
	return nil
}
