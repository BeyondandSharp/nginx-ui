// Command nginx-management-node-module runs the nginx-management record and
// file handlers inside a node process whose database is the node database, and
// exposes them over the node action protocol.
//
// The binary speaks JSON-lines requests on stdin and JSON-lines responses on
// stdout, like the other node artifacts. It serves one request and exits unless
// NGINX_UI_MODULE_WORKER=1, in which case it keeps serving until stdin closes.
// A worker is bound to the first node key it serves: the relocated handlers use
// the process-wide GORM handle, so serving two node databases from one process
// would silently switch them.
//
// Actions:
//
//   - http: execute one HTTP request through the node Gin engine. Parameters
//     are method, path, query, body, read_only_token, user, node_key and
//     verified_two_factor; the response keeps the handler status, content type
//     and headers and carries the body base64 encoded.
//   - db.seed: upsert the node slice from controller model JSON; certificates
//     are metadata only.
//   - db.status: report the database path, file mode, record counts and module
//     schema version.
//   - db.reset: remove every node-owned record (test and debug use); the node
//     key and the schema stay in place.
//   - site.snapshot: return the node-owned site, stream, access-list and
//     upstream records as stable, content-free JSON for a controller reader.
//   - sites.upsert: create or take over the site row of a path, restoring a
//     soft-deleted row and assigning namespace_id and managed_by.
//   - sites.delete_by_path: unscoped-delete the site row of a path when its
//     managed_by matches.
//   - sites.get_by_path: return the site row of a path, or a site_not_found
//     error code.
//   - sitecheck.state_get: return the site-check health alert transition state
//     of one site key; a missing state reports found=false and is not an error.
//   - sitecheck.state_upsert: create or update the health alert transition
//     state of one site key.
//   - sitecheck.configs_list: return every node-owned site-check config.
//   - sitecheck.config_upsert: create or update one site-check config by id or
//     site key, keeping the stored row identity.
//   - sitecheck.config_update_fields: update only the named sitelist columns of
//     one site-check config.
//   - sitecheck.configs_delete_indexes: unscoped-delete the configs of the
//     given site indexes.
//   - sitecheck.configs_delete_all: unscoped-delete every site-check config.
//   - sitecheck.configs_by_index: return the configs of one site index.
//   - sites.resolve_index: return the site row id of a resolved path, creating
//     the row when the node has none.
//   - sites.import: write one site file into the node nginx configuration tree,
//     create the enabled symlink and upsert the node-owned site row.
//   - sites.inventory: list the node-owned site files with their enabled state.
//   - inventory.list: list every node nginx configuration file (sites, streams,
//     snippets, access lists and the conventional ssl directory) for the
//     controller inventory view.
//   - snippets.import: write one snippet file into the node snippets directory.
//   - streams.import: write one stream file into the node streams-available
//     directory, recreate the enabled symlink and upsert the node-owned stream
//     row.
//   - access_lists.import: write one rendered access-list file and upsert the
//     node-owned access-list row by slug.
//
// Failures return {"ok":false,"error":"..."} and never panic.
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
	"strconv"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/moduleapi"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodeserver"
	"github.com/uozi-tech/cosy/logger"
)

// envWorker selects the persistent JSON-lines worker mode.
const envWorker = "NGINX_UI_MODULE_WORKER"

// request is one JSON-lines request from the module host.
type request struct {
	// Action is the capability action, for example "http" or "db.seed".
	Action string `json:"action"`
	// Params carries the action parameters.
	Params map[string]any `json:"params"`
}

