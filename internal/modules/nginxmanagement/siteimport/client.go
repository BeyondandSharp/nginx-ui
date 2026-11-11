// Package siteimport writes imported site files and site rows through the
// nginx-management-node module. The node owns the file and the row, so the
// controller never writes either itself: a missing module or an unseeded local
// node is a hard error and there is deliberately no controller-table fallback.
//
// The client always targets the local full core (node key 0). An explicit
// import reads the selected runtime node through the agent, but the destination
// is the node configuration tree of the controller itself.
package siteimport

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

// Action names mirror the node module's protocol constants in
// internal/modules/nginxmanagement/nodeserver; importing that package here would
// create an import cycle because the node module mounts the site handlers.
const (
	// ModuleName is the module that owns the node-side site files and rows.
	ModuleName = nodeseed.ModuleName
	// ActionImport writes one site file and its node-owned row.
	ActionImport = "sites.import"
	// ActionInventory lists the node-owned site files.
	ActionInventory = "sites.inventory"
)

// Stable error codes of a failed sites.import result. The node module renders
// them; keep the strings in sync with internal/modules/nginxmanagement/nodeserver.
const (
	// CodeInvalidName reports an unsafe site name.
	CodeInvalidName = "invalid_site_name"
	// CodeInvalidContent reports an empty file payload.
	CodeInvalidContent = "invalid_site_content"
	// CodeImportConflict reports a different file already at the path.
	CodeImportConflict = "site_import_conflict"
	// CodeManagedByIngress reports a site row owned by an ingress.
	CodeManagedByIngress = "site_managed_by_ingress"
)

// Errors returned by Client.Import. They let a caller map a refusal onto its
// own HTTP response without parsing the node message.
var (
	// ErrInvalidName reports an unsafe site name.
	ErrInvalidName = errors.New("invalid site name")
	// ErrInvalidContent reports an empty file payload.
	ErrInvalidContent = errors.New("site content is empty")
	// ErrImportConflict reports a different file already at the path.
	ErrImportConflict = errors.New("a different site file already exists at the import path")
	// ErrManagedByIngress reports a site row an ingress owns.
	ErrManagedByIngress = errors.New("site is managed by an ingress and cannot be imported")
)

// Runner executes one module action. nodemodule.Run is the production
// implementation; tests provide a fake.
type Runner = nodeseed.Runner

// EnsureModule installs or activates a module on the selected node.
// nodemodule.Ensure is the production implementation.
type EnsureModule func(ctx context.Context, node *model.Node, client *agentclient.Client, name string) error

// ImportRequest is one site import into the local node module. SyncNodeID is
// the runtime node the content was read from; it is recorded in the row's sync
// ids so later saves keep pushing the site back to that node.
type ImportRequest struct {
	Name        string
	Content     string
	Enabled     bool
	NamespaceID uint64
	Description string
	SyncNodeID  uint64
}

// Site is the node-owned site row the import created or took over.
type Site struct {
	ID          uint64 `json:"id"`
	Path        string `json:"path"`
	NamespaceID uint64 `json:"namespace_id"`
	Description string `json:"description"`
	ManagedBy   string `json:"managed_by"`
}

// Entry is one node-owned site file of the inventory.
type Entry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Enabled bool   `json:"enabled"`
	Kind    string `json:"kind"`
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

// Client writes imported sites of the local full core through the node module.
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

// Import writes one site file into the local node configuration tree, creates
// the enabled symlink when asked and upserts the node-owned site row.
func (c *Client) Import(ctx context.Context, request ImportRequest) (Site, error) {
	var result struct {
		OK   bool `json:"ok"`
		Site Site `json:"site"`
	}
	params := map[string]any{
		"name":         request.Name,
		"content":      request.Content,
		"enabled":      request.Enabled,
		"namespace_id": request.NamespaceID,
		"description":  request.Description,
		"sync_node_id": request.SyncNodeID,
	}
	if err := c.call(ctx, ActionImport, params, true, &result); err != nil {
		return Site{}, err
	}
	if !result.OK {
		return Site{}, fmt.Errorf("node reported %s without ok", ActionImport)
	}
	return result.Site, nil
}

// Inventory lists the node-owned site files of the local node. A read does not
// touch the node database, so it does not seed it.
func (c *Client) Inventory(ctx context.Context) ([]Entry, error) {
	var result struct {
		OK      bool    `json:"ok"`
		Entries []Entry `json:"entries"`
	}
	if err := c.call(ctx, ActionInventory, map[string]any{}, false, &result); err != nil {
		return nil, err
	}
	if !result.OK {
		return nil, fmt.Errorf("node reported %s without ok", ActionInventory)
	}
	if result.Entries == nil {
		return []Entry{}, nil
	}
	return result.Entries, nil
}

// call activates the module, optionally seeds the local node database, runs one
// import action and decodes its result. Every failure is returned to the caller
// unchanged in meaning; the client never reads a controller site row or file as
// a fallback.
func (c *Client) call(ctx context.Context, action string, params map[string]any, seed bool, out any) error {
	if c == nil {
		return errors.New("site import client is nil")
	}
	if err := c.ensureModule(ctx, nil, nil, ModuleName); err != nil {
		return fmt.Errorf("activate %s module: %w", ModuleName, err)
	}
	if seed {
		if err := c.seeder.EnsureLocalSeeded(ctx); err != nil {
			return fmt.Errorf("seed local node database: %w", err)
		}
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
// the stable import codes onto the package sentinels. It mirrors
// nodeseed.ModuleActionError and additionally reads the code, which the
// handler needs to keep its conflict semantics.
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
	switch payload.Code {
	case CodeInvalidName:
		return fmt.Errorf("%w: %s", ErrInvalidName, message)
	case CodeInvalidContent:
		return fmt.Errorf("%w: %s", ErrInvalidContent, message)
	case CodeImportConflict:
		return fmt.Errorf("%w: %s", ErrImportConflict, message)
	case CodeManagedByIngress:
		return fmt.Errorf("%w: %s", ErrManagedByIngress, message)
	default:
		return errors.New(message)
	}
}
