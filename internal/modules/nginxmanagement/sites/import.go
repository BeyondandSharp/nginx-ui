package sites

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/access_list"
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	certpkg "github.com/0xJacky/Nginx-UI/internal/cert"
	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/siteimport"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
)

// siteImportActions is the local node module an import writes through. The
// test suite replaces it with a fake so no module has to be installed.
type siteImportActions interface {
	Import(ctx context.Context, request siteimport.ImportRequest) (siteimport.Site, error)
	ImportSnippet(ctx context.Context, request siteimport.SnippetImportRequest) (siteimport.Snippet, error)
	ImportStream(ctx context.Context, request siteimport.StreamImportRequest) (siteimport.Stream, error)
	ImportAccessList(ctx context.Context, request siteimport.AccessListImportRequest) (siteimport.AccessList, error)
	Inventory(ctx context.Context) ([]siteimport.Entry, error)
	InventoryAll(ctx context.Context) ([]agentapi.InventoryEntry, error)
}

// siteImportModule targets the local full core (node key 0): imported files and
// node site rows belong to the node, not to the controller.
var siteImportModule siteImportActions = siteimport.Default()

// siteImportSource reads the inventory and one file of the selected runtime
// node. *agentclient.Client is the production implementation; a test replaces
// siteImportTarget with a fake so no agent is needed.
type siteImportSource interface {
	Inventory(ctx context.Context) (*agentapi.Inventory, error)
	ReadNodeFile(ctx context.Context, path string) (*agentapi.FilePayload, error)
}

// siteImportTarget resolves the runtime node and its file source. A local
// request returns a nil source, matching the nodemodule dispatch convention.
var siteImportTarget = func(c *gin.Context) (*model.Node, siteImportSource, error) {
	node, client, err := nodemodule.Target(c)
	if err != nil || client == nil {
		return node, nil, err
	}
	return node, client, nil
}

// GetSiteInventory lists the configuration files an explicit import can adopt.
// A runtime node answers from its agent inventory; the local full core answers
// through the node module, so the controller no longer reports an empty
// inventory for its own nginx tree. Nothing is written back automatically.
func GetSiteInventory(c *gin.Context) {
	_, source, err := siteImportTarget(c)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if source == nil {
		entries, err := siteImportModule.Inventory(c.Request.Context())
		if err != nil {
			cosy.ErrHandler(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"entries": entries})
		return
	}
	inventory, err := source.Inventory(c.Request.Context())
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	entries := make([]any, 0, len(inventory.Entries))
	for _, entry := range inventory.Entries {
		if entry.Kind != "site" {
			continue
		}
		entries = append(entries, entry)
	}
	c.JSON(http.StatusOK, gin.H{"entries": entries})
}

// GetNodeInventory lists every inventoried configuration file. A runtime node
// answers from its agent inventory; the local full core answers through the
// node module, so the controller no longer reports an empty inventory for its
// own nginx tree. Nothing is written back automatically.
func GetNodeInventory(c *gin.Context) {
	_, source, err := siteImportTarget(c)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if source == nil {
		entries, err := siteImportModule.InventoryAll(c.Request.Context())
		if err != nil {
			cosy.ErrHandler(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"entries": entries})
		return
	}
	inventory, err := source.Inventory(c.Request.Context())
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"entries": inventory.Entries})
}

type importSnippetRequest struct {
	Path string `json:"path" binding:"required"`
}

// ImportSnippet adopts one snippet file from the selected runtime node. A
// snippet is file-only, so the controller keeps reading the source file from
// the runtime node and the local node module writes the same file under its
// snippets directory; the node copy stays untouched.
func ImportSnippet(c *gin.Context) {
	var request importSnippetRequest
	if !cosy.BindAndValid(c, &request) {
		return
	}
	_, source, err := siteImportTarget(c)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if source == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "select a runtime node before importing"})
		return
	}
	inventory, err := source.Inventory(c.Request.Context())
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	var entry *nodeSiteEntry
	for _, item := range inventory.Entries {
		if item.Kind == "snippet" && item.Path == request.Path {
			entry = &nodeSiteEntry{Name: item.Name, Path: item.Path, Enabled: item.Enabled}
			break
		}
	}
	if entry == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "file is not in the node inventory"})
		return
	}
	payload, err := source.ReadNodeFile(c.Request.Context(), entry.Path)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	name := filepath.Base(entry.Name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "invalid snippet name"})
		return
	}
	imported, err := siteImportModule.ImportSnippet(c.Request.Context(), siteimport.SnippetImportRequest{
		Name:    name,
		Content: payload.Content,
	})
	if err != nil {
		respondSnippetImportError(c, err)
		return
	}
	moduleaudit.Record("nginx-management", "snippet.import")
	c.JSON(http.StatusOK, gin.H{
		"name":     imported.Name,
		"warnings": siteImportWarnings(payload.Content),
	})
}

