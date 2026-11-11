package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certnode"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeseed"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
)

const (
	// ModuleName is the node module that owns the certificate records.
	ModuleName = nodeseed.ModuleName
	// ActionList returns one page of node certificate records.
	ActionList = "certs.list"
	// ActionGet returns one node certificate record selected by legacy id.
	ActionGet = nodeseed.ActionGet
	// ActionGetByPath returns the newest node certificate record configured for
	// an ssl_certificate path, or the certificate_not_found code.
	ActionGetByPath = "certs.get_by_path"
	// ActionExport returns the PEM certificate and private key recorded on the
	// node for one certificate record.
	ActionExport = "certs.export"
	// ActionDelete removes one certificate record and, when asked, its
	// recorded files.
	ActionDelete = "certs.delete"
	// ActionCreate creates one certificate record on the node. The node
	// allocates the uid and the transitional legacy id.
	ActionCreate = "certs.create"
	// ActionUpdate replaces one certificate record selected by uid or legacy id.
	ActionUpdate = "certs.update"

	// DefaultPageSize is the page length when Options.PageSize is unset.
	DefaultPageSize = 20
	// MaxPageSize is the largest page the node list action serves. The module
	// clamps larger values, so the adapter clamps first and reports the page it
	// actually requested.
	MaxPageSize = 500

	// scanPageSize is the page length of a domain-filter scan. It is the
	// module's storage page cap, so a scan needs one action call per 500 node
	// records.
	scanPageSize = 500
	// maxDomainScanPages bounds a domain-filter scan. A node with more records
	// fails with ErrDomainScanLimit instead of returning a truncated total.
	maxDomainScanPages = 20
)

// ErrInvalidLegacyID reports a Get call with an unusable transitional id: zero
// or beyond the signed integer range the module decodes.
var ErrInvalidLegacyID = errors.New("certificate legacy id must be greater than zero")

// ErrNotFound reports that the node does not own a record with the requested
// legacy id or ssl_certificate path.
var ErrNotFound = errors.New("certificate record not found on the node")

// ErrInvalidPath reports a GetByPath call without a usable path.
var ErrInvalidPath = errors.New("certificate ssl_certificate path is required")

// ErrDomainScanLimit reports that a domain-filter scan exceeded the adapter
// bound. The node list action has no domain filter; a larger node needs one.
var ErrDomainScanLimit = errors.New("domain filter scan limit exceeded")

// Runner executes one module action. The production implementation is
// nodeseed.RunnerFunc(nodemodule.Run); tests provide a fake.
type Runner = nodeseed.Runner

// EnsureModule installs or activates a module on the selected node.
// nodemodule.Ensure is the production implementation.
type EnsureModule func(ctx context.Context, node *model.Node, client *agentclient.Client, name string) error

