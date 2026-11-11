package nodehttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/cert"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodescope"
	"github.com/0xJacky/Nginx-UI/internal/site"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/spf13/cast"
	cosyModel "github.com/uozi-tech/cosy/model"
	cosySettings "github.com/uozi-tech/cosy/settings"
)

// Client reads certificate records from a node module. nodeapi.Default is the
// production implementation; tests provide a fake so the handlers can run
// without an agent or a node database.
type Client interface {
	// List returns one page of certificate records of the selected node.
	List(ctx context.Context, node *model.Node, client *agentclient.Client, options nodeapi.Options) (nodeapi.ListResult, error)
	// Get returns one certificate record selected by its transitional legacy
	// integer id.
	Get(ctx context.Context, node *model.Node, client *agentclient.Client, legacyID uint64) (nodeapi.Certificate, error)
	// Export returns the PEM certificate and private key recorded on the node
	// for one certificate record.
	Export(ctx context.Context, node *model.Node, client *agentclient.Client, legacyID uint64) (string, string, error)
	// Delete removes one certificate record and, when allowedRoots is not
	// empty, the recorded files that stay under one of the roots.
	Delete(ctx context.Context, node *model.Node, client *agentclient.Client, legacyID uint64, allowedRoots []string) (nodeapi.DeleteResult, error)
	// GetByPath returns the node record configured for one ssl_certificate
	// path, or nodeapi.ErrNotFound when the node holds no such record.
	GetByPath(ctx context.Context, node *model.Node, client *agentclient.Client, path string) (nodeapi.Certificate, error)
	// Create creates one certificate record from the controller write payload.
	Create(ctx context.Context, node *model.Node, client *agentclient.Client, request nodeapi.CertificateWrite) (nodeapi.Certificate, error)
	// Update replaces one certificate record selected by its transitional
	// legacy id.
	Update(ctx context.Context, node *model.Node, client *agentclient.Client, legacyID uint64, request nodeapi.CertificateWrite) (nodeapi.Certificate, error)
}

// Dependencies are the seams of a Dispatcher. The zero value uses the
// production implementation.
type Dependencies struct {
	// Client asks the node module for certificate records.
	Client Client
	// LoadNode loads a runtime node row by id.
	LoadNode func(id uint64) (*model.Node, error)
	// NewClient creates the agent client of a runtime node.
	NewClient func(node *model.Node) (*agentclient.Client, error)
	// SyncReplicas replicates a written certificate to its sync nodes.
	// cert.SyncToRemoteServer is the default; it is a seam because it reads the
	// controller filesystem and the local node snapshot.
	SyncReplicas func(cert *model.Cert) error
	// TestConfig validates the nginx configuration after a certificate file
	// write. nginx.Control(nginx.TestConfig) is the default; the seam keeps a
	// unit test independent of a running nginx.
	TestConfig func() error
	// Reload makes nginx load the written certificate files.
	// nginx.Control(nginx.Reload) is the default.
	Reload func() error
}

// Dispatcher serves the certificate read routes from the certificate node
// module of the selected node.
type Dispatcher struct {
	client       Client
	loadNode     func(id uint64) (*model.Node, error)
	newClient    func(node *model.Node) (*agentclient.Client, error)
	syncReplicas func(cert *model.Cert) error
	testConfig   func() error
	reload       func() error
}

// NewDispatcher returns a dispatcher for the given dependencies.
func NewDispatcher(deps Dependencies) *Dispatcher {
	client := deps.Client
	if client == nil {
		client = nodeapi.Default()
	}
	loadNode := deps.LoadNode
	if loadNode == nil {
		loadNode = func(id uint64) (*model.Node, error) {
			n := query.Node
			return n.Where(n.ID.Eq(id)).First()
		}
	}
	newClient := deps.NewClient
	if newClient == nil {
		newClient = agentclient.New
	}
	syncReplicas := deps.SyncReplicas
	if syncReplicas == nil {
		syncReplicas = cert.SyncToRemoteServer
	}
	testConfig := deps.TestConfig
	if testConfig == nil {
		testConfig = defaultTestConfig
	}
	reload := deps.Reload
	if reload == nil {
		reload = defaultReload
	}
	return &Dispatcher{
		client:       client,
		loadNode:     loadNode,
		newClient:    newClient,
		syncReplicas: syncReplicas,
		testConfig:   testConfig,
		reload:       reload,
	}
}