type nodeSiteEntry struct {
	Name    string
	Path    string
	Enabled bool
}

type importSiteRequest struct {
	Name        string `json:"name"`
	Path        string `json:"path" binding:"required"`
	Description string `json:"description"`
	NamespaceID uint64 `json:"namespace_id"`
}

// ImportSite adopts one file from the selected runtime node into the local
// node's configuration tree. The selected runtime node is still the source: its
// inventory locates the file and its agent reads the content. The destination
// is the local node module (node key 0), which writes the file, creates the
// enabled symlink and upserts the node-owned site row. The controller writes no
// file and no site row here.
func ImportSite(c *gin.Context) {
	var request importSiteRequest
	if !cosy.BindAndValid(c, &request) {
		return
	}
	node, source, err := siteImportTarget(c)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if source == nil || node == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "select a runtime node before importing"})
		return
	}

	inventory, err := source.Inventory(c.Request.Context())
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	var entry *nodeSiteEntry
	for _, item := range inventory.Entries {
		if item.Kind == "site" && item.Path == request.Path {
			entry = &nodeSiteEntry{Name: item.Name, Path: item.Path, Enabled: item.Enabled}
			break
		}
	}
	if entry == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "file is not in the node inventory"})
		return
	}
	payload, err := source.ReadNodeFile(c.Request.Context(), entry.Path)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	name := filepath.Base(entry.Name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "invalid site name"})
		return
	}
	imported, err := siteImportModule.Import(c.Request.Context(), siteimport.ImportRequest{
		Name:        name,
		Content:     payload.Content,
		Enabled:     entry.Enabled,
		NamespaceID: request.NamespaceID,
		Description: request.Description,
		SyncNodeID:  node.ID,
	})
	if err != nil {
		respondSiteImportError(c, err)
		return
	}
	moduleaudit.Record("nginx-management", "site.import")
	c.JSON(http.StatusOK, gin.H{
		"site": &model.Site{
			Model:       model.Model{ID: imported.ID},
			Path:        imported.Path,
			NamespaceID: imported.NamespaceID,
			Description: imported.Description,
			ManagedBy:   imported.ManagedBy,
		},
		"warnings": siteImportWarnings(payload.Content),
	})
}

// respondSiteImportError keeps the import conflict semantics: an ingress-owned
// site or a different existing file is a conflict, an unsafe name or an empty
// payload is a bad request, and every other failure is reported as-is.
func respondSiteImportError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, siteimport.ErrInvalidName):
		c.JSON(http.StatusBadRequest, gin.H{"message": "invalid site name"})
	case errors.Is(err, siteimport.ErrInvalidContent):
		c.JSON(http.StatusBadRequest, gin.H{"message": "site file is empty"})
	case errors.Is(err, siteimport.ErrManagedByIngress):
		c.JSON(http.StatusConflict, gin.H{"message": "site is managed by an ingress and cannot be imported"})
	case errors.Is(err, siteimport.ErrImportConflict):
		c.JSON(http.StatusConflict, gin.H{"message": "a different site file already exists in the controller; resolve it before importing"})
	default:
		cosy.ErrHandler(c, err)
	}
}

// respondSnippetImportError maps a refused local node snippet import onto the
// legacy controller response: an unsafe name or an empty payload is a bad
// request and a different existing file is a conflict.
func respondSnippetImportError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, siteimport.ErrInvalidSnippetName):
		c.JSON(http.StatusBadRequest, gin.H{"message": "invalid snippet name"})
	case errors.Is(err, siteimport.ErrInvalidSnippetContent):
		c.JSON(http.StatusBadRequest, gin.H{"message": "snippet file is empty"})
	case errors.Is(err, siteimport.ErrSnippetImportConflict):
		c.JSON(http.StatusConflict, gin.H{"message": "a different snippet file already exists in the controller"})
	default:
		cosy.ErrHandler(c, err)
	}
}

