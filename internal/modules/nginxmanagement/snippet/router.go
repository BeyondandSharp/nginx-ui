package snippet

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/routereg"
	"github.com/gin-gonic/gin"
)

// httpRoutes is the snippet management HTTP surface.
var httpRoutes = []routereg.Route{
	{Method: http.MethodGet, Path: "/snippets", Handler: GetSnippets},
	{Method: http.MethodGet, Path: "/snippets/:file", Handler: GetSnippet},
	{Method: http.MethodGet, Path: "/snippet_sync", Handler: GetSnippetSync},
	{Method: http.MethodPost, Path: "/snippet_preview", Handler: PreviewSnippet},
	{Method: http.MethodGet, Path: "/snippet_templates", Handler: GetBuiltinTemplates},
	{Method: http.MethodGet, Path: "/snippet_templates/:name", Handler: GetBuiltinTemplate},
	{Method: http.MethodPost, Path: "/snippets", Handler: CreateSnippet, Secure: true},
	{Method: http.MethodPost, Path: "/snippets/:file", Handler: ModifySnippet, Secure: true},
	{Method: http.MethodDelete, Path: "/snippets/:file", Handler: DeleteSnippet, Secure: true},
	{Method: http.MethodPost, Path: "/snippet_sync", Handler: SaveSnippetSync, Secure: true},
}

// InitRouter registers the snippet routes with the builtin gates.
func InitRouter(r *gin.RouterGroup) {
	routereg.RegisterCore(r, httpRoutes, nil)
}

// RegisterCoreHTTP registers the snippet routes for the core router.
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
