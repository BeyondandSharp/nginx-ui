// Package siteimport reads node site data and writes imported site, snippet,
// stream and access-list files and rows through the nginx-management-node
// module. The node owns every destination file and row, so the controller never
// writes either itself: a missing module or an unseeded local node is a hard
// error and there is deliberately no controller-table fallback.
//
// Imports always target the local full core (node key 0). An explicit import
// reads the selected runtime node through the agent, but the destination is the
// node configuration tree of the controller itself. A navigation read targets
// the selected node instead: the local full core uses node key 0 and a runtime
// node uses its node id, so the node reads and probes its own nginx tree.
package siteimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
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
	// ActionInventoryList lists every node nginx configuration file for the
	// controller inventory view.
	ActionInventoryList = "inventory.list"
	// ActionNavigationList lists and probes the enabled site URLs of the node.
	ActionNavigationList = "navigation.list"
	// ActionSnippetImport writes one snippet file. A snippet is file-only.
	ActionSnippetImport = "snippets.import"
	// ActionStreamImport writes one stream file and its node-owned row.
	ActionStreamImport = "streams.import"
	// ActionAccessListImport writes one access-list file and its node-owned
	// row.
	ActionAccessListImport = "access_lists.import"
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
	// CodeSnippetInvalidName reports an unsafe snippet name.
	CodeSnippetInvalidName = "invalid_snippet_name"
	// CodeSnippetInvalidContent reports an empty snippet payload.
	CodeSnippetInvalidContent = "invalid_snippet_content"
	// CodeSnippetImportConflict reports a different snippet file already at the
	// path.
	CodeSnippetImportConflict = "snippet_import_conflict"
	// CodeStreamInvalidName reports an unsafe stream name.
	CodeStreamInvalidName = "invalid_stream_name"
	// CodeStreamInvalidContent reports an empty stream payload.
	CodeStreamInvalidContent = "invalid_stream_content"
	// CodeStreamImportConflict reports a different stream file already at the
	// path.
	CodeStreamImportConflict = "stream_import_conflict"
	// CodeAccessListInvalidSlug reports a slug that cannot name an access-list
	// file.
	CodeAccessListInvalidSlug = "invalid_access_list_slug"
	// CodeAccessListInvalidContent reports an empty access-list payload.
	CodeAccessListInvalidContent = "invalid_access_list_content"
	// CodeAccessListImportConflict reports a different access-list file or a
	// stored row with differing content.
	CodeAccessListImportConflict = "access_list_import_conflict"
)