// respondStreamImportError keeps the stream import conflict semantics: an
// unsafe name or an empty payload is a bad request and a different existing
// file is a conflict.
func respondStreamImportError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, siteimport.ErrInvalidStreamName):
		c.JSON(http.StatusBadRequest, gin.H{"message": "invalid stream name"})
	case errors.Is(err, siteimport.ErrInvalidStreamContent):
		c.JSON(http.StatusBadRequest, gin.H{"message": "stream file is empty"})
	case errors.Is(err, siteimport.ErrStreamImportConflict):
		c.JSON(http.StatusConflict, gin.H{"message": "a different stream file already exists in the controller"})
	default:
		cosy.ErrHandler(c, err)
	}
}

// respondAccessListImportError keeps the access-list import conflict
// semantics: an invalid slug or an empty payload is a bad request and a
// different existing file or row is a conflict.
func respondAccessListImportError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, siteimport.ErrAccessListInvalidSlug):
		c.JSON(http.StatusBadRequest, gin.H{"message": "access list file name is not a valid slug"})
	case errors.Is(err, siteimport.ErrAccessListInvalidContent):
		c.JSON(http.StatusBadRequest, gin.H{"message": "access list file is empty"})
	case errors.Is(err, siteimport.ErrAccessListImportConflict):
		c.JSON(http.StatusConflict, gin.H{"message": "an access list with this slug already exists in the controller"})
	default:
		cosy.ErrHandler(c, err)
	}
}

var importDirective = regexp.MustCompile(`(?m)^\s*(include|ssl_certificate|ssl_certificate_key)\s+([^;]+);`)

// siteImportWarnings reports references the node config makes to controller
// resources that are not present yet, so an import does not silently produce a
// broken config.
func siteImportWarnings(content string) []string {
	warnings := make([]string, 0)
	db := model.UseDB()
	for _, match := range importDirective.FindAllStringSubmatch(content, -1) {
		directive := match[1]
		value := strings.TrimSpace(strings.Trim(match[2], `"'`))
		switch directive {
		case "include":
			if slug, ok := access_list.SlugFromInclude(value); ok {
				if db == nil {
					continue
				}
				var count int64
				if err := db.Model(&model.AccessList{}).Where("slug = ?", slug).Count(&count).Error; err == nil && count == 0 {
					warnings = append(warnings, "missing access list: "+slug)
				}
				continue
			}
			if index := strings.Index(value, "snippets/"); index >= 0 {
				name := filepath.Base(value[index+len("snippets/"):])
				if _, err := os.Stat(nginx.GetConfPath("snippets", name)); err != nil {
					warnings = append(warnings, "missing snippet: "+name)
				}
			}
		case "ssl_certificate", "ssl_certificate_key":
			if db == nil {
				continue
			}
			var count int64
			if err := db.Model(&model.Cert{}).
				Where("ssl_certificate_path = ? OR ssl_certificate_key_path = ?", value, value).
				Count(&count).Error; err == nil && count == 0 {
				warnings = append(warnings, "missing certificate record: "+value)
			}
		}
	}
	return warnings
}

type importAccessListRequest struct {
	Path string `json:"path" binding:"required"`
}