// defaultTestConfig validates the nginx configuration of the local target. It
// is the production implementation of Dependencies.TestConfig.
func defaultTestConfig() error {
	if result := nginx.Control(nginx.TestConfig); result.IsError() {
		return result.GetError()
	}
	return nil
}

// defaultReload makes the local nginx load the written configuration. It is the
// production implementation of Dependencies.Reload.
func defaultReload() error {
	if result := nginx.Control(nginx.Reload); result.IsError() {
		return result.GetError()
	}
	return nil
}

// defaultDispatcher is the process-wide dispatcher used by the package
// handlers.
var defaultDispatcher = NewDispatcher(Dependencies{})

// ServeList serves GET /api/certs from the selected node's certificate module.
func ServeList(c *gin.Context) {
	defaultDispatcher.ServeList(c)
}

// ServeGet serves GET /api/certs/:id from the selected node's certificate
// module.
func ServeGet(c *gin.Context) {
	defaultDispatcher.ServeGet(c)
}

// ServeDelete serves DELETE /api/certs/:id from the selected node's
// certificate module.
func ServeDelete(c *gin.Context) {
	defaultDispatcher.ServeDelete(c)
}

// ServeList serves one list request. The node and client are nil for the local
// full core, matching the nodemodule dispatch convention.
func (d *Dispatcher) ServeList(c *gin.Context) {
	node, client, err := d.target(c)
	if err != nil {
		writeServerError(c, "resolve the certificate node", err)
		return
	}
	options := listOptions(c)
	result, err := d.client.List(c.Request.Context(), node, client, options)
	if err != nil {
		writeListError(c, err)
		return
	}
	respondList(c, result, options, node != nil)
}

// ServeGet serves one detail request. The id is the transitional integer id:
// the path parameter, or the context id the mutation handlers set.
func (d *Dispatcher) ServeGet(c *gin.Context) {
	id := certificateID(c)
	if id == 0 {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
			"code":    http.StatusBadRequest,
			"message": "certificate id must be a positive integer",
		})
		return
	}
	node, client, err := d.target(c)
	if err != nil {
		writeServerError(c, "resolve the certificate node", err)
		return
	}
	certificate, err := d.client.Get(c.Request.Context(), node, client, id)
	if err != nil {
		writeGetError(c, err)
		return
	}
	respondGet(c, certificate, node != nil)
}

