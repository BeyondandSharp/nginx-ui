package template

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/routereg"
	"github.com/gin-gonic/gin"
)

// httpRoutes is the template and quick-config HTTP surface. These handlers only
// render content, so no route needed a caller gate as a builtin.
var httpRoutes = []routereg.Route{
	{Method: http.MethodGet, Path: "/default_site_template", Handler: GetDefaultSiteTemplate},
	{Method: http.MethodGet, Path: "/templates/configs", Handler: GetTemplateConfList},
	{Method: http.MethodGet, Path: "/templates/blocks", Handler: GetTemplateBlockList},
	{Method: http.MethodGet, Path: "/templates/block/:name", Handler: GetTemplateBlock},
	{Method: http.MethodPost, Path: "/templates/block/:name", Handler: GetTemplateBlock},
	{Method: http.MethodPost, Path: "/templates/quick_config", Handler: GetQuickConfig},
	{Method: http.MethodPost, Path: "/templates/quick_config/analyze", Handler: AnalyzeQuickConfig},
}

// InitRouter registers the template routes.
func InitRouter(r *gin.RouterGroup) {
	routereg.RegisterCore(r, httpRoutes, nil)
}

// RegisterCoreHTTP registers the template routes for the core router.
func RegisterCoreHTTP(r *gin.RouterGroup, wrap func(gin.HandlerFunc) gin.HandlerFunc) {
	routereg.RegisterCore(r, httpRoutes, wrap)
}

// RegisterArtifactHTTP registers the routes the controller artifact serves.
func RegisterArtifactHTTP(r *gin.RouterGroup) {
	routereg.RegisterArtifact(r, httpRoutes)
}

// RegisterNodeHTTP registers the record and file routes the node module serves.
// It skips the core-owned routes and the controller-side certificate routes.
func RegisterNodeHTTP(r *gin.RouterGroup) {
	routereg.RegisterNode(r, httpRoutes)
}