// ImportAccessList adopts a rendered access list from the selected runtime
// node. The rendered file is flattened back into rules; references cannot be
// reconstructed from the file, so the imported list keeps the effective rules.
// The controller parses the file and the local node module writes the file and
// upserts the node-owned row by slug.
func ImportAccessList(c *gin.Context) {
	var request importAccessListRequest
	if !cosy.BindAndValid(c, &request) {
		return
	}
	_, source, err := siteImportTarget(c)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if source == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "select a runtime node before importing"})
		return
	}
	inventory, err := source.Inventory(c.Request.Context())
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	var entry *nodeSiteEntry
	for _, item := range inventory.Entries {
		if item.Kind == "access_list" && item.Path == request.Path {
			entry = &nodeSiteEntry{Name: item.Name, Path: item.Path, Enabled: item.Enabled}
			break
		}
	}
	if entry == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "file is not in the node inventory"})
		return
	}
	payload, err := source.ReadNodeFile(c.Request.Context(), entry.Path)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	list, err := parseAccessList(entry.Name, payload.Content)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	imported, err := siteImportModule.ImportAccessList(c.Request.Context(), siteimport.AccessListImportRequest{
		Slug:     list.Slug,
		Content:  payload.Content,
		Name:     list.Name,
		Fallback: list.Fallback,
		Rules:    list.Rules,
	})
	if err != nil {
		respondAccessListImportError(c, err)
		return
	}
	moduleaudit.Record("nginx-management", "access_list.import")
	warnings := make([]string, 0)
	if strings.Contains(payload.Content, "# >>> ") {
		warnings = append(warnings, "access list references were flattened; later changes to the referenced lists will not propagate")
	}
	c.JSON(http.StatusOK, gin.H{
		"access_list": &model.AccessList{
			Model:    model.Model{ID: imported.ID},
			Name:     imported.Name,
			Slug:     imported.Slug,
			Fallback: imported.Fallback,
			Rules:    imported.Rules,
		},
		"warnings": warnings,
	})
}

// parseAccessList converts a rendered access list file back into rules. The
// header written by the renderer provides the name; allow/deny lines become
// rules and the final "<fallback> all;" line sets the fallback.
func parseAccessList(fileName, content string) (*model.AccessList, error) {
	slug := strings.TrimSuffix(filepath.Base(fileName), ".conf")
	if !access_list.ValidSlug(slug) {
		return nil, errors.New("access list file name is not a valid slug")
	}
	list := &model.AccessList{Name: slug, Slug: slug, Fallback: model.AccessFallbackDeny}
	headerPrefix := "# Managed by Nginx UI: access list "
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, headerPrefix) {
			rest := strings.TrimPrefix(line, headerPrefix)
			if end := strings.Index(rest, `" (`); end > 0 && strings.HasPrefix(rest, `"`) {
				list.Name = strings.TrimSpace(rest[1:end])
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		note := ""
		if index := strings.Index(line, "#"); index >= 0 {
			note = strings.TrimSpace(line[index+1:])
			line = strings.TrimSpace(line[:index])
		}
		fields := strings.Fields(line)
		if len(fields) != 2 || !strings.HasSuffix(fields[1], ";") {
			return nil, errors.New("unsupported access list line: " + line)
		}
		kind := fields[0]
		if kind != model.AccessRuleAllow && kind != model.AccessRuleDeny {
			return nil, errors.New("unsupported access list rule: " + line)
		}
		value := strings.TrimSuffix(fields[1], ";")
		if value == "" {
			return nil, errors.New("empty access list rule value")
		}
		if value == "all" {
			list.Fallback = kind
			continue
		}
		list.Rules = append(list.Rules, model.AccessRule{Type: kind, Value: value, Note: note})
	}
	return list, nil
}

type importStreamRequest struct {
	Path        string `json:"path" binding:"required"`
	NamespaceID uint64 `json:"namespace_id"`
}

// ImportStream adopts one stream file from the selected runtime node. The
// selected runtime node is still the source: its inventory locates the file and
// its agent reads the content. The local node module writes the file, recreates
// the enabled symlink and upserts the node-owned stream row; the controller
// writes no file and no stream row here.
func ImportStream(c *gin.Context) {
	var request importStreamRequest
	if !cosy.BindAndValid(c, &request) {
		return
	}
	node, source, err := siteImportTarget(c)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if source == nil || node == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "select a runtime node before importing"})
		return
	}
	inventory, err := source.Inventory(c.Request.Context())
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	var entry *nodeSiteEntry
	for _, item := range inventory.Entries {
		if item.Kind == "stream" && item.Path == request.Path {
			entry = &nodeSiteEntry{Name: item.Name, Path: item.Path, Enabled: item.Enabled}
			break
		}
	}
	if entry == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "file is not in the node inventory"})
		return
	}
	payload, err := source.ReadNodeFile(c.Request.Context(), entry.Path)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	name := filepath.Base(entry.Name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "invalid stream name"})
		return
	}
	// The controller owns the namespace policy, so an unknown namespace is
	// still rejected here before the node stores the stream row.
	if request.NamespaceID != 0 {
		if _, err := query.Namespace.Where(query.Namespace.ID.Eq(request.NamespaceID)).First(); err != nil {
			cosy.ErrHandler(c, err)
			return
		}
	}
	imported, err := siteImportModule.ImportStream(c.Request.Context(), siteimport.StreamImportRequest{
		Name:        name,
		Content:     payload.Content,
		Enabled:     entry.Enabled,
		NamespaceID: request.NamespaceID,
		SyncNodeID:  node.ID,
	})
	if err != nil {
		respondStreamImportError(c, err)
		return
	}
	moduleaudit.Record("nginx-management", "stream.import")
	c.JSON(http.StatusOK, gin.H{
		"stream": &model.Stream{
			Model:       model.Model{ID: imported.ID},
			Path:        imported.Path,
			NamespaceID: imported.NamespaceID,
		},
		"warnings": siteImportWarnings(payload.Content),
	})
}