// Errors returned by the Client import methods. They let a caller map a
// refusal onto its own HTTP response without parsing the node message.
var (
	// ErrInvalidName reports an unsafe site name.
	ErrInvalidName = errors.New("invalid site name")
	// ErrInvalidContent reports an empty file payload.
	ErrInvalidContent = errors.New("site content is empty")
	// ErrImportConflict reports a different file already at the path.
	ErrImportConflict = errors.New("a different site file already exists at the import path")
	// ErrManagedByIngress reports a site row an ingress owns.
	ErrManagedByIngress = errors.New("site is managed by an ingress and cannot be imported")
	// ErrInvalidSnippetName reports an unsafe snippet name.
	ErrInvalidSnippetName = errors.New("invalid snippet name")
	// ErrInvalidSnippetContent reports an empty snippet payload.
	ErrInvalidSnippetContent = errors.New("snippet content is empty")
	// ErrSnippetImportConflict reports a different snippet file already at the
	// path.
	ErrSnippetImportConflict = errors.New("a different snippet file already exists at the import path")
	// ErrInvalidStreamName reports an unsafe stream name.
	ErrInvalidStreamName = errors.New("invalid stream name")
	// ErrInvalidStreamContent reports an empty stream payload.
	ErrInvalidStreamContent = errors.New("stream content is empty")
	// ErrStreamImportConflict reports a different stream file already at the
	// path.
	ErrStreamImportConflict = errors.New("a different stream file already exists at the import path")
	// ErrAccessListInvalidSlug reports a slug that cannot name an access-list
	// file.
	ErrAccessListInvalidSlug = errors.New("invalid access list slug")
	// ErrAccessListInvalidContent reports an empty access-list payload.
	ErrAccessListInvalidContent = errors.New("access list content is empty")
	// ErrAccessListImportConflict reports a different access-list file or a
	// stored row with differing content.
	ErrAccessListImportConflict = errors.New("a different access list file or row already exists at the import path")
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

// NavigationEntry is one probed site URL of the node navigation view.
type NavigationEntry struct {
	SiteName       string `json:"site_name"`
	Path           string `json:"path"`
	URL            string `json:"url"`
	Scheme         string `json:"scheme"`
	Host           string `json:"host"`
	Port           int    `json:"port"`
	StatusCode     int    `json:"status_code"`
	ResponseTimeMS int64  `json:"response_time_ms"`
	Status         string `json:"status"`
	LastChecked    int64  `json:"last_checked"`
	Error          string `json:"error,omitempty"`
}

// SnippetImportRequest is one snippet import into the local node module.
type SnippetImportRequest struct {
	Name    string
	Content string
}

// Snippet is the node-owned snippet file an import wrote.
type Snippet struct {
	Name string `json:"name"`
}

// StreamImportRequest is one stream import into the local node module.
// SyncNodeID is the runtime node the content was read from; Enabled recreates
// the streams-enabled symlink when the source file was enabled.
type StreamImportRequest struct {
	Name        string
	Content     string
	Enabled     bool
	NamespaceID uint64
	SyncNodeID  uint64
}

// Stream is the node-owned stream row an import created or took over.
type Stream struct {
	ID          uint64 `json:"id"`
	Path        string `json:"path"`
	NamespaceID uint64 `json:"namespace_id"`
}

// AccessListImportRequest is one access-list import into the local node module.
// The controller parsed the rendered file and supplies the normalized name,
// fallback and rules the node stores.
type AccessListImportRequest struct {
	Slug     string
	Content  string
	Name     string
	Fallback string
	Rules    []model.AccessRule
}

// AccessList is the node-owned access-list row an import created or matched.
type AccessList struct {
	ID       uint64             `json:"id"`
	Name     string             `json:"name"`
	Slug     string             `json:"slug"`
	Fallback string             `json:"fallback"`
	Rules    []model.AccessRule `json:"rules"`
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

// ImportSnippet writes one snippet file into the local node snippets directory.
// A snippet is file-only, so the node creates no row for it.
func (c *Client) ImportSnippet(ctx context.Context, request SnippetImportRequest) (Snippet, error) {
	var result struct {
		OK   bool   `json:"ok"`
		Name string `json:"name"`
	}
	params := map[string]any{
		"name":    request.Name,
		"content": request.Content,
	}
	if err := c.call(ctx, ActionSnippetImport, params, true, &result); err != nil {
		return Snippet{}, err
	}
	if !result.OK {
		return Snippet{}, fmt.Errorf("node reported %s without ok", ActionSnippetImport)
	}
	return Snippet{Name: result.Name}, nil
}

// ImportStream writes one stream file into the local node streams-available
// directory, recreates the enabled symlink when asked and upserts the
// node-owned stream row.
func (c *Client) ImportStream(ctx context.Context, request StreamImportRequest) (Stream, error) {
	var result struct {
		OK     bool   `json:"ok"`
		Stream Stream `json:"stream"`
	}
	params := map[string]any{
		"name":         request.Name,
		"content":      request.Content,
		"enabled":      request.Enabled,
		"namespace_id": request.NamespaceID,
		"sync_node_id": request.SyncNodeID,
	}
	if err := c.call(ctx, ActionStreamImport, params, true, &result); err != nil {
		return Stream{}, err
	}
	if !result.OK {
		return Stream{}, fmt.Errorf("node reported %s without ok", ActionStreamImport)
	}
	return result.Stream, nil
}

// ImportAccessList writes one rendered access-list file into the local node
// access-list directory and upserts the node-owned row by slug. The controller
// parses the file first and supplies the normalized name, fallback and rules.
func (c *Client) ImportAccessList(ctx context.Context, request AccessListImportRequest) (AccessList, error) {
	var result struct {
		OK         bool       `json:"ok"`
		AccessList AccessList `json:"access_list"`
	}
	params := map[string]any{
		"slug":     request.Slug,
		"content":  request.Content,
		"name":     request.Name,
		"fallback": request.Fallback,
		"rules":    request.Rules,
	}
	if err := c.call(ctx, ActionAccessListImport, params, true, &result); err != nil {
		return AccessList{}, err
	}
	if !result.OK {
		return AccessList{}, fmt.Errorf("node reported %s without ok", ActionAccessListImport)
	}
	return result.AccessList, nil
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

// InventoryAll lists every inventoried file of the local node through the node
// module. The node scans its resolved nginx configuration tree and returns the
// agent inventory entries, which the controller returns unchanged. A read does
// not touch the node database, so it does not seed it.
func (c *Client) InventoryAll(ctx context.Context) ([]agentapi.InventoryEntry, error) {
	var result struct {
		OK      bool                      `json:"ok"`
		Entries []agentapi.InventoryEntry `json:"entries"`
	}
	if err := c.call(ctx, ActionInventoryList, map[string]any{}, false, &result); err != nil {
		return nil, err
	}
	if !result.OK {
		return nil, fmt.Errorf("node reported %s without ok", ActionInventoryList)
	}
	if result.Entries == nil {
		return []agentapi.InventoryEntry{}, nil
	}
	return result.Entries, nil
}

// Navigation reads the probed site navigation of the selected node. The node
// module reads its own nginx tree and probes every enabled site URL, so the
// controller never filters its local site-check feed by site ids.
//
// The module is activated first and every failure is returned unchanged: there
// is no controller site fallback. The local full core uses node key 0; a
// runtime node uses its node id, the same key the other node actions dispatch,
// so one module worker keeps a single node binding.
func (c *Client) Navigation(ctx context.Context, node *model.Node, client *agentclient.Client) ([]NavigationEntry, error) {
	if c == nil {
		return nil, errors.New("site import client is nil")
	}
	if err := c.ensureModule(ctx, node, client, ModuleName); err != nil {
		return nil, fmt.Errorf("activate %s module: %w", ModuleName, err)
	}
	nodeKey := nodeseed.LocalNodeKey
	if node != nil && node.Kind == model.NodeKindRuntime {
		if node.ID == 0 {
			// Node key zero addresses the local full core. A runtime node
			// without an id would read the local node through the remote
			// module.
			return nil, errors.New("runtime node id is required")
		}
		nodeKey = nodeseed.NodeKey(node.ID)
	}
	raw, err := c.run.Run(ctx, node, client, ModuleName, ActionNavigationList, map[string]any{
		"node_key": nodeKey,
	})
	if err != nil {
		return nil, fmt.Errorf("read site navigation on node %s: %w", nodeKey, err)
	}
	if actionErr := nodeseed.ModuleActionError(raw); actionErr != nil {
		return nil, fmt.Errorf("read site navigation on node %s: %w", nodeKey, actionErr)
	}
	var result struct {
		OK      bool              `json:"ok"`
		Entries []NavigationEntry `json:"entries"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("decode site navigation of node %s: %w", nodeKey, err)
	}
	if !result.OK {
		return nil, fmt.Errorf("node %s site navigation did not report ok", nodeKey)
	}
	if result.Entries == nil {
		return []NavigationEntry{}, nil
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
	case CodeSnippetInvalidName:
		return fmt.Errorf("%w: %s", ErrInvalidSnippetName, message)
	case CodeSnippetInvalidContent:
		return fmt.Errorf("%w: %s", ErrInvalidSnippetContent, message)
	case CodeSnippetImportConflict:
		return fmt.Errorf("%w: %s", ErrSnippetImportConflict, message)
	case CodeStreamInvalidName:
		return fmt.Errorf("%w: %s", ErrInvalidStreamName, message)
	case CodeStreamInvalidContent:
		return fmt.Errorf("%w: %s", ErrInvalidStreamContent, message)
	case CodeStreamImportConflict:
		return fmt.Errorf("%w: %s", ErrStreamImportConflict, message)
	case CodeAccessListInvalidSlug:
		return fmt.Errorf("%w: %s", ErrAccessListInvalidSlug, message)
	case CodeAccessListInvalidContent:
		return fmt.Errorf("%w: %s", ErrAccessListInvalidContent, message)
	case CodeAccessListImportConflict:
		return fmt.Errorf("%w: %s", ErrAccessListImportConflict, message)
	default:
		return errors.New(message)
	}
}