// Options selects one page of certificate records.
type Options struct {
	// Page is the 1-based page number. Values below one use page one.
	Page int
	// PageSize is the page length. Zero uses DefaultPageSize and values above
	// MaxPageSize are clamped.
	PageSize int
	// Name filters records whose name contains the value (name_like).
	Name string
	// Domain filters records whose domains contain the value. The node list
	// action has no domain filter, so List scans the node list pages itself;
	// see the package documentation.
	Domain string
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

// Client reads certificate records from the local full core or from a runtime
// node through the cert-store-node module.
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

// List reads one page of certificate records from the selected node.
//
// The module is activated and the node database is seeded first (metadata
// only), so the read never depends on the controller certificate table. The
// returned page is mapped to the controller HTTP shape with id = legacy id.
func List(ctx context.Context, node *model.Node, client *agentclient.Client, options Options) (ListResult, error) {
	return defaultClient.List(ctx, node, client, options)
}

// List reads one page of certificate records from the selected node.
func (c *Client) List(ctx context.Context, node *model.Node, client *agentclient.Client, options Options) (ListResult, error) {
	if c == nil {
		return ListResult{}, errors.New("certificate node api client is nil")
	}
	page, pageSize := normalizePagination(options.Page, options.PageSize)
	nodeKey, err := c.prepare(ctx, node, client)
	if err != nil {
		return ListResult{}, err
	}
	if strings.TrimSpace(options.Domain) != "" {
		return c.listByDomain(ctx, node, client, nodeKey, page, pageSize, options)
	}
	offset := (page - 1) * pageSize
	raw, err := c.run.Run(ctx, node, client, ModuleName, ActionList, listParams(nodeKey, options.Name, pageSize, offset))
	if err != nil {
		return ListResult{}, fmt.Errorf("list certificates on node %s: %w", nodeKey, err)
	}
	data, total, err := decodeList(raw, nodeKey)
	if err != nil {
		return ListResult{}, err
	}
	if total == nil {
		// certs.list returns only the page: the rows known through this page
		// are the best available total. The value is exact when the page is
		// partial and a lower bound when it is full.
		bestEffort := int64(offset + len(data))
		total = &bestEffort
	}
	if *total < 0 {
		return ListResult{}, fmt.Errorf("node %s returned a negative certificate total: %d", nodeKey, *total)
	}
	return newListResult(data, *total, page, pageSize), nil
}

// Get reads one certificate record from the selected node by its transitional
// legacy id. The node is activated and seeded first, like List.
func Get(ctx context.Context, node *model.Node, client *agentclient.Client, legacyID uint64) (Certificate, error) {
	return defaultClient.Get(ctx, node, client, legacyID)
}

// Get reads one certificate record from the selected node by its transitional
// legacy id.
func (c *Client) Get(ctx context.Context, node *model.Node, client *agentclient.Client, legacyID uint64) (Certificate, error) {
	if c == nil {
		return Certificate{}, errors.New("certificate node api client is nil")
	}
	if legacyID == 0 {
		return Certificate{}, ErrInvalidLegacyID
	}
	if legacyID > uint64(math.MaxInt64) {
		return Certificate{}, fmt.Errorf("%w: %d is beyond the signed integer range", ErrInvalidLegacyID, legacyID)
	}
	nodeKey, err := c.prepare(ctx, node, client)
	if err != nil {
		return Certificate{}, err
	}
	raw, err := c.run.Run(ctx, node, client, ModuleName, ActionGet, map[string]any{
		"node_key":  nodeKey,
		"legacy_id": int64(legacyID),
	})
	if err != nil {
		return Certificate{}, fmt.Errorf("read certificate %d from node %s: %w", legacyID, nodeKey, err)
	}
	if actionErr := nodeseed.ModuleActionError(raw); actionErr != nil {
		if nodeseed.IsRecordNotFound(actionErr) {
			return Certificate{}, fmt.Errorf("%w: legacy id %d on node %s", ErrNotFound, legacyID, nodeKey)
		}
		return Certificate{}, fmt.Errorf("read certificate %d from node %s: %w", legacyID, nodeKey, actionErr)
	}
	var envelope getEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return Certificate{}, fmt.Errorf("decode certificate %d of node %s: %w", legacyID, nodeKey, err)
	}
	if envelope.Certificate == nil {
		return Certificate{}, fmt.Errorf("%w: legacy id %d on node %s", ErrNotFound, legacyID, nodeKey)
	}
	certificate, err := mapRecord(*envelope.Certificate, nodeKey)
	if err != nil {
		return Certificate{}, fmt.Errorf("map certificate %d of node %s: %w", legacyID, nodeKey, err)
	}
	if certificate.LegacyID != legacyID {
		return Certificate{}, fmt.Errorf("node %s returned certificate %d for legacy id %d", nodeKey, certificate.LegacyID, legacyID)
	}
	return certificate, nil
}

// Export reads the PEM certificate and private key of one certificate record
// from the selected node by its transitional legacy id. It activates the module
// and seeds the node database exactly like Get, and reports a missing record as
// ErrNotFound. The returned PEMs are the contents of the certificate files
// recorded on the node; sealed material is never involved.
func Export(ctx context.Context, node *model.Node, client *agentclient.Client, legacyID uint64) (string, string, error) {
	return defaultClient.Export(ctx, node, client, legacyID)
}

// Export reads the PEM certificate and private key of one certificate record.
func (c *Client) Export(ctx context.Context, node *model.Node, client *agentclient.Client, legacyID uint64) (string, string, error) {
	if c == nil {
		return "", "", errors.New("certificate node api client is nil")
	}
	if legacyID == 0 {
		return "", "", ErrInvalidLegacyID
	}
	if legacyID > uint64(math.MaxInt64) {
		return "", "", fmt.Errorf("%w: %d is beyond the signed integer range", ErrInvalidLegacyID, legacyID)
	}
	nodeKey, err := c.prepare(ctx, node, client)
	if err != nil {
		return "", "", err
	}
	raw, err := c.run.Run(ctx, node, client, ModuleName, ActionExport, map[string]any{
		"node_key":    nodeKey,
		"legacy_id":   int64(legacyID),
		"include_key": true,
	})
	if err != nil {
		return "", "", fmt.Errorf("export certificate %d from node %s: %w", legacyID, nodeKey, err)
	}
	if actionErr := nodeseed.ModuleActionError(raw); actionErr != nil {
		if nodeseed.IsRecordNotFound(actionErr) {
			return "", "", fmt.Errorf("%w: legacy id %d on node %s", ErrNotFound, legacyID, nodeKey)
		}
		return "", "", fmt.Errorf("export certificate %d from node %s: %w", legacyID, nodeKey, actionErr)
	}
	var envelope exportEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return "", "", fmt.Errorf("decode certificate export %d of node %s: %w", legacyID, nodeKey, err)
	}
	if strings.TrimSpace(envelope.CertificatePEM) == "" {
		return "", "", fmt.Errorf("%w: legacy id %d on node %s", ErrNotFound, legacyID, nodeKey)
	}
	return envelope.CertificatePEM, envelope.KeyPEM, nil
}