// ServeDelete serves one delete request. The id is the transitional integer id
// of the record. The controller computes the allowed roots here, so the node
// can only remove recorded files that stay inside the nginx configuration
// directories; the response keeps the current remove handler shape.
func (d *Dispatcher) ServeDelete(c *gin.Context) {
	id := certificateID(c)
	if id == 0 {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
			"code":    http.StatusBadRequest,
			"message": "certificate id must be a positive integer",
		})
		return
	}
	node, client, err := d.target(c)
	if err != nil {
		writeServerError(c, "resolve the certificate node", err)
		return
	}
	if _, err := d.client.Delete(c.Request.Context(), node, client, id, certificateAllowedRoots()); err != nil {
		writeDeleteError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// target resolves the node and agent client of the selected target. The local
// full core is nil/nil, so the action runs against the local node database.
func (d *Dispatcher) target(c *gin.Context) (*model.Node, *agentclient.Client, error) {
	nodeID, runtime := nodescope.RuntimeNodeID(c)
	if !runtime {
		return nil, nil, nil
	}
	node, err := d.loadNode(nodeID)
	if err != nil {
		return nil, nil, fmt.Errorf("load node %d: %w", nodeID, err)
	}
	if node == nil {
		return nil, nil, fmt.Errorf("load node %d: node not found", nodeID)
	}
	client, err := d.newClient(node)
	if err != nil {
		return nil, nil, fmt.Errorf("create agent client for node %d: %w", nodeID, err)
	}
	return node, client, nil
}

// certificateID returns the transitional integer id of the request. A
// mutation handler sets the resolved id on the context after a write, so the
// context value takes precedence over the path parameter, matching the old
// handler.
func certificateID(c *gin.Context) uint64 {
	id := cast.ToUint64(c.Param("id"))
	if contextID, ok := c.Get("id"); ok {
		id = cast.ToUint64(contextID)
	}
	return id
}

// listOptions renders the adapter options from the query string. The page
// defaults to one, the page size to the configured list page size, and the page
// size is clamped to the adapter bounds.
func listOptions(c *gin.Context) nodeapi.Options {
	page := cast.ToInt(c.Query("page"))
	if page < 1 {
		page = 1
	}
	pageSize := cosySettings.AppSettings.PageSize
	if raw := c.Query("page_size"); raw != "" {
		if parsed := cast.ToInt(raw); parsed > 0 {
			pageSize = parsed
		}
	}
	if pageSize <= 0 {
		pageSize = nodeapi.DefaultPageSize
	}
	if pageSize > nodeapi.MaxPageSize {
		pageSize = nodeapi.MaxPageSize
	}
	return nodeapi.Options{
		Page:     page,
		PageSize: pageSize,
		Name:     c.Query("name"),
		Domain:   c.Query("domain"),
	}
}

// respondList writes one list page. The local full core runs the shared
// transformer so the response keeps the file-backed fields of the old handler;
// a runtime node answers the model fields only because it cannot read the
// controller filesystem.
func respondList(c *gin.Context, result nodeapi.ListResult, options nodeapi.Options, runtime bool) {
	data := make([]certstore.APICertificate, 0, len(result.Data))
	var usageIndex *site.CertificateUsageIndex
	if !runtime {
		usageIndex = site.BuildCertificateUsageIndex()
	}
	for index := range result.Data {
		certModel := nodeCertificate(&result.Data[index])
		if runtime {
			data = append(data, certstore.APICertificate{Cert: certModel})
			continue
		}
		certificate := certstore.Transformer(certModel)
		certificate.UsedBy = usageIndex.Lookup(certModel.SSLCertificatePath)
		redactReadOnlyServiceTokenKey(c, certificate)
		data = append(data, *certificate)
	}
	// The adapter reports the page it served. A client that leaves the page
	// fields unset (a test seam) falls back to the page that was requested.
	perPage := result.PageSize
	if perPage <= 0 {
		perPage = options.PageSize
	}
	currentPage := result.Page
	if currentPage <= 0 {
		currentPage = options.Page
	}
	totalPages := result.TotalPages
	if totalPages <= 0 && result.Total > 0 {
		totalPages = cosyModel.TotalPage(result.Total, perPage)
	}
	c.JSON(http.StatusOK, cosyModel.DataList{
		Data: data,
		Pagination: cosyModel.Pagination{
			Total:       result.Total,
			PerPage:     perPage,
			CurrentPage: currentPage,
			TotalPages:  totalPages,
		},
	})
}

// respondGet writes one certificate record. The material policy matches the
// list: only the local full core reads the files through the transformer.
func respondGet(c *gin.Context, certificate nodeapi.Certificate, runtime bool) {
	certModel := nodeCertificate(&certificate)
	if runtime {
		c.JSON(http.StatusOK, certstore.APICertificate{Cert: certModel})
		return
	}
	response := certstore.Transformer(certModel)
	redactReadOnlyServiceTokenKey(c, response)
	c.JSON(http.StatusOK, response)
}

// redactReadOnlyServiceTokenKey hides a stored private key from an api:read
// service token, matching the old detail handler.
func redactReadOnlyServiceTokenKey(c *gin.Context, certificate *certstore.APICertificate) {
	if certificate == nil || certificate.SSLCertificateKey == "" {
		return
	}
	if internalmcp.IsReadOnlyServiceTokenRequest(c) {
		certificate.SSLCertificateKey = settings.RedactedSensitiveValue
	}
}

// writeListError maps one list failure. A node answer that cannot be decoded is
// a server error; every other failure is the module being unavailable or the
// action failing, which answers 409 without a controller fallback.
func writeListError(c *gin.Context, err error) {
	if isDecodeFailure(err) {
		writeServerError(c, "decode the certificate node answer", err)
		return
	}
	writeModuleUnavailable(c, err)
}

// writeGetError maps one detail failure.
func writeGetError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, nodeapi.ErrNotFound):
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
			"code":    http.StatusNotFound,
			"message": "certificate not found on the selected node",
		})
	case errors.Is(err, nodeapi.ErrInvalidLegacyID):
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
			"code":    http.StatusBadRequest,
			"message": "certificate id is not a usable integer id",
		})
	case isDecodeFailure(err):
		writeServerError(c, "decode the certificate node answer", err)
	default:
		writeModuleUnavailable(c, err)
	}
}

