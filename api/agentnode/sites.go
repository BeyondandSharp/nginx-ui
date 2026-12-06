package agentnode

import (
	"errors"
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/agentproto"
	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
)

// registerSiteRoutes registers the site, template and nginx configuration
// endpoints the controller answers itself for a standalone agent node. The
// routes themselves are mounted by the original packages through the node
// proxy; only the dispatch table is filled here.
func registerSiteRoutes() {
	registerTemplateRoutes()
	registerNgxRoutes()

	agentnode.Register(http.MethodGet, "/api/sites", agentnode.UICapSites, handleSiteList)
	agentnode.Register(http.MethodGet, "/api/sites/:name", agentnode.UICapSites, handleSiteGet)
	agentnode.Register(http.MethodPost, "/api/sites/:name", agentnode.UICapSites, handleSiteSave)
	agentnode.Register(http.MethodDelete, "/api/sites/:name", agentnode.UICapSites, handleSiteDelete)
	agentnode.Register(http.MethodPost, "/api/sites/:name/enable", agentnode.UICapSites, handleSiteEnable)
	agentnode.Register(http.MethodPost, "/api/sites/:name/disable", agentnode.UICapSites, handleSiteDisable)
	agentnode.Register(http.MethodPost, "/api/sites/:name/rename", agentnode.UICapSites, handleSiteRename)
	agentnode.Register(http.MethodPost, "/api/sites/:name/duplicate", agentnode.UICapSites, handleSiteDuplicate)
	agentnode.Register(http.MethodPost, "/api/sites/:name/advance", agentnode.UICapSites, handleSiteAdvance)
	agentnode.Register(http.MethodPost, "/api/sites/batch/enable", agentnode.UICapSites, handleSitesBatchEnable)
	agentnode.Register(http.MethodPost, "/api/sites/batch/disable", agentnode.UICapSites, handleSitesBatchDisable)
	agentnode.Register(http.MethodGet, "/api/sites/:name/logs", agentnode.UICapLogs, handleSiteLogs)
}

// ensureSiteCapabilities aborts the request when the agent cannot serve the
// primitives the site routes need. The UI already hides these routes for such a
// node, so this only guards against a stale or misreporting agent.
func ensureSiteCapabilities(c *gin.Context, write bool) bool {
	if !EnsureCapability(c, agentproto.CapSites) {
		return false
	}
	if write && !EnsureCapability(c, agentproto.CapFiles) {
		return false
	}
	return true
}

// siteContext returns the node and its classification. The node is always in
// the context when a handler is dispatched, and its information is cached by
// the dispatch decision, so this normally costs no request.
func siteContext(c *gin.Context) (*model.Node, *agentnode.Info, bool) {
	node, ok := agentnode.NodeFromContext(c)
	if !ok {
		c.AbortWithStatusJSON(http.StatusNotImplemented, gin.H{
			"message": "this request is not served by an agent node",
		})
		return nil, nil, false
	}
	info, err := agentnode.InfoFor(c, node)
	if err != nil {
		agentnode.WriteError(c, err)
		return nil, nil, false
	}
	return node, info, true
}

// writeSiteError answers a failed site operation. Agent failures keep the
// status and message the node reported (502/504/409/422/503); a controller-side
// validation or parse failure keeps the cosy shape the local handlers answer
// with. A restricted directive is always rejected flat here: a standalone agent
// node has no path that would let it through.
func writeSiteError(c *gin.Context, err error) {
	if err == nil {
		return
	}
	var agentErr *agentnode.Error
	if errors.As(err, &agentErr) {
		agentnode.WriteError(c, err)
		return
	}
	cosy.ErrHandler(c, err)
}