// DeleteResult is the certs.delete result. It reports the deleted node
// identity and the file cleanup the node performed.
type DeleteResult struct {
	// UID is the external identity of the deleted record.
	UID string `json:"uid"`
	// DeletedFiles lists the recorded files the node removed.
	DeletedFiles []string `json:"deleted_files"`
	// DeletedDir is the self-signed certificate directory the node removed.
	DeletedDir string `json:"deleted_dir,omitempty"`
}

// Delete removes one certificate record from the selected node by its
// transitional legacy id. It activates the module and seeds the node database
// exactly like Get. allowedRoots bounds the file removal on the node: a
// recorded certificate or key file is removed only when it stays under one of
// the roots, and an empty list keeps every file. A missing record is reported
// as ErrNotFound.
func Delete(ctx context.Context, node *model.Node, client *agentclient.Client, legacyID uint64, allowedRoots []string) (DeleteResult, error) {
	return defaultClient.Delete(ctx, node, client, legacyID, allowedRoots)
}

// Delete removes one certificate record from the selected node.
func (c *Client) Delete(ctx context.Context, node *model.Node, client *agentclient.Client, legacyID uint64, allowedRoots []string) (DeleteResult, error) {
	if c == nil {
		return DeleteResult{}, errors.New("certificate node api client is nil")
	}
	if legacyID == 0 {
		return DeleteResult{}, ErrInvalidLegacyID
	}
	if legacyID > uint64(math.MaxInt64) {
		return DeleteResult{}, fmt.Errorf("%w: %d is beyond the signed integer range", ErrInvalidLegacyID, legacyID)
	}
	nodeKey, err := c.prepare(ctx, node, client)
	if err != nil {
		return DeleteResult{}, err
	}
	params := map[string]any{
		"node_key":  nodeKey,
		"legacy_id": int64(legacyID),
	}
	if roots := nonEmptyRoots(allowedRoots); len(roots) > 0 {
		// delete_files is only requested with a non-empty root set: the node
		// never removes a path without a caller-provided boundary.
		params["delete_files"] = true
		params["allowed_roots"] = roots
	}
	raw, err := c.run.Run(ctx, node, client, ModuleName, ActionDelete, params)
	if err != nil {
		return DeleteResult{}, fmt.Errorf("delete certificate %d on node %s: %w", legacyID, nodeKey, err)
	}
	if actionErr := nodeseed.ModuleActionError(raw); actionErr != nil {
		if moduleReportedNotFound(raw, actionErr) {
			return DeleteResult{}, fmt.Errorf("%w: legacy id %d on node %s", ErrNotFound, legacyID, nodeKey)
		}
		return DeleteResult{}, fmt.Errorf("delete certificate %d on node %s: %w", legacyID, nodeKey, actionErr)
	}
	var envelope deleteEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return DeleteResult{}, fmt.Errorf("decode certificate deletion %d of node %s: %w", legacyID, nodeKey, err)
	}
	if strings.TrimSpace(envelope.UID) == "" {
		return DeleteResult{}, fmt.Errorf("node %s reported a delete of legacy id %d without a uid", nodeKey, legacyID)
	}
	return DeleteResult{
		UID:          envelope.UID,
		DeletedFiles: nonNilStrings(envelope.DeletedFiles),
		DeletedDir:   envelope.DeletedDir,
	}, nil
}

// nonEmptyRoots returns the allowed roots without blank entries.
func nonEmptyRoots(roots []string) []string {
	out := make([]string, 0, len(roots))
	for _, root := range roots {
		if root = strings.TrimSpace(root); root != "" {
			out = append(out, root)
		}
	}
	return out
}

// GetByPath reads the node-owned certificate record configured for one
// ssl_certificate path. It prepares the module and seeds the node database
// exactly like Get, so a first call can activate and seed the module before the
// read. A node that holds no record for the path is reported as ErrNotFound.
func GetByPath(ctx context.Context, node *model.Node, client *agentclient.Client, path string) (Certificate, error) {
	return defaultClient.GetByPath(ctx, node, client, path)
}