// main redirects the process standard output to stderr for logging, keeps a
// duplicate for the protocol frames and serves the module protocol.
func main() {
	protocol := redirectStdoutToStderr()
	logger.Init("release")
	if err := run(os.Stdin, protocol, os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run serves the JSON-lines protocol. Worker mode keeps reading requests until
// stdin closes; one-shot mode serves exactly one request and returns. The
// environment lookup is injected so tests can control it.
func run(stdin io.Reader, stdout io.Writer, getenv func(string) string) error {
	scanner := bufio.NewScanner(stdin)
	scanner.Buffer(make([]byte, 64<<10), 32<<20)
	worker := getenv(envWorker) == "1"
	encoder := json.NewEncoder(stdout)
	handler := newNodeHandler(getenv)
	defer handler.close()
	for scanner.Scan() {
		var req request
		var response any
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			response = failure("invalid request: " + err.Error())
		} else {
			response = handler.handle(context.Background(), req)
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

// nodeHandler serves the node actions and owns the process state they share.
type nodeHandler struct {
	getenv func(string) string

	mu      sync.Mutex
	nodeKey string
	store   *nodeserver.Store
	server  *nodeserver.Server
}

// newNodeHandler builds one handler for a module process.
func newNodeHandler(getenv func(string) string) *nodeHandler {
	if getenv == nil {
		getenv = os.Getenv
	}
	return &nodeHandler{getenv: getenv}
}

// handle dispatches one request. A panic is converted into an error response so
// the module host always receives JSON.
func (h *nodeHandler) handle(ctx context.Context, req request) (response any) {
	defer func() {
		if recovered := recover(); recovered != nil {
			response = failure(fmt.Sprintf("internal error: %v", recovered))
		}
	}()
	switch req.Action {
	case "http":
		return h.handleHTTP(ctx, req.Params)
	case "db.seed":
		return h.handleSeed(ctx, req.Params)
	case "db.status":
		return h.handleStatus(ctx, req.Params)
	case "db.reset":
		return h.handleReset(ctx, req.Params)
	case "site.snapshot":
		return h.handleSiteSnapshot(ctx, req.Params)
	case "sites.upsert":
		return h.handleSiteUpsert(ctx, req.Params)
	case "sites.delete_by_path":
		return h.handleSiteDeleteByPath(ctx, req.Params)
	case "sites.get_by_path":
		return h.handleSiteGetByPath(ctx, req.Params)
	case nodeserver.ActionSiteCheckStateGet:
		return h.handleSiteCheckStateGet(ctx, req.Params)
	case nodeserver.ActionSiteCheckStateUpsert:
		return h.handleSiteCheckStateUpsert(ctx, req.Params)
	case nodeserver.ActionSiteCheckConfigsList:
		return h.handleSiteCheckConfigsList(ctx, req.Params)
	case nodeserver.ActionSiteCheckConfigUpsert:
		return h.handleSiteCheckConfigUpsert(ctx, req.Params)
	case nodeserver.ActionSiteCheckConfigUpdateFields:
		return h.handleSiteCheckConfigUpdateFields(ctx, req.Params)
	case nodeserver.ActionSiteCheckConfigsDeleteIndexes:
		return h.handleSiteCheckConfigsDeleteIndexes(ctx, req.Params)
	case nodeserver.ActionSiteCheckConfigsDeleteAll:
		return h.handleSiteCheckConfigsDeleteAll(ctx, req.Params)
	case nodeserver.ActionSiteCheckConfigsByIndex:
		return h.handleSiteCheckConfigsByIndex(ctx, req.Params)
	case nodeserver.ActionSiteResolveIndex:
		return h.handleSiteResolveIndex(ctx, req.Params)
	case nodeserver.ActionSiteImport:
		return h.handleSiteImport(ctx, req.Params)
	case nodeserver.ActionSiteInventory:
		return h.handleSiteInventory(ctx, req.Params)
	case nodeserver.ActionInventoryList:
		return h.handleInventoryList(ctx, req.Params)
	case nodeserver.ActionNavigationList:
		return h.handleNavigationList(ctx, req.Params)
	case nodeserver.ActionSnippetImport:
		return h.handleSnippetImport(ctx, req.Params)
	case nodeserver.ActionStreamImport:
		return h.handleStreamImport(ctx, req.Params)
	case nodeserver.ActionAccessListImport:
		return h.handleAccessListImport(ctx, req.Params)
	default:
		return failure("unsupported action " + req.Action)
	}
}

// close releases the node database when the process is done.
func (h *nodeHandler) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.server != nil {
		_ = h.server.Close()
		h.server = nil
	}
	if h.store != nil {
		_ = h.store.Close()
		h.store = nil
	}
}

// bind resolves the node key of one request and binds the process to it.
func (h *nodeHandler) bind(params map[string]any) (string, error) {
	nodeKey, err := nodeserver.NodeKeyFromParamsEnv(params, h.getenv)
	if err != nil {
		return "", err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.nodeKey == "" {
		h.nodeKey = nodeKey
		return nodeKey, nil
	}
	if h.nodeKey != nodeKey {
		return "", fmt.Errorf("module worker is bound to node key %q, request asked for %q", h.nodeKey, nodeKey)
	}
	return nodeKey, nil
}

// storeFor returns the node database, opening it on first use.
func (h *nodeHandler) storeFor(nodeKey string) (*nodeserver.Store, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.store != nil {
		return h.store, nil
	}
	store, err := nodeserver.Open(nodeserver.Config{NodeKey: nodeKey, Getenv: h.getenv})
	if err != nil {
		return nil, err
	}
	h.store = store
	return store, nil
}

// serverFor returns the node handler engine, building it on first use. The
// engine shares the store's connection pool.
func (h *nodeHandler) serverFor(nodeKey string) (*nodeserver.Server, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.server != nil {
		return h.server, nil
	}
	if h.store == nil {
		store, err := nodeserver.Open(nodeserver.Config{NodeKey: nodeKey, Getenv: h.getenv})
		if err != nil {
			return nil, err
		}
		h.store = store
	}
	server, err := nodeserver.NewServer(h.store, h.getenv)
	if err != nil {
		return nil, err
	}
	h.server = server
	return server, nil
}

// handleHTTP executes one request through the node Gin engine.
func (h *nodeHandler) handleHTTP(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	server, err := h.serverFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	return httpEnvelope(server.Serve(ctx, httpParams(params)))
}

// handleSeed upserts the node slice.
func (h *nodeHandler) handleSeed(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return failure("encode db.seed payload: " + err.Error())
	}
	var payload nodeserver.SeedPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return failure("decode db.seed payload: " + err.Error())
	}
	result, err := store.Seed(ctx, payload)
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// handleStatus reports the node database state.
func (h *nodeHandler) handleStatus(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	status, err := store.Status(ctx)
	if err != nil {
		return failure(err.Error())
	}
	return status
}

// handleSiteSnapshot returns the node-owned records a controller reader needs.
// The snapshot never carries file contents.
func (h *nodeHandler) handleSiteSnapshot(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	snapshot, err := store.Snapshot(ctx)
	if err != nil {
		return failure(err.Error())
	}
	return snapshot
}

// handleSiteUpsert creates or takes over the node-owned site row of a path.
func (h *nodeHandler) handleSiteUpsert(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	var payload nodeserver.SiteUpsertParams
	if err := decodeParams(params, &payload); err != nil {
		return failure("decode sites.upsert payload: " + err.Error())
	}
	result, err := store.UpsertSite(ctx, payload)
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// handleSiteDeleteByPath deletes the node-owned site row of a path when its
// managed_by matches.
func (h *nodeHandler) handleSiteDeleteByPath(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	result, err := store.DeleteSiteByPath(ctx, stringParam(params, "path"), stringParam(params, "managed_by"))
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// handleSiteGetByPath returns the node-owned site row of a path. A missing row
// is reported with a stable code so a controller client can distinguish it
// from a module failure.
func (h *nodeHandler) handleSiteGetByPath(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	result, err := store.GetSiteByPath(ctx, stringParam(params, "path"))
	if err != nil {
		envelope := failure(err.Error())
		if errors.Is(err, nodeserver.ErrSiteNotFound) {
			envelope["code"] = nodeserver.CodeSiteNotFound
		}
		return envelope
	}
	return result
}

// handleSiteCheckStateGet returns the health alert transition state of one
// site. A site without a stored state is a successful not-found result.
func (h *nodeHandler) handleSiteCheckStateGet(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	result, err := store.GetSiteCheckState(ctx, stringParam(params, "site_key"))
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// handleSiteCheckStateUpsert creates or updates the health alert transition
// state of one site key.
func (h *nodeHandler) handleSiteCheckStateUpsert(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	var payload nodeserver.SiteCheckStateUpsertParams
	if err := decodeParams(params, &payload); err != nil {
		return failure("decode sitecheck.state_upsert payload: " + err.Error())
	}
	result, err := store.UpsertSiteCheckState(ctx, payload.State)
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// handleSiteCheckConfigsList returns every node-owned site-check config.
func (h *nodeHandler) handleSiteCheckConfigsList(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	result, err := store.ListSiteConfigs(ctx)
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// handleSiteCheckConfigUpsert creates or updates one site-check config.
func (h *nodeHandler) handleSiteCheckConfigUpsert(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	var payload nodeserver.SiteConfigUpsertParams
	if err := decodeParams(params, &payload); err != nil {
		return failure("decode " + nodeserver.ActionSiteCheckConfigUpsert + " payload: " + err.Error())
	}
	result, err := store.UpsertSiteConfig(ctx, payload)
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// handleSiteCheckConfigUpdateFields updates only the named sitelist columns.
func (h *nodeHandler) handleSiteCheckConfigUpdateFields(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	var payload nodeserver.SiteConfigUpdateFieldsParams
	if err := decodeParams(params, &payload); err != nil {
		return failure("decode " + nodeserver.ActionSiteCheckConfigUpdateFields + " payload: " + err.Error())
	}
	result, err := store.UpdateSiteConfigFields(ctx, payload)
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// handleSiteCheckConfigsDeleteIndexes unscoped-deletes the configs of the
// given site indexes.
func (h *nodeHandler) handleSiteCheckConfigsDeleteIndexes(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	var payload struct {
		Indexes []uint64 `json:"indexes"`
	}
	if err := decodeParams(params, &payload); err != nil {
		return failure("decode " + nodeserver.ActionSiteCheckConfigsDeleteIndexes + " payload: " + err.Error())
	}
	result, err := store.DeleteSiteConfigsByIndexes(ctx, payload.Indexes)
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// handleSiteCheckConfigsDeleteAll unscoped-deletes every site-check config.
func (h *nodeHandler) handleSiteCheckConfigsDeleteAll(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	result, err := store.DeleteAllSiteConfigs(ctx)
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// handleSiteCheckConfigsByIndex returns the configs of one site index.
func (h *nodeHandler) handleSiteCheckConfigsByIndex(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	result, err := store.SiteConfigsByIndex(ctx, uint64Param(params, "site_index"))
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// handleSiteResolveIndex returns the site row id of a resolved path, creating
// the row when the node has none.
func (h *nodeHandler) handleSiteResolveIndex(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	result, err := store.ResolveSiteIndex(ctx, nodeserver.SiteResolveIndexParams{
		SiteName: stringParam(params, "site_name"),
		Path:     stringParam(params, "path"),
	})
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// handleSiteImport writes one site file and its node-owned row. A refusal the
// controller maps onto a 4xx response carries a stable code besides the
// message.
func (h *nodeHandler) handleSiteImport(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	var payload nodeserver.SiteImportParams
	if err := decodeParams(params, &payload); err != nil {
		return failure("decode " + nodeserver.ActionSiteImport + " payload: " + err.Error())
	}
	result, err := store.ImportSite(ctx, payload)
	if err != nil {
		envelope := failure(err.Error())
		if code := nodeserver.SiteImportErrorCode(err); code != "" {
			envelope["code"] = code
		}
		return envelope
	}
	return result
}

// handleSiteInventory lists the node-owned site files for the import flow.
func (h *nodeHandler) handleSiteInventory(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	result, err := store.SiteInventory(ctx)
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// handleInventoryList lists every inventoried nginx configuration file of the
// node. It reads the filesystem only and never writes the node database.
func (h *nodeHandler) handleInventoryList(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	result, err := store.InventoryList(ctx)
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// handleNavigationList probes the enabled site URLs of the node for the
// dashboard navigation. It reads the node filesystem and network only, so it
// never opens the node database.
func (h *nodeHandler) handleNavigationList(ctx context.Context, params map[string]any) any {
	if _, err := h.bind(params); err != nil {
		return failure(err.Error())
	}
	result, err := nodeserver.NavigationList(ctx, h.getenv)
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// handleSnippetImport writes one snippet file. A snippet has no row, so the
// action only reports a stable refusal code when the import is refused.
func (h *nodeHandler) handleSnippetImport(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	var payload nodeserver.SnippetImportParams
	if err := decodeParams(params, &payload); err != nil {
		return failure("decode " + nodeserver.ActionSnippetImport + " payload: " + err.Error())
	}
	result, err := store.ImportSnippet(ctx, payload)
	if err != nil {
		envelope := failure(err.Error())
		if code := nodeserver.SnippetImportErrorCode(err); code != "" {
			envelope["code"] = code
		}
		return envelope
	}
	return result
}

// handleStreamImport writes one stream file, recreates the enabled symlink and
// upserts the node-owned stream row.
func (h *nodeHandler) handleStreamImport(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	var payload nodeserver.StreamImportParams
	if err := decodeParams(params, &payload); err != nil {
		return failure("decode " + nodeserver.ActionStreamImport + " payload: " + err.Error())
	}
	result, err := store.ImportStream(ctx, payload)
	if err != nil {
		envelope := failure(err.Error())
		if code := nodeserver.StreamImportErrorCode(err); code != "" {
			envelope["code"] = code
		}
		return envelope
	}
	return result
}

// handleAccessListImport writes one rendered access-list file and upserts its
// node-owned row by slug. The controller supplies the normalized row values it
// parsed from the file.
func (h *nodeHandler) handleAccessListImport(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	var payload nodeserver.AccessListImportParams
	if err := decodeParams(params, &payload); err != nil {
		return failure("decode " + nodeserver.ActionAccessListImport + " payload: " + err.Error())
	}
	result, err := store.ImportAccessList(ctx, payload)
	if err != nil {
		envelope := failure(err.Error())
		if code := nodeserver.AccessListImportErrorCode(err); code != "" {
			envelope["code"] = code
		}
		return envelope
	}
	return result
}

// handleReset removes the node-owned records. It is a test and debug action.
func (h *nodeHandler) handleReset(ctx context.Context, params map[string]any) any {
	nodeKey, err := h.bind(params)
	if err != nil {
		return failure(err.Error())
	}
	store, err := h.storeFor(nodeKey)
	if err != nil {
		return failure(err.Error())
	}
	result, err := store.Reset(ctx)
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// httpEnvelope renders one handler response. The body is always base64 encoded
// so a binary body and a JSON body travel the same way.
func httpEnvelope(response moduleapi.Response) map[string]any {
	headers := make(map[string]string, len(response.Headers))
	for name, value := range response.Headers {
		headers[name] = value
	}
	envelope := map[string]any{
		"ok":           true,
		"status":       response.Status,
		"content_type": response.ContentType,
		"headers":      headers,
		"body":         base64.StdEncoding.EncodeToString(response.Body),
		"base64":       true,
	}
	if len(response.HeaderValues) > 0 {
		envelope["header_values"] = response.HeaderValues
	}
	if response.SensitiveRequest {
		envelope["sensitive_request"] = true
	}
	if response.SensitiveResponse {
		envelope["sensitive_response"] = true
	}
	return envelope
}

// httpParams maps the action payload to the handler parameters.
func httpParams(params map[string]any) moduleapi.Params {
	return moduleapi.Params{
		Method:            stringParam(params, "method"),
		Path:              stringParam(params, "path"),
		Query:             stringParam(params, "query"),
		Body:              stringParam(params, "body"),
		ReadOnlyToken:     boolParam(params, "read_only_token"),
		VerifiedTwoFactor: boolParam(params, "verified_two_factor"),
		Legacy:            boolParam(params, "legacy"),
		User:              uint64Param(params, "user"),
	}
}

// decodeParams maps the generic action payload onto a typed struct. The
// payload already travelled as JSON, so it is marshalled again instead of
// switching on every field type.
func decodeParams(params map[string]any, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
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

// uint64Param reads an unsigned integer parameter from a JSON number or a
// decimal string.
func uint64Param(params map[string]any, key string) uint64 {
	switch value := params[key].(type) {
	case float64:
		if value < 0 || value != float64(uint64(value)) {
			return 0
		}
		return uint64(value)
	case int:
		if value < 0 {
			return 0
		}
		return uint64(value)
	case int64:
		if value < 0 {
			return 0
		}
		return uint64(value)
	case uint64:
		return value
	case json.Number:
		parsed, err := strconv.ParseUint(value.String(), 10, 64)
		if err != nil {
			return 0
		}
		return parsed
	case string:
		parsed, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
		if err != nil {
			return 0
		}
		return parsed
	default:
		return 0
	}
}

// failure builds the error envelope of the protocol.
func failure(message string) map[string]any {
	return map[string]any{"ok": false, "error": message}
}