func handleSiteList(c *gin.Context) {
	if !ensureSiteCapabilities(c, false) {
		return
	}
	node, info, ok := siteContext(c)
	if !ok {
		return
	}

	options := agentnode.SiteListOptions{
		Search:  c.Query("search"),
		Name:    c.Query("name"),
		Status:  c.Query("status"),
		OrderBy: c.Query("sort_by"),
		Sort:    c.DefaultQuery("order", "desc"),
	}
	configs, err := agentnode.ListSites(c.Request.Context(), node, info, options)
	if err != nil {
		writeSiteError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": configs})
}

func handleSiteGet(c *gin.Context) {
	if !ensureSiteCapabilities(c, false) {
		return
	}
	node, _, ok := siteContext(c)
	if !ok {
		return
	}

	name := helper.UnescapeURL(c.Param("name"))
	detail, err := agentnode.GetSite(c.Request.Context(), node, name)
	if err != nil {
		writeSiteError(c, err)
		return
	}
	c.JSON(http.StatusOK, detail)
}

// siteSaveRequest is the part of POST /api/sites/:name the controller acts on.
// The namespace, sync and DNS fields of the local request are accepted on the
// wire and ignored: an agent has no node database.
type siteSaveRequest struct {
	Content     string `json:"content" binding:"required"`
	Overwrite   bool   `json:"overwrite"`
	PostAction  string `json:"post_action"`
	Description string `json:"description" binding:"max=500"`
	// AllowRestrictedDirectives is parsed so the field is not a surprise, but
	// it is never honoured on an agent node (CONTRACT.md §1.3).
	AllowRestrictedDirectives bool `json:"allow_restricted_directives"`
}

func handleSiteSave(c *gin.Context) {
	if !ensureSiteCapabilities(c, true) {
		return
	}
	node, _, ok := siteContext(c)
	if !ok {
		return
	}

	var request siteSaveRequest
	if !cosy.BindAndValid(c, &request) {
		return
	}

	name := helper.UnescapeURL(c.Param("name"))
	detail, err := agentnode.SaveSite(c.Request.Context(), node, name, agentnode.SiteSaveInput{
		Content:     request.Content,
		Description: request.Description,
		Overwrite:   request.Overwrite,
		PostAction:  request.PostAction,
	})
	if err != nil {
		writeSiteError(c, err)
		return
	}
	c.JSON(http.StatusOK, detail)
}

func handleSiteDelete(c *gin.Context) {
	if !ensureSiteCapabilities(c, true) {
		return
	}
	node, _, ok := siteContext(c)
	if !ok {
		return
	}

	name := helper.UnescapeURL(c.Param("name"))
	if err := agentnode.DeleteSite(c.Request.Context(), node, name); err != nil {
		writeSiteError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}

func handleSiteEnable(c *gin.Context) {
	if !ensureSiteCapabilities(c, true) {
		return
	}
	node, _, ok := siteContext(c)
	if !ok {
		return
	}

	name := helper.UnescapeURL(c.Param("name"))
	if err := agentnode.EnableSite(c.Request.Context(), node, name); err != nil {
		writeSiteError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}

func handleSiteDisable(c *gin.Context) {
	if !ensureSiteCapabilities(c, true) {
		return
	}
	node, _, ok := siteContext(c)
	if !ok {
		return
	}

	name := helper.UnescapeURL(c.Param("name"))
	if err := agentnode.DisableSite(c.Request.Context(), node, name); err != nil {
		writeSiteError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}

func handleSiteRename(c *gin.Context) {
	if !ensureSiteCapabilities(c, true) {
		return
	}
	node, _, ok := siteContext(c)
	if !ok {
		return
	}

	var request struct {
		NewName string `json:"new_name"`
	}
	if !cosy.BindAndValid(c, &request) {
		return
	}

	oldName := helper.UnescapeURL(c.Param("name"))
	if err := agentnode.RenameSite(c.Request.Context(), node, oldName, request.NewName); err != nil {
		writeSiteError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}

func handleSiteDuplicate(c *gin.Context) {
	if !ensureSiteCapabilities(c, true) {
		return
	}
	node, _, ok := siteContext(c)
	if !ok {
		return
	}

	var request struct {
		Name string `json:"name" binding:"required"`
	}
	if !cosy.BindAndValid(c, &request) {
		return
	}

	source := helper.UnescapeURL(c.Param("name"))
	if err := agentnode.DuplicateSite(c.Request.Context(), node, source, request.Name); err != nil {
		writeSiteError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}

func handleSiteAdvance(c *gin.Context) {
	if !ensureSiteCapabilities(c, false) {
		return
	}
	node, _, ok := siteContext(c)
	if !ok {
		return
	}

	var request struct {
		Advanced bool `json:"advanced"`
	}
	if !cosy.BindAndValid(c, &request) {
		return
	}

	name := helper.UnescapeURL(c.Param("name"))
	if err := agentnode.AdvanceSite(c.Request.Context(), node, name, request.Advanced); err != nil {
		writeSiteError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}

func handleSitesBatchEnable(c *gin.Context) {
	handleSitesBatch(c, true)
}

func handleSitesBatchDisable(c *gin.Context) {
	handleSitesBatch(c, false)
}

func handleSitesBatch(c *gin.Context, enabled bool) {
	if !ensureSiteCapabilities(c, true) {
		return
	}
	node, _, ok := siteContext(c)
	if !ok {
		return
	}

	var request struct {
		Names []string `json:"names" binding:"required,min=1"`
	}
	if !cosy.BindAndValid(c, &request) {
		return
	}

	if err := agentnode.SetSitesEnabled(c.Request.Context(), node, request.Names, enabled); err != nil {
		writeSiteError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}

func handleSiteLogs(c *gin.Context) {
	// The site log endpoint also needs the site facts, and the UI hides it when
	// the agent does not report the logs primitive.
	if !EnsureCapability(c, agentproto.CapLogs) || !ensureSiteCapabilities(c, false) {
		return
	}
	node, info, ok := siteContext(c)
	if !ok {
		return
	}

	name := helper.UnescapeURL(c.Param("name"))
	logs, err := agentnode.SiteLogs(c.Request.Context(), node, info, name)
	if err != nil {
		writeSiteError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"logs": logs})
}