type importCertificateRequest struct {
	Path string `json:"path" binding:"required"`
}

// ImportCertificate adopts an existing certificate pair from a runtime node.
// The record keeps the node paths so the site configuration keeps working; the
// material is stored in the resource for display/export, and auto renewal stays
// disabled until the operator opts in.
func ImportCertificate(c *gin.Context) {
	var request importCertificateRequest
	if !cosy.BindAndValid(c, &request) {
		return
	}
	node, client, err := nodemodule.Target(c)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if client == nil || node == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "select a runtime node before importing"})
		return
	}
	inventory, err := client.Inventory(c.Request.Context())
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	certPath := ""
	for _, item := range inventory.Entries {
		if item.Kind == "certificate" && item.Path == request.Path {
			certPath = item.Path
			break
		}
	}
	if certPath == "" {
		c.JSON(http.StatusNotFound, gin.H{"message": "certificate is not in the node inventory"})
		return
	}
	keyPath, ok := resolveCertificateKey(inventory.Entries, certPath)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"message": "could not find the matching private key on the node"})
		return
	}
	certPayload, err := client.ReadNodeFile(c.Request.Context(), certPath)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	keyPayload, err := client.ReadNodeFile(c.Request.Context(), keyPath)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	parsed, err := certpkg.ParsePEMCertificate([]byte(certPayload.Content))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "certificate file is not a PEM certificate"})
		return
	}
	sum := sha256.Sum256(parsed.Raw)
	fingerprint := hex.EncodeToString(sum[:])
	existing, err := query.Cert.Where(query.Cert.Fingerprint.Eq(fingerprint)).First()
	if err == nil {
		c.JSON(http.StatusOK, existing)
		return
	}
	var samePath model.Cert
	if err := model.UseDB().Where("ssl_certificate_path = ?", certPath).First(&samePath).Error; err == nil {
		c.JSON(http.StatusConflict, gin.H{"message": "a certificate with this path already exists in the controller"})
		return
	}
	name := parsed.Subject.CommonName
	if name == "" && len(parsed.DNSNames) > 0 {
		name = parsed.DNSNames[0]
	}
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(certPath), filepath.Ext(certPath))
	}
	record := &model.Cert{
		Name:                  name,
		Filename:              filepath.Base(certPath),
		Domains:               parsed.DNSNames,
		SSLCertificatePath:    certPath,
		SSLCertificateKeyPath: keyPath,
		Fingerprint:           fingerprint,
		AutoCert:              model.AutoCertDisabled,
		Status:                model.CertStatusSuccess,
		IssueNodeID:           node.ID,
		SyncNodeIds:           []uint64{node.ID},
		Resource: &model.CertificateResource{
			Certificate: []byte(certPayload.Content),
			PrivateKey:  []byte(keyPayload.Content),
		},
	}
	if err := model.UseDB().Create(record).Error; err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	moduleaudit.Record("nginx-management", "certificate.import")
	c.JSON(http.StatusOK, record)
}

func resolveCertificateKey(entries []agentapi.InventoryEntry, certPath string) (string, bool) {
	dir := filepath.Dir(certPath)
	base := filepath.Base(certPath)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	candidates := []string{
		filepath.Join(dir, stem+".key"),
		filepath.Join(dir, stem+".key.pem"),
		filepath.Join(dir, "privkey.pem"),
		filepath.Join(dir, "key.pem"),
	}
	for _, candidate := range candidates {
		for _, entry := range entries {
			if entry.Kind == "certificate" && entry.Path == candidate {
				return candidate, true
			}
		}
	}
	return "", false
}