// GetByPath reads the node-owned certificate record configured for one
// ssl_certificate path.
func (c *Client) GetByPath(ctx context.Context, node *model.Node, client *agentclient.Client, path string) (Certificate, error) {
	if c == nil {
		return Certificate{}, errors.New("certificate node api client is nil")
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return Certificate{}, ErrInvalidPath
	}
	nodeKey, err := c.prepare(ctx, node, client)
	if err != nil {
		return Certificate{}, err
	}
	raw, err := c.run.Run(ctx, node, client, ModuleName, ActionGetByPath, map[string]any{
		"node_key": nodeKey,
		"path":     path,
	})
	if err != nil {
		return Certificate{}, fmt.Errorf("read certificate at path %q from node %s: %w", path, nodeKey, err)
	}
	if actionErr := nodeseed.ModuleActionError(raw); actionErr != nil {
		if moduleReportedNotFound(raw, actionErr) {
			return Certificate{}, fmt.Errorf("%w: ssl_certificate_path %q on node %s", ErrNotFound, path, nodeKey)
		}
		return Certificate{}, fmt.Errorf("read certificate at path %q from node %s: %w", path, nodeKey, actionErr)
	}
	var envelope getEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return Certificate{}, fmt.Errorf("decode certificate at path %q of node %s: %w", path, nodeKey, err)
	}
	if envelope.Certificate == nil {
		return Certificate{}, fmt.Errorf("%w: ssl_certificate_path %q on node %s", ErrNotFound, path, nodeKey)
	}
	certificate, err := mapRecord(*envelope.Certificate, nodeKey)
	if err != nil {
		return Certificate{}, fmt.Errorf("map certificate at path %q of node %s: %w", path, nodeKey, err)
	}
	if certificate.SSLCertificatePath != path {
		return Certificate{}, fmt.Errorf("node %s returned certificate at path %q for path %q",
			nodeKey, certificate.SSLCertificatePath, path)
	}
	return certificate, nil
}

// moduleReportedNotFound reports whether a failed module result means the node
// holds no matching record. The stable code is authoritative; the textual
// not-found check keeps a module that predates the code readable.
func moduleReportedNotFound(raw []byte, actionErr error) bool {
	var failure struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(raw, &failure) == nil && failure.Code == certnode.CodeCertificateNotFound {
		return true
	}
	return nodeseed.IsRecordNotFound(actionErr)
}

// prepare activates the module and seeds the node database. The returned node
// key selects the node database inside the module: "0" for the local full core,
// the decimal node id for a runtime node.
func (c *Client) prepare(ctx context.Context, node *model.Node, client *agentclient.Client) (string, error) {
	if err := c.ensureModule(ctx, node, client, ModuleName); err != nil {
		return "", fmt.Errorf("activate %s module: %w", ModuleName, err)
	}
	nodeKey := nodeseed.LocalNodeKey
	if localTarget(node) {
		if err := c.seeder.EnsureLocalSeeded(ctx); err != nil {
			return "", fmt.Errorf("seed local node database: %w", err)
		}
		return nodeKey, nil
	}
	if node.ID == 0 {
		// Node key zero is the local full core. A runtime node without an id
		// would address the local database through the remote module.
		return "", errors.New("runtime node id is required")
	}
	nodeKey = nodeseed.NodeKey(node.ID)
	if err := c.seeder.EnsureNodeSeeded(ctx, node, client); err != nil {
		return "", fmt.Errorf("seed node %s database: %w", nodeKey, err)
	}
	return nodeKey, nil
}

// listByDomain filters the node records by domain. The node list action has no
// domain filter, so the adapter walks the list pages and applies the filter to
// the mapped records; page offsets and the total then describe the filtered
// set.
func (c *Client) listByDomain(ctx context.Context, node *model.Node, client *agentclient.Client, nodeKey string, page, pageSize int, options Options) (ListResult, error) {
	matches := make([]Certificate, 0)
	for scanPage := 0; scanPage < maxDomainScanPages; scanPage++ {
		offset := scanPage * scanPageSize
		raw, err := c.run.Run(ctx, node, client, ModuleName, ActionList, listParams(nodeKey, options.Name, scanPageSize, offset))
		if err != nil {
			return ListResult{}, fmt.Errorf("list certificates on node %s: %w", nodeKey, err)
		}
		data, _, err := decodeList(raw, nodeKey)
		if err != nil {
			return ListResult{}, err
		}
		for _, certificate := range data {
			if domainMatches(certificate.Domains, options.Domain) {
				matches = append(matches, certificate)
			}
		}
		if len(data) < scanPageSize {
			// The module returned a partial page, so the filtered set is
			// complete and the total is exact.
			return pageOf(matches, page, pageSize), nil
		}
	}
	return ListResult{}, fmt.Errorf("%w: more than %d certificate records on node %s", ErrDomainScanLimit, maxDomainScanPages*scanPageSize, nodeKey)
}