// writeDeleteError maps one delete failure. The mapping matches the read
// handlers: a missing record is 404, an unusable id is 400, a malformed node
// answer is 500 and every module or action failure is 409.
func writeDeleteError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, nodeapi.ErrNotFound):
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
			"code":    http.StatusNotFound,
			"message": "certificate not found on the selected node",
		})
	case errors.Is(err, nodeapi.ErrInvalidLegacyID):
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
			"code":    http.StatusBadRequest,
			"message": "certificate id is not a usable integer id",
		})
	case isDecodeFailure(err):
		writeServerError(c, "decode the certificate node answer", err)
	default:
		writeModuleUnavailable(c, err)
	}
}

// certificateAllowedRoots returns the nginx directories a delete may remove a
// recorded certificate file from: the configuration root and its ssl
// directory. Empty and duplicate entries are dropped, and the paths are
// cleaned so the module receives canonical roots.
func certificateAllowedRoots() []string {
	candidates := []string{nginx.GetConfPath(), nginx.GetConfPath("ssl")}
	roots := make([]string, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, root := range candidates {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		root = filepath.Clean(root)
		if _, ok := seen[root]; ok {
			continue
		}
		seen[root] = struct{}{}
		roots = append(roots, root)
	}
	return roots
}

// writeModuleUnavailable answers a request whose certificate module is missing
// or failed. The module owns the records, so the answer is always "unavailable"
// and the controller artifact and table are never a fallback.
func writeModuleUnavailable(c *gin.Context, err error) {
	c.AbortWithStatusJSON(http.StatusConflict, gin.H{
		"code": agentapi.CodeUnsupported,
		"message": fmt.Sprintf(
			"certificates are not available: the %s module is not installed, enabled or active on the selected node: %v",
			nodeapi.ModuleName, err,
		),
	})
}

// writeServerError answers a controller-side or decode failure. It is not an
// availability answer: retrying the same request against the same node would
// not help.
func writeServerError(c *gin.Context, action string, err error) {
	c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
		"code":    http.StatusInternalServerError,
		"message": action + ": " + err.Error(),
	})
}

// isDecodeFailure reports whether the adapter failed to decode the node answer.
// nodeapi has no typed decode error, so this recognises the two prefixes it
// adds. Everything else is a module activation, seed or action failure.
func isDecodeFailure(err error) bool {
	if err == nil {
		return false
	}
	message := err.Error()
	return strings.Contains(message, "decode certificate") ||
		strings.Contains(message, "map certificate")
}
