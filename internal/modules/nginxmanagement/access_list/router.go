package access_list

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/routereg"
	"github.com/gin-gonic/gin"
)

// httpRoutes is the access-list and access-control HTTP surface.
var httpRoutes = []routereg.Route{
	{Method: http.MethodGet, Path: "/access_lists", Handler: GetAccessLists},
	{Method: http.MethodGet, Path: "/access_lists/:id", Handler: GetAccessList},
	{Method: http.MethodGet, Path: "/access_lists/:id/usage", Handler: GetAccessListUsage},
	{Method: http.MethodPost, Path: "/access_lists/preview", Handler: PreviewAccessList},
	// Detecting and rewriting access directives only transforms the content
	// the editor sends; nothing is written to disk.
	{Method: http.MethodPost, Path: "/access_control/state", Handler: GetAccessControlState},
	{Method: http.MethodPost, Path: "/access_control/apply", Handler: ApplyAccessControl},
	{Method: http.MethodPost, Path: "/access_lists", Handler: CreateAccessList, Secure: true},
	{Method: http.MethodPost, Path: "/access_lists/:id", Handler: ModifyAccessList, Secure: true},
	{Method: http.MethodDelete, Path: "/access_lists/:id", Handler: DeleteAccessList, Secure: true},
	{Method: http.MethodPost, Path: "/access_control/batch", Handler: BatchApplyAccessControl, Secure: true},
}

// InitRouter registers the access-list routes with the builtin gates.
func InitRouter(r *gin.RouterGroup) {
	routereg.RegisterCore(r, httpRoutes, nil)
}

// RegisterCoreHTTP registers the access-list routes for the core router.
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