// listEnvelope is the certs.list response shape. Total is optional: the
// current module does not return it, and a future filter-aware total is used
// without an adapter change. Count is intentionally ignored because it is the
// page length, not the filter result size.
type listEnvelope struct {
	Certificates []nodeRecord `json:"certificates"`
	Total        *int64       `json:"total"`
}

// getEnvelope is the certs.get response shape.
type getEnvelope struct {
	Certificate *nodeRecord `json:"certificate"`
}

// exportEnvelope is the certs.export response shape. The PEM fields are the
// recorded file contents the node returns for one certificate record.
type exportEnvelope struct {
	UID            string `json:"uid"`
	CertificatePEM string `json:"certificate_pem"`
	KeyPEM         string `json:"key_pem"`
}

// deleteEnvelope is the certs.delete response shape. The skip reasons stay on
// the node: the controller only needs the deleted identity and cleanup paths.
type deleteEnvelope struct {
	UID          string   `json:"uid"`
	DeletedFiles []string `json:"deleted_files"`
	DeletedDir   string   `json:"deleted_dir"`
}

// decodeList validates and decodes one certs.list result and maps every
// record.
func decodeList(raw []byte, nodeKey string) ([]Certificate, *int64, error) {
	if actionErr := nodeseed.ModuleActionError(raw); actionErr != nil {
		return nil, nil, fmt.Errorf("list certificates on node %s: %w", nodeKey, actionErr)
	}
	var envelope listEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, nil, fmt.Errorf("decode certificate list of node %s: %w", nodeKey, err)
	}
	data := make([]Certificate, 0, len(envelope.Certificates))
	for _, record := range envelope.Certificates {
		certificate, err := mapRecord(record, nodeKey)
		if err != nil {
			return nil, nil, fmt.Errorf("map certificate %s of node %s: %w", record.UID, nodeKey, err)
		}
		data = append(data, certificate)
	}
	return data, envelope.Total, nil
}

// listParams renders the certs.list action parameters.
func listParams(nodeKey, name string, limit, offset int) map[string]any {
	params := map[string]any{
		"node_key": nodeKey,
		"limit":    limit,
		"offset":   offset,
	}
	if name = strings.TrimSpace(name); name != "" {
		params["name_like"] = name
	}
	return params
}

// normalizePagination applies the adapter page bounds.
func normalizePagination(page, pageSize int) (int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = DefaultPageSize
	}
	if pageSize > MaxPageSize {
		pageSize = MaxPageSize
	}
	return page, pageSize
}

// newListResult renders one page of an unfiltered (or module-filtered) list.
func newListResult(data []Certificate, total int64, page, pageSize int) ListResult {
	return ListResult{
		Data:       data,
		Total:      total,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: totalPages(total, pageSize),
	}
}

// pageOf slices the filtered set to the requested page.
func pageOf(matches []Certificate, page, pageSize int) ListResult {
	total := int64(len(matches))
	start := (page - 1) * pageSize
	if start > len(matches) {
		start = len(matches)
	}
	end := start + pageSize
	if end > len(matches) {
		end = len(matches)
	}
	return newListResult(matches[start:end], total, page, pageSize)
}

// totalPages returns the page count for a total, rounding up.
func totalPages(total int64, pageSize int) int64 {
	if pageSize <= 0 || total <= 0 {
		return 0
	}
	pages := total / int64(pageSize)
	if total%int64(pageSize) != 0 {
		pages++
	}
	return pages
}

// domainMatches reports whether any domain of the record contains the filter,
// case-insensitively. The controller domain filter is a LIKE match, so a
// substring match is the closest node-side equivalent.
func domainMatches(domains []string, filter string) bool {
	filter = strings.ToLower(strings.TrimSpace(filter))
	if filter == "" {
		return true
	}
	for _, domain := range domains {
		if strings.Contains(strings.ToLower(domain), filter) {
			return true
		}
	}
	return false
}

// localTarget reports whether the selected target is the local full core. A
// non-runtime node row is served by the local module host, matching
// nodemodule.IsRemote.
func localTarget(node *model.Node) bool {
	return node == nil || node.Kind != model.NodeKindRuntime
}
