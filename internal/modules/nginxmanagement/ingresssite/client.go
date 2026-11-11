// Package ingresssite writes the node-owned site rows an ingress apply
// generates through the nginx-management-node module. The node database owns
// the rows, so the controller never creates, updates or deletes them locally:
// a missing module or an unseeded node is a hard error and there is
// deliberately no controller-table fallback.
//
// The client always targets the local full core (node key 0). Ingresses are
// applied locally; loadNamespace refuses namespaces that deploy to remote
// nodes only, so the local node is the only target the apply path needs.
package ingresssite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodeseed"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
)

const (
	// ModuleName is the module that owns the node-side site rows.
	ModuleName = nodeseed.ModuleName
	// ActionUpsert creates or takes over the row of a path.
	ActionUpsert = "sites.upsert"
	// ActionDeleteByPath unscoped-deletes the row of a path when its
	// managed_by matches.
	ActionDeleteByPath = "sites.delete_by_path"
	// ActionGetByPath returns the row of a path, or the not-found code.
	ActionGetByPath = "sites.get_by_path"
	// CodeSiteNotFound is the error code of a get action for a missing row.
	CodeSiteNotFound = "site_not_found"
)

// ErrSiteNotFound reports that the node has no site row for a path. Missing
// and soft-deleted rows both report it.
var ErrSiteNotFound = errors.New("site not found")

// Runner executes one module action. nodemodule.Run is the production
// implementation; tests provide a fake.
type Runner = nodeseed.Runner

// EnsureModule installs or activates a module on the selected node.
// nodemodule.Ensure is the production implementation.
type EnsureModule func(ctx context.Context, node *model.Node, client *agentclient.Client, name string) error

// Site is the node-owned site row a caller reads.
type Site struct {
	ID          uint64 `json:"id"`
	Path        string `json:"path"`
	NamespaceID uint64 `json:"namespace_id"`
	ManagedBy   string `json:"managed_by"`
}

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

// Client writes site rows of the local full core through the node module.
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

// UpsertSite creates the row of path or takes an existing row over. The node
// action mirrors the controller clause: a soft-deleted row is restored and the
// namespace and owner are reassigned.
func (c *Client) UpsertSite(ctx context.Context, path string, namespaceID uint64, managedBy string) (Site, error) {
	var result struct {
		OK   bool   `json:"ok"`
		ID   uint64 `json:"id"`
		Path string `json:"path"`
	}
	params := map[string]any{"path": path, "namespace_id": namespaceID, "managed_by": managedBy}
	if err := c.call(ctx, ActionUpsert, params, &result); err != nil {
		return Site{}, err
	}
	if !result.OK {
		return Site{}, fmt.Errorf("node reported %s without ok", ActionUpsert)
	}
	return Site{ID: result.ID, Path: result.Path}, nil
}

// DeleteSite deletes the row of path only when managed_by matches. It reports
// the number of rows removed; zero means the path is unknown or belongs to
// another owner.
func (c *Client) DeleteSite(ctx context.Context, path, managedBy string) (int64, error) {
	var result struct {
		OK      bool  `json:"ok"`
		Deleted int64 `json:"deleted"`
	}
	params := map[string]any{"path": path, "managed_by": managedBy}
	if err := c.call(ctx, ActionDeleteByPath, params, &result); err != nil {
		return 0, err
	}
	if !result.OK {
		return 0, fmt.Errorf("node reported %s without ok", ActionDeleteByPath)
	}
	return result.Deleted, nil
}

// GetSite returns the row of path. A missing or soft-deleted row returns an
// error wrapping ErrSiteNotFound so the caller can keep its own fallback.
func (c *Client) GetSite(ctx context.Context, path string) (Site, error) {
	var result struct {
		OK   bool `json:"ok"`
		Site Site `json:"site"`
	}
	if err := c.call(ctx, ActionGetByPath, map[string]any{"path": path}, &result); err != nil {
		return Site{}, err
	}
	if !result.OK {
		return Site{}, fmt.Errorf("node reported %s without ok", ActionGetByPath)
	}
	return result.Site, nil
}

// call activates the module, seeds the local node database when needed, runs
// one site-row action and decodes its result. Every failure is returned to the
// caller unchanged in meaning; the client never reads a controller site row as
// a fallback.
func (c *Client) call(ctx context.Context, action string, params map[string]any, out any) error {
	if c == nil {
		return errors.New("ingress site row client is nil")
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
	if actionErr := moduleActionError(raw); actionErr != nil {
		return fmt.Errorf("run %s on node %s: %w", action, nodeseed.LocalNodeKey, actionErr)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode %s result: %w", action, err)
	}
	return nil
}

// moduleActionError turns a module result with ok=false into an error and maps
// the stable not-found code onto ErrSiteNotFound. It mirrors
// nodeseed.ModuleActionError and additionally reads the code, which the client
// needs to keep the ownership check's missing-row branch.
func moduleActionError(raw []byte) error {
	var payload struct {
		OK      *bool  `json:"ok"`
		Error   string `json:"error"`
		Message string `json:"message"`
		Code    string `json:"code"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &payload) != nil {
		return nil
	}
	if payload.OK == nil || *payload.OK {
		return nil
	}
	message := strings.TrimSpace(payload.Error)
	if message == "" {
		message = strings.TrimSpace(payload.Message)
	}
	if message == "" {
		message = "module reported failure"
	}
	if payload.Code == CodeSiteNotFound {
		return fmt.Errorf("%w: %s", ErrSiteNotFound, message)
	}
	return errors.New(message)
}
