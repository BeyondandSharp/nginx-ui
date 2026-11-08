package sites

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
	"gorm.io/gorm"
)

// GetSiteInventory lists the configuration files that already exist on the
// selected runtime node. It is a read-only inventory used by the explicit
// import flow; nothing is written back automatically.
func GetSiteInventory(c *gin.Context) {
	_, client, err := nodemodule.Target(c)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if client == nil {
		c.JSON(http.StatusOK, gin.H{"entries": []any{}})
		return
	}
	inventory, err := client.Inventory(c.Request.Context())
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

// GetNodeInventory lists every inventoried file on the selected runtime node.
func GetNodeInventory(c *gin.Context) {
	_, client, err := nodemodule.Target(c)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if client == nil {
		c.JSON(http.StatusOK, gin.H{"entries": []any{}})
		return
	}
	inventory, err := client.Inventory(c.Request.Context())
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
// snippet is file-only, so the controller writes the same file under its
// snippets directory; the node copy stays untouched.
func ImportSnippet(c *gin.Context) {
	var request importSnippetRequest
	if !cosy.BindAndValid(c, &request) {
		return
	}
	_, client, err := nodemodule.Target(c)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if client == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "select a runtime node before importing"})
		return
	}
	inventory, err := client.Inventory(c.Request.Context())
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
	payload, err := client.ReadNodeFile(c.Request.Context(), entry.Path)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	name := filepath.Base(entry.Name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "invalid snippet name"})
		return
	}
	dir := nginx.GetConfPath("snippets")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	targetPath := filepath.Join(dir, name)
	if existing, readErr := os.ReadFile(targetPath); readErr == nil && string(existing) != payload.Content {
		c.JSON(http.StatusConflict, gin.H{"message": "a different snippet file already exists in the controller"})
		return
	}
	if err := nginx.WriteFile(targetPath, []byte(payload.Content), 0o644); err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"name": name})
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
}

// ImportSite adopts one file from the selected runtime node into the controller.
// It creates the controller-side file/record once; later edits are pushed to
// the node like any other site.
func ImportSite(c *gin.Context) {
	var request importSiteRequest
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
	payload, err := client.ReadNodeFile(c.Request.Context(), entry.Path)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	name := filepath.Base(entry.Name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "invalid site name"})
		return
	}
	availablePath, err := siteAvailablePath(name)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	record, err := query.Site.Where(query.Site.Path.Eq(availablePath)).First()
	if err == nil && record.ManagedBy != "" {
		c.JSON(http.StatusConflict, gin.H{"message": "site is managed by an ingress and cannot be imported"})
		return
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		cosy.ErrHandler(c, err)
		return
	}
	if existing, readErr := os.ReadFile(availablePath); readErr == nil && string(existing) != payload.Content {
		c.JSON(http.StatusConflict, gin.H{"message": "a different site file already exists in the controller; resolve it before importing"})
		return
	}
	if err := nginx.WriteFile(availablePath, []byte(payload.Content), 0o644); err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if entry.Enabled {
		enabledPath, err := siteEnabledPath(name)
		if err == nil {
			if _, statErr := os.Lstat(enabledPath); os.IsNotExist(statErr) {
				_ = os.Symlink(availablePath, enabledPath)
			}
		}
	}

	if errors.Is(err, gorm.ErrRecordNotFound) {
		record = &model.Site{Path: availablePath}
		if err := model.UseDB().Create(record).Error; err != nil {
			cosy.ErrHandler(c, err)
			return
		}
	}
	record.Description = strings.TrimSpace(request.Description)
	record.SyncNodeIDs = addNodeID(record.SyncNodeIDs, node.ID)
	if err := model.UseDB().Save(record).Error; err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, record)
}

func addNodeID(ids []uint64, nodeID uint64) []uint64 {
	for _, id := range ids {
		if id == nodeID {
			return ids
		}
	}
	return append(ids, nodeID)
}

// siteAvailablePath resolves the controller-side sites-available path for name.
// It mirrors site.ResolveAvailablePath without importing the whole site package
// into this module.
func siteAvailablePath(name string) (string, error) {
	return filepath.Join(nginx.GetConfPath("sites-available"), name), nil
}

func siteEnabledPath(name string) (string, error) {
	return filepath.Join(nginx.GetConfPath("sites-enabled"), name), nil
}
